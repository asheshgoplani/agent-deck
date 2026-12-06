package stats

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/security"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
	"github.com/asheshgoplani/agent-deck/internal/trace"
)

// Format is an output format.
type Format int

const (
	FormatText Format = iota
	FormatMarkdown
	FormatJSON
)

// historyTransitions is how many of today's status changes a session's
// History keeps.
const historyTransitions = 5

// QuotaFunc returns an account's plan usage from the local quota cache, and
// false when the cache has nothing for it. It must not touch the network.
// account "" means the default Claude login (a Claude session with no
// account slot). Build asks only for Claude sessions (the cache holds
// Claude plan usage), at most once per distinct account.
type QuotaFunc func(account string) (Limit, bool)

// Options configure Build.
type Options struct {
	// DB is the profile's state.db, opened read-only. Nil means the profile
	// has no state.db yet: the report is empty, not an error.
	DB *sql.DB
	// Box and Profile name where the record comes from.
	Box     string
	Profile string
	// Now is the report time (default time.Now()).
	Now time.Time
	// Location sets the day boundary of "today" (default time.Local).
	Location *time.Location
	Filter   Filter
	// Quota is optional; nil skips plan limits.
	Quota QuotaFunc
	// Sections overrides DefaultSections (tests and later slices).
	Sections []Section
	// TraceDB is the profile's trace.db, opened read-only. Nil means the
	// profile has none: the security, links and errors parts are empty.
	TraceDB *sql.DB
	// SecurityAlertWindow is how long a new high security signal counts as
	// unsafe (default 24h).
	SecurityAlertWindow time.Duration
	// Price prices usage per model (the cost store's pricer). Nil keeps
	// the stored costs and counts no unpriced tokens.
	Price PriceFunc
	// LiveSecurity is the result of a probe run made just before Build
	// (`stats security`); nil on every other path, which only reads.
	LiveSecurity *LiveSecurity
	// LiveStatus is each session's status as `agent-deck status`, `list
	// --json` and the web UI resolve it now, by session id. The status
	// stored in state.db is only as fresh as its last writer (the TUI, the
	// notify daemon, a lifecycle command): with none of them running it
	// can say "starting" for hours. A session in the map shows its live
	// status; one not in it (or a nil map) shows the stored one.
	LiveStatus map[string]LiveStatus
}

// LiveStatus is a session's status resolved now, with its substate ("" for
// none).
type LiveStatus struct {
	Status   string
	Substate string
}

// LiveSecurity is one probe run's outcome, already stored in trace.db.
type LiveSecurity struct {
	// Fresh are the signals the run reported as changed.
	Fresh        []security.Signal
	Probes       []security.ProbeStatus
	FailedLogins security.Count
}

// Section is the extension point of the record. Each section fills its part
// of the Report in Collect and renders its own view (the positional view
// name of `agent-deck stats <view>`). Sections run in order; a section may
// read what an earlier one filled (every section after "sessions" sees
// Report.Sessions).
//
// To add a view (security, harnesses, errors): add a typed block to Report
// (a pointer field with omitempty), implement Section, and append it to
// DefaultSections.
type Section interface {
	// Name is the view name, e.g. "costs".
	Name() string
	// Summary is the one-line description shown in help.
	Summary() string
	// Collect fills the section's part of r from in. It must not write.
	Collect(ctx context.Context, in *Input, r *Report) error
	// Render writes the section's human view (FormatText or FormatMarkdown).
	Render(w io.Writer, r *Report, f Format) error
}

// Input is what sections read: the read-only state.db and the report's
// time frame.
type Input struct {
	// DB is nil when the profile has no state.db.
	DB Querier
	// TraceDB is nil when the profile has no trace.db.
	TraceDB   *sql.DB
	Options   Options
	Now       time.Time
	DayStart  time.Time
	WeekStart time.Time
}

// DefaultSections are the built-in views, the default ("sessions") first.
func DefaultSections() []Section {
	return []Section{sessionsSection{}, costsSection{}, statusSection{}, securitySection{}, harnessesSection{}, errorsSection{}}
}

// ViewNames lists the view names of DefaultSections, default first.
func ViewNames() []string {
	var out []string
	for _, s := range DefaultSections() {
		out = append(out, s.Name())
	}
	return out
}

