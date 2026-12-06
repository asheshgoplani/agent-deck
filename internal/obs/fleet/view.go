package fleet

import (
	"errors"
	"math"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// ViewSchemaV1 is the value of View.Schema.
const ViewSchemaV1 = "agent-deck.fleet/v1"

// DefaultStaleAfter is the age past which a box's snapshot is stale.
const DefaultStaleAfter = 30 * time.Minute

// MaxClockSkew is how far in the future a snapshot's taken_at may be and
// still count as fresh (box clocks differ a little); further ahead it is
// stale, since its age cannot be known.
const MaxClockSkew = 5 * time.Minute

// View is the merged fleet record.
type View struct {
	Schema            string        `json:"schema"`
	GeneratedAt       time.Time     `json:"generated_at"`
	StaleAfterSeconds int64         `json:"stale_after_seconds"`
	Unsafe            []BoxSignal   `json:"unsafe"`
	Boxes             []Box         `json:"boxes"`
	Totals            FleetTotals   `json:"totals"`
	Problems          []LoadProblem `json:"problems"`
}

// Box is one box's line of the fleet view.
type Box struct {
	Box        string        `json:"box"`
	Profile    string        `json:"profile"`
	Local      bool          `json:"local"`
	TakenAt    time.Time     `json:"taken_at"`
	AgeSeconds int64         `json:"age_seconds"`
	Stale      bool          `json:"stale"`
	Sessions   int           `json:"sessions"`
	WithUsage  int           `json:"with_usage"`
	Usage      Usage         `json:"usage"`
	ByStatus   []StatusCount `json:"by_status"`
	// HighSignals counts the box's active unsafe (new high) signals.
	HighSignals int `json:"high_signals"`
	// SecurityHigh counts every high signal the box's last security run
	// saw, new or not.
	SecurityHigh  int        `json:"security_high"`
	SecurityRunAt *time.Time `json:"security_run_at,omitempty"`
	// Error is a fixed reason (RejectReasons) when the box has no usable
	// record: today only the local box (AddLocalError).
	Error string `json:"error,omitempty"`
}

// BoxSignal is one unsafe signal and the box it came from.
type BoxSignal struct {
	Box string `json:"box"`
	Signal
}

// FleetTotals sums every box.
type FleetTotals struct {
	Boxes        int   `json:"boxes"`
	StaleBoxes   int   `json:"stale_boxes"`
	ErrorBoxes   int   `json:"error_boxes"`
	Sessions     int   `json:"sessions"`
	WithUsage    int   `json:"with_usage"`
	WithoutUsage int   `json:"without_usage"`
	Usage        Usage `json:"usage"`
}

// LoadProblem is a snapshot file that could not be used: its name (or
// InvalidFileName when the name is not a plain box name) and a fixed
// reason from RejectReasons. Nothing the file held is shown.
type LoadProblem struct {
	File   string `json:"file"`
	Reason string `json:"reason"`
}

// InvalidFileName stands in for a fleet file name that is not a plain
// "<box>.json" name.
const InvalidFileName = "(invalid-name)"

// fileNameRe is a fleet file name LoadProblem may show.
var fileNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}\.json$`)

// LoadDir reads every "*.json" entry directly in dir as a snapshot. A
// missing dir is an empty fleet. dir itself must not be a symlink, must be
// owned by this user and not writable by group or others (a RejectError
// otherwise); it is opened once and every entry is opened
// relative to it without following a symlink. Subdirectories and dot
// files are skipped. A symlinked, non-regular, foreign-owned, group- or
// world-accessible, oversized or invalid file is a LoadProblem with a
// fixed reason and counts for nothing; it never fails the whole view.
// No network: the files are what an ops collector copied here.
func LoadDir(dir string) ([]*Snapshot, []LoadProblem, error) {
	dfd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil, nil, nil
		}
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			if info, lerr := os.Lstat(dir); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
				return nil, nil, reject(ReasonSymlink)
			}
			return nil, nil, reject(ReasonNotRegular)
		}
		return nil, nil, reject(ReasonUnreadable)
	}
	d := os.NewFile(uintptr(dfd), dir)
	defer d.Close()
	// Only a directory no one else can change is trusted: another user who
	// can write it could delete, rename or link files and make a box
	// vanish from the view.
	info, err := d.Stat()
	if err != nil {
		return nil, nil, reject(ReasonUnreadable)
	}
	if !ownedByMe(info) {
		return nil, nil, reject(ReasonWrongOwner)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return nil, nil, reject(ReasonBadPermissions)
	}
	entries, err := d.ReadDir(-1)
	if err != nil {
		return nil, nil, reject(ReasonUnreadable)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var snaps []*Snapshot
	var problems []LoadProblem
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".json") || strings.HasPrefix(name, ".") || e.IsDir() {
			continue
		}
		shown := name
		if !fileNameRe.MatchString(name) || !notSecret(name) {
			shown = InvalidFileName
		}
		snap, err := readAt(dfd, name)
		if err != nil {
			problems = append(problems, LoadProblem{File: shown, Reason: reasonOf(err)})
			continue
		}
		// The file name is the box: a file naming another box inside
		// would otherwise replace that box's record (the newest wins) and
		// hide its signals.
		if name != snap.Box+".json" {
			problems = append(problems, LoadProblem{File: shown, Reason: ReasonBoxMismatch})
			continue
		}
		snaps = append(snaps, snap)
	}
	return snaps, problems, nil
}

// readAt opens name relative to the directory fd without following a
// symlink or blocking on a FIFO, then reads and validates it.
func readAt(dfd int, name string) (*Snapshot, error) {
	fd, err := unix.Openat(dfd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, openReject(err)
	}
	data, err := readPrivateFD(fd, name)
	if err != nil {
		return nil, err
	}
	return ParseSnapshot(data)
}

// AddLocalError puts this box into the view as an error with a fixed
// reason (from RejectReasons), when its own record could not be built or
// was refused. It has no sessions and no numbers; no cached snapshot
// stands in for it.
func (v *View) AddLocalError(box, profile, reason string) {
	if !validBox(box) {
		box = "local"
	}
	if !validOptionalID(profile) {
		profile = ""
	}
	if !set(RejectReasons()...)[reason] {
		reason = ReasonLocalBuildFailed
	}
	v.Boxes = append([]Box{{Box: box, Profile: profile, Local: true, Error: reason, ByStatus: []StatusCount{}}}, v.Boxes...)
	v.Totals.Boxes++
	v.Totals.ErrorBoxes++
}

// ExceptBox returns snaps without the ones of box and profile: when this
// box's live record failed, a copy under its name must not stand in.
func ExceptBox(snaps []*Snapshot, box, profile string) []*Snapshot {
	out := make([]*Snapshot, 0, len(snaps))
	for _, s := range snaps {
		if s != nil && s.Box == box && s.Profile == profile {
			continue
		}
		out = append(out, s)
	}
	return out
}

// Merge builds the fleet view of the local snapshot (nil when there is
// none) and the others. A box (box name and profile) seen more than once
// counts once: the local one (built now) always wins, else the newest. A
// snapshot older than staleAfter, or dated more than MaxClockSkew in the
// future, is stale. Unsafe signals of every box head the view; boxes with
// unsafe signals come first, then boxes with any high signal, then by
// name.
func Merge(local *Snapshot, others []*Snapshot, problems []LoadProblem, now time.Time, staleAfter time.Duration) *View {
	if staleAfter <= 0 {
		staleAfter = DefaultStaleAfter
	}
	type pick struct {
		snap  *Snapshot
		local bool
	}
	picked := map[string]pick{}
	var order []string
	consider := func(s *Snapshot, isLocal bool) {
		if s == nil {
			return
		}
		key := s.Box + "\x00" + s.Profile
		cur, ok := picked[key]
		if !ok {
			order = append(order, key)
		}
		// The live local record always stands for this box; among copies
		// the newest wins.
		if !ok || isLocal || (!cur.local && s.TakenAt.After(cur.snap.TakenAt)) {
			picked[key] = pick{snap: s, local: isLocal}
		}
	}
	consider(local, true)
	for _, s := range others {
		consider(s, false)
	}

	v := &View{
		Schema:            ViewSchemaV1,
		GeneratedAt:       now.UTC(),
		StaleAfterSeconds: int64(staleAfter / time.Second),
		Unsafe:            []BoxSignal{},
		Boxes:             make([]Box, 0, len(order)),
		// [] when every snapshot was readable, never omitted.
		Problems: append([]LoadProblem{}, problems...),
	}
	var today, week *Tokens
	for _, key := range order {
		p := picked[key]
		s := p.snap
		age := now.Sub(s.TakenAt)
		b := Box{
			Box:        s.Box,
			Profile:    s.Profile,
			Local:      p.local,
			TakenAt:    s.TakenAt.UTC(),
			AgeSeconds: int64(age / time.Second),
			Stale:      age > staleAfter || age < -MaxClockSkew,
			Sessions:   s.Totals.Sessions,
			WithUsage:  s.Totals.WithUsage,
			Usage:      s.Totals.Usage,
			ByStatus:   s.Totals.ByStatus,
		}
		if sec := s.Security; sec != nil {
			b.SecurityRunAt = sec.LastRunAt
			b.SecurityHigh = max(sec.High, 0)
			for _, u := range sec.Unsafe {
				if u.Severity != "high" {
					continue
				}
				b.HighSignals++
				v.Unsafe = append(v.Unsafe, BoxSignal{Box: s.Box, Signal: u})
			}
		}
		v.Boxes = append(v.Boxes, b)
		v.Totals.Boxes++
		if b.Stale {
			v.Totals.StaleBoxes++
		}
		v.Totals.Sessions = satAddInt(v.Totals.Sessions, s.Totals.Sessions)
		v.Totals.WithUsage = satAddInt(v.Totals.WithUsage, s.Totals.WithUsage)
		v.Totals.WithoutUsage = satAddInt(v.Totals.WithoutUsage, s.Totals.WithoutUsage)
		if s.Totals.Usage.Known {
			v.Totals.Usage.Known = true
			today = addTokens(today, s.Totals.Usage.Today)
			week = addTokens(week, s.Totals.Usage.Last7)
		}
	}
	v.Totals.Usage.Today, v.Totals.Usage.Last7 = today, week
	if v.Totals.Usage.Known {
		if v.Totals.Usage.Today == nil {
			v.Totals.Usage.Today = &Tokens{}
		}
		if v.Totals.Usage.Last7 == nil {
			v.Totals.Usage.Last7 = &Tokens{}
		}
	}
	sort.SliceStable(v.Boxes, func(i, j int) bool {
		a, b := v.Boxes[i], v.Boxes[j]
		if (a.HighSignals > 0) != (b.HighSignals > 0) {
			return a.HighSignals > 0
		}
		if (a.SecurityHigh > 0) != (b.SecurityHigh > 0) {
			return a.SecurityHigh > 0
		}
		if a.Box != b.Box {
			return a.Box < b.Box
		}
		return a.Profile < b.Profile
	})
	sort.SliceStable(v.Unsafe, func(i, j int) bool {
		return v.Unsafe[i].FirstSeen.After(v.Unsafe[j].FirstSeen)
	})
	return v
}

// addTokens adds w into sum (allocated on first use); a nil w adds
// nothing. Sums saturate instead of overflowing.
func addTokens(sum, w *Tokens) *Tokens {
	if w == nil {
		return sum
	}
	if sum == nil {
		sum = &Tokens{}
	}
	sum.Input = satAdd(sum.Input, w.Input)
	sum.Output = satAdd(sum.Output, w.Output)
	sum.CacheRead = satAdd(sum.CacheRead, w.CacheRead)
	sum.CacheWrite = satAdd(sum.CacheWrite, w.CacheWrite)
	sum.Events = satAdd(sum.Events, w.Events)
	sum.CostMicrodollars = satAdd(sum.CostMicrodollars, w.CostMicrodollars)
	sum.UnpricedTokens = satAdd(sum.UnpricedTokens, w.UnpricedTokens)
	return sum
}

// satAddInt adds two counts (each >= 0 after Validate) without wrapping.
func satAddInt(a, b int) int { return int(satAdd(int64(a), int64(b))) }

func satAdd(a, b int64) int64 {
	c := a + b
	switch {
	case a > 0 && b > 0 && c < 0:
		return math.MaxInt64
	case a < 0 && b < 0 && c >= 0:
		return math.MinInt64
	}
	return c
}