// Build builds the record. It only reads.
func Build(ctx context.Context, opts Options) (*Report, error) {
	if opts.Now.IsZero() {
		opts.Now = time.Now()
	}
	if opts.Location == nil {
		opts.Location = time.Local
	}
	now := opts.Now.In(opts.Location)
	in := &Input{
		Options:   opts,
		Now:       opts.Now.UTC(),
		DayStart:  time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, opts.Location),
		WeekStart: opts.Now.Add(-7 * 24 * time.Hour),
	}
	if opts.DB != nil {
		in.DB = opts.DB
	}
	in.TraceDB = opts.TraceDB
	if opts.SecurityAlertWindow <= 0 {
		in.Options.SecurityAlertWindow = defaultSecurityAlertWindow
	}
	// The echoed filter, box and profile are printed too: cleaned copies.
	filter := opts.Filter
	filter.SinceSeconds = int64(filter.Since / time.Second)
	filter.Tools = cleanList(filter.Tools)
	filter.Groups = cleanList(filter.Groups)
	filter.Accounts = cleanList(filter.Accounts)
	filter.Statuses = cleanList(filter.Statuses)
	r := &Report{
		Schema:      SchemaV1,
		Box:         cleanText(opts.Box),
		Profile:     cleanText(opts.Profile),
		GeneratedAt: in.Now,
		Filter:      filter,
		Sources:     Sources{StateDB: in.DB != nil, TraceDB: in.TraceDB != nil},
		Sessions:    []Session{},
		Costs:       CostBreakdown{ByProject: []CostGroup{}, ByAccount: []CostGroup{}, ByTool: []CostGroup{}},
		Status:      StatusBreakdown{Counts: []StatusCount{}},
	}
	sections := opts.Sections
	if sections == nil {
		sections = DefaultSections()
	}
	for _, s := range sections {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := s.Collect(ctx, in, r); err != nil {
			// A database error can quote a stored value (text in a damaged
			// number column), so its text is cleaned like stored strings.
			return nil, fmt.Errorf("building stats %s: %s", s.Name(), cleanText(err.Error()))
		}
	}
	return r, nil
}

// Render writes one view of r. JSON is always the whole record, whatever
// the view, so a consumer has one schema to parse.
func Render(w io.Writer, r *Report, view string, f Format) error {
	sec, ok := lookupSection(view)
	if !ok {
		return fmt.Errorf("unknown stats view %q (want one of %s)", view, strings.Join(ViewNames(), ", "))
	}
	if f == FormatJSON {
		return writeJSON(w, r)
	}
	return sec.Render(w, r, f)
}

func lookupSection(name string) (Section, bool) {
	for _, s := range DefaultSections() {
		if s.Name() == name {
			return s, true
		}
	}
	return nil, false
}

// quotaTool is the only tool whose plan usage the quota cache holds. Its
// sessions are looked up on their account slot, or "" for the default login.
const quotaTool = "claude"

// knownStatuses are the session statuses, what needs a person first. The
// status view lists each of them, at 0 when no session has it.
var knownStatuses = []string{"waiting", "error", "running", "starting", "queued", "idle", "stopped"}

// statusRank orders statuses: what needs a person first.
var statusRank = func() map[string]int {
	m := make(map[string]int, len(knownStatuses))
	for i, st := range knownStatuses {
		m[st] = i
	}
	return m
}()

func rankOf(status string) int {
	if r, ok := statusRank[status]; ok {
		return r
	}
	return len(statusRank)
}

func lessStatus(a, b string) bool {
	if ra, rb := rankOf(a), rankOf(b); ra != rb {
		return ra < rb
	}
	return a < b
}

// cleanText makes a stored string safe to print and share: no control or
// bidi characters, and secret-shaped substrings redacted. Every string the
// record carries from state.db (ids, titles, tool, group, account, project
// path, status, substate, branch, description, history statuses) and every
// echoed option goes through it.
func cleanText(s string) string {
	return trace.Scrub(termtext.Clean(s))
}

// cleanList returns a cleaned copy of list (nil stays nil).
func cleanList(list []string) []string {
	if list == nil {
		return nil
	}
	out := make([]string, len(list))
	for i, v := range list {
		out[i] = cleanText(v)
	}
	return out
}

// --- sessions ---------------------------------------------------------

type sessionsSection struct{}

func (sessionsSection) Name() string { return "sessions" }
func (sessionsSection) Summary() string {
	return "one line per session, sorted by status then last activity (default)"
}
func (sessionsSection) Render(w io.Writer, r *Report, f Format) error { return renderSessions(w, r, f) }

func (sessionsSection) Collect(_ context.Context, in *Input, r *Report) error {
	if in.DB == nil {
		return nil
	}
	f := in.Options.Filter
	rows, err := readInstances(in.DB, f.IncludeArchived)
	if err != nil {
		return err
	}
	changes, okChanges, err := readStatusChanges(in.DB)
	if err != nil {
		return err
	}
	substates, okSub, err := readSubstates(in.DB)
	if err != nil {
		return err
	}
	usage, okUsage, err := readUsage(in.DB, in.DayStart, in.WeekStart, in.Now, in.Options.Price)
	if err != nil {
		return err
	}
	hcols, okHist, err := DetectHistory(in.DB)
	if err != nil {
		return err
	}
	r.Sources.StatusChanges, r.Sources.Substates, r.Sources.CostEvents, r.Sources.StatusHistory = okChanges, okSub, okUsage, okHist

	// The quota cache holds Claude plan usage only, so only Claude sessions
	// are looked up (account "" is the default Claude login), and the cache
	// below is keyed by account alone.
	limits := map[string]*Limit{}
	limitFor := func(tool, account string) *Limit {
		if in.Options.Quota == nil || tool != quotaTool {
			return nil
		}
		if l, seen := limits[account]; seen {
			return l
		}
		var lp *Limit
		if l, ok := in.Options.Quota(account); ok {
			l.UpdatedAt = utcPtr(l.UpdatedAt)
			lp = &l
			r.Sources.Quota = true
		}
		limits[account] = lp
		return lp
	}

	// First pass: the filters on stored fields, so status history is read
	// only for the sessions they select.
	type candidate struct {
		row instanceRow
		s   Session
		// staleStored: the live status differs from the stored one, so
		// the stored change time and the open stretch since it do not
		// describe the status shown.
		staleStored bool
	}
	var cands []candidate
	for _, row := range rows {
		s := Session{
			ID:          row.id,
			Title:       cleanText(row.title),
			Tool:        cleanText(row.tool),
			Group:       cleanText(row.group),
			Account:     cleanText(row.account),
			ProjectPath: cleanText(row.project),
			projectRaw:  row.project,
			Status:      cleanText(row.status),
			Substate:    cleanText(substates[row.id]),
			Description: cleanText(row.description),
			Branch:      cleanText(row.branch),
			Archived:    row.archivedAt != 0,
		}
		staleStored := false
		if ls, ok := in.Options.LiveStatus[row.id]; ok && cleanText(ls.Status) != "" {
			switch st := cleanText(ls.Status); {
			case st != s.Status:
				s.Status, s.Substate, staleStored = st, cleanText(ls.Substate), true
			case ls.Substate != "":
				s.Substate = cleanText(ls.Substate)
			}
		}
		// Filters match what the output shows, so a value copied from it
		// selects its session.
		if !matchFilter(s, f) {
			continue
		}
		cands = append(cands, candidate{row: row, s: s, staleStored: staleStored})
	}
	var before map[string]string
	var today map[string][]historyEntry
	if okHist && len(cands) > 0 {
		sel := make([]string, len(cands))
		for i, c := range cands {
			sel[i] = c.row.id
		}
		if before, today, err = readHistory(in.DB, hcols, in.DayStart, in.Now, sel); err != nil {
			return err
		}
	}

	since := time.Time{}
	if f.Since > 0 {
		since = in.Now.Add(-f.Since)
	}
	activity := make(map[string]time.Time, len(cands))
	for _, c := range cands {
		row, s := c.row, c.s
		last := latest(epochTime(row.createdAt), latest(epochTime(row.lastAccessed), epochTime(row.lastSentAt)))
		if at, ok := changes[row.id]; ok && !at.IsZero() {
			if !c.staleStored {
				s.StatusSince = &at
			}
			last = latest(last, at)
		}
		if okHist {
			prior := before[row.id]
			// No row in the lookback: a status that last changed before
			// midnight held at midnight, whatever rows today repeat.
			if at, ok := changes[row.id]; prior == "" && ok && !at.IsZero() && at.Before(in.DayStart) {
				prior = cleanText(row.status)
			}
			// A stale stored status ended at an unknown time: its open
			// stretch since the last stored change is not counted.
			s.History = buildHistory(prior, today[row.id], changes[row.id], in.DayStart, in.Now, !c.staleStored)
			// A seed row is stamped when a save first records a session's
			// status (after an upgrade, every dormant session gets one): it
			// is not activity. Only real changes move last activity.
			for _, e := range today[row.id] {
				if !e.seed {
					last = latest(last, e.at)
				}
			}
		}
		if !since.IsZero() && (last.IsZero() || last.Before(since)) {
			continue
		}
		if !last.IsZero() {
			l := last.UTC()
			s.LastActivity = &l
			activity[s.ID] = l
		}
		s.WorkingOn = workingOn(s)
		s.Limit = limitFor(s.Tool, row.account)
		r.Sessions = append(r.Sessions, s)
	}

	// Sessions with events only before the window are known too: their
	// windows are real zeros. Only the report's own sessions are asked about.
	known := map[string]bool{}
	if okUsage {
		var ask []string
		for _, s := range r.Sessions {
			if _, ok := usage[s.ID]; ok {
				known[s.ID] = true
			} else {
				ask = append(ask, s.ID)
			}
		}
		older, err := knownUsage(in.DB, ask)
		if err != nil {
			return err
		}
		for id := range older {
			known[id] = true
		}
	}
	for i := range r.Sessions {
		s := &r.Sessions[i]
		if known[s.ID] {
			u := usage[s.ID]
			td, l7 := u.today, u.last7
			s.Usage = Usage{Known: true, Today: &td, Last7: &l7}
		}
		switch {
		case !s.Usage.Known:
			s.Billing = BillingUnknown
		case s.Limit != nil:
			s.Billing = BillingSubscription
		default:
			s.Billing = BillingEstimate
		}
	}
	sort.SliceStable(r.Sessions, func(i, j int) bool {
		a, b := r.Sessions[i], r.Sessions[j]
		if a.Status != b.Status {
			return lessStatus(a.Status, b.Status)
		}
		ta, tb := activity[a.ID], activity[b.ID]
		if !ta.Equal(tb) {
			return ta.After(tb)
		}
		return a.ID < b.ID
	})

	// The id is stored metadata too. It stays raw above, where it keys the
	// usage and activity lookups, and is cleaned for output here.
	for i := range r.Sessions {
		r.Sessions[i].ID = cleanText(r.Sessions[i].ID)
	}

	t := &r.Totals
	for _, s := range r.Sessions {
		t.Sessions++
		if s.Archived {
			t.Archived++
		}
		if s.Usage.Known {
			t.WithUsage++
		} else {
			t.WithoutUsage++
		}
		addUsage(&t.Usage, s.Usage)
	}
	return nil
}

// matchFilter matches the cleaned values a session shows.
func matchFilter(s Session, f Filter) bool {
	if len(f.Tools) > 0 && !contains(f.Tools, s.Tool) {
		return false
	}
	if len(f.Accounts) > 0 && !contains(f.Accounts, s.Account) {
		return false
	}
	if len(f.Statuses) > 0 && !contains(f.Statuses, s.Status) {
		return false
	}
	if len(f.Groups) > 0 {
		ok := false
		for _, g := range f.Groups {
			g = strings.TrimSuffix(g, "/")
			if s.Group == g || strings.HasPrefix(s.Group, g+"/") {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil || t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

// workingOn summarises what a session is doing from metadata only: its
// task description (or title), substate and branch. Never prompt text.
func workingOn(s Session) string {
	base := s.Description
	if base == "" {
		base = s.Title
	}
	if s.Substate != "" {
		base += " (" + s.Substate + ")"
	}
	if s.Branch != "" {
		base += " on " + s.Branch
	}
	return base
}

// buildHistory turns a session's rows into today's transitions and time in
// each status. prior is the status in force at dayStart ("" if unknown:
// time before the first row today is then not attributed). changedAt is the
// session's status_changes stamp (zero if none).
//
// A seed row (no status left) is not a transition. When it repeats the
// status in force it changes nothing; when nothing was known before it, the
// status it states has held since the status_changes stamp if that is no
// later than the seed (no change came between), else from the seed on.
//
// openToNow counts the status in force after the last row up to now. It is
// false when that status is known to be stale (the live status differs):
// when it ended is unknown, so the stretch is not attributed.
func buildHistory(prior string, entries []historyEntry, changedAt, dayStart, now time.Time, openToNow bool) *History {
	h := &History{Transitions: []Transition{}, TimeToday: []Dwell{}}
	dwell := map[string]int64{}
	cur, curStart := prior, dayStart
	add := func(until time.Time) {
		if cur == "" || !until.After(curStart) {
			return
		}
		dwell[cur] += int64(until.Sub(curStart) / time.Second)
	}
	var trans []Transition
	for _, e := range entries {
		at := e.at
		if at.After(now) {
			at = now
		}
		if e.seed && cur == e.status {
			continue
		}
		if e.seed && cur == "" {
			start := at
			if !changedAt.IsZero() && !changedAt.After(at) {
				start = latest(dayStart, changedAt)
			}
			cur, curStart = e.status, start
			continue
		}
		add(at)
		cur, curStart = e.status, at
		trans = append(trans, Transition{Status: e.status, At: e.at})
	}
	if openToNow {
		add(now)
	}
	if n := len(trans) - historyTransitions; n > 0 {
		trans = trans[n:]
	}
	h.Transitions = append(h.Transitions, trans...)
	for st, sec := range dwell {
		if sec > 0 {
			h.TimeToday = append(h.TimeToday, Dwell{Status: st, Seconds: sec})
		}
	}
	sort.Slice(h.TimeToday, func(i, j int) bool {
		a, b := h.TimeToday[i], h.TimeToday[j]
		if a.Seconds != b.Seconds {
			return a.Seconds > b.Seconds
		}
		return a.Status < b.Status
	})
	return h
}

// addUsage adds a session's usage into an aggregate. The aggregate is known
// as soon as one member is; unknown members add nothing (never zero).
func addUsage(dst *Usage, u Usage) {
	if !u.Known {
		return
	}
	if !dst.Known {
		dst.Known = true
		dst.Today, dst.Last7 = &TokenWindow{}, &TokenWindow{}
	}
	addWindow(dst.Today, u.Today)
	addWindow(dst.Last7, u.Last7)
}

func addWindow(dst, w *TokenWindow) {
	if w == nil {
		return
	}
	dst.Input += w.Input
	dst.Output += w.Output
	dst.CacheRead += w.CacheRead
	dst.CacheWrite += w.CacheWrite
	dst.Events += w.Events
	dst.CostMicrodollars += w.CostMicrodollars
	dst.UnpricedTokens += w.UnpricedTokens
}

// --- costs ------------------------------------------------------------

type costsSection struct{}

func (costsSection) Name() string { return "costs" }
func (costsSection) Summary() string {
	return "tokens and estimated cost per project path, account and tool"
}
func (costsSection) Render(w io.Writer, r *Report, f Format) error { return renderCosts(w, r, f) }

func (costsSection) Collect(_ context.Context, _ *Input, r *Report) error {
	r.Costs.ByProject = groupCosts(r.Sessions, func(s Session) string { return s.ProjectPath })
	r.Costs.ByAccount = groupCosts(r.Sessions, func(s Session) string { return s.Account })
	r.Costs.ByTool = groupCosts(r.Sessions, func(s Session) string { return s.Tool })
	return nil
}

func groupCosts(sessions []Session, key func(Session) string) []CostGroup {
	idx := map[string]int{}
	out := []CostGroup{}
	for _, s := range sessions {
		k := key(s)
		i, ok := idx[k]
		if !ok {
			i = len(out)
			idx[k] = i
			out = append(out, CostGroup{Key: k})
		}
		g := &out[i]
		g.Sessions++
		if s.Usage.Known {
			g.WithUsage++
		}
		if s.Billing == BillingSubscription {
			g.Subscription = true
		}
		addUsage(&g.Usage, s.Usage)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Usage.Known != b.Usage.Known {
			return a.Usage.Known
		}
		if a.Usage.Known {
			if ca, cb := a.Usage.Last7.CostMicrodollars, b.Usage.Last7.CostMicrodollars; ca != cb {
				return ca > cb
			}
		}
		return a.Key < b.Key
	})
	return out
}

// --- status -----------------------------------------------------------

type statusSection struct{}

func (statusSection) Name() string { return "status" }
func (statusSection) Summary() string {
	return "sessions per status, and time in each status today"
}
func (statusSection) Render(w io.Writer, r *Report, f Format) error { return renderStatus(w, r, f) }

func (statusSection) Collect(_ context.Context, _ *Input, r *Report) error {
	r.Status.HistoryAvailable = r.Sources.StatusHistory
	counts := map[string]int{}
	for _, st := range knownStatuses {
		counts[st] = 0
	}
	seconds := map[string]int64{}
	for _, s := range r.Sessions {
		counts[s.Status]++
		if s.History != nil {
			for _, d := range s.History.TimeToday {
				seconds[d.Status] += d.Seconds
			}
		}
	}
	var statuses []string
	for st := range counts {
		statuses = append(statuses, st)
	}
	for st := range seconds {
		if _, ok := counts[st]; !ok {
			statuses = append(statuses, st)
		}
	}
	sort.Slice(statuses, func(i, j int) bool { return lessStatus(statuses[i], statuses[j]) })
	for _, st := range statuses {
		c := StatusCount{Status: st, Sessions: counts[st]}
		if r.Status.HistoryAvailable {
			sec := seconds[st]
			c.SecondsToday = &sec
		}
		r.Status.Counts = append(r.Status.Counts, c)
	}
	return nil
}
