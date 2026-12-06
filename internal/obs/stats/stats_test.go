package stats_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats/statstest"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

var update = flag.Bool("update", false, "rewrite testdata goldens (only for a reviewed, intended change)")

// fixtureDB writes the small fixture and opens it the way the CLI does:
// read-only, query_only.
func fixtureDB(t *testing.T, opts statstest.FixtureOptions) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	if err := statstest.WriteFixture(path, opts); err != nil {
		t.Fatal(err)
	}
	ro, err := statedb.OpenReadOnlyLive(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ro.Close() })
	return ro.DB(), path
}

// acmeQuota is the quota cache of the fixture: only account "acme" reports
// plan limits (so it is a subscription).
func acmeQuota(account string) (stats.Limit, bool) {
	if account != "acme" {
		return stats.Limit{}, false
	}
	five, seven := 42.0, 63.0
	updated := statstest.Now.Add(-10 * time.Minute)
	return stats.Limit{FiveHourPct: &five, SevenDayPct: &seven, UpdatedAt: &updated}, true
}

func build(t *testing.T, db *sql.DB, f stats.Filter) *stats.Report {
	t.Helper()
	r, err := stats.Build(context.Background(), stats.Options{
		DB: db, Box: "box1", Profile: "default", Now: statstest.Now, Location: time.UTC,
		Filter: f, Quota: acmeQuota,
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return r
}

func render(t *testing.T, r *stats.Report, view string, f stats.Format) string {
	t.Helper()
	var buf bytes.Buffer
	if err := stats.Render(&buf, r, view, f); err != nil {
		t.Fatalf("Render(%s): %v", view, err)
	}
	return buf.String()
}

func ids(r *stats.Report) []string {
	out := []string{}
	for _, s := range r.Sessions {
		out = append(out, s.ID)
	}
	return out
}

func session(t *testing.T, r *stats.Report, id string) stats.Session {
	t.Helper()
	for _, s := range r.Sessions {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("session %s not in report: %v", id, ids(r))
	return stats.Session{}
}

// The whole v1 record of the fixture, byte for byte. A diff here is a
// schema or behaviour change and needs review; regenerate with -update
// only for an intended one.
func TestReportGoldenJSON(t *testing.T) {
	db, _ := fixtureDB(t, statstest.FixtureOptions{WithHistory: true})
	got := render(t, build(t, db, stats.Filter{}), "sessions", stats.FormatJSON)
	golden := filepath.Join("testdata", "report_v1.golden.json")
	if *update {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Fatalf("stats JSON differs from %s\n--- got ---\n%s\n--- want ---\n%s", golden, got, want)
	}
	var decoded stats.Report
	if err := json.Unmarshal([]byte(got), &decoded); err != nil {
		t.Fatalf("JSON does not decode into stats.Report: %v", err)
	}
	if decoded.Schema != stats.SchemaV1 || stats.SchemaV1 != "agent-deck.stats/v1" {
		t.Fatalf("schema = %q, want agent-deck.stats/v1", decoded.Schema)
	}
}

// Unknown is not zero: a session with no usage events has nil windows in
// JSON and "n/a" in every human format, never 0 or $0. A session whose
// events are all older than 7 days is known, with real zero windows.
func TestUnknownUsageIsNA(t *testing.T) {
	db, _ := fixtureDB(t, statstest.FixtureOptions{})
	r := build(t, db, stats.Filter{})

	gamma := session(t, r, "s-gamma")
	if gamma.Usage.Known || gamma.Usage.Today != nil || gamma.Usage.Last7 != nil || gamma.Billing != stats.BillingUnknown {
		t.Fatalf("s-gamma (no events) usage = %+v billing=%q, want unknown with nil windows", gamma.Usage, gamma.Billing)
	}
	eps := session(t, r, "s-eps")
	if !eps.Usage.Known || eps.Usage.Last7 == nil || *eps.Usage.Last7 != (stats.TokenWindow{}) || eps.Usage.Today == nil {
		t.Fatalf("s-eps (events 10 days old) usage = %+v, want known, zero windows", eps.Usage)
	}

	js := render(t, &stats.Report{Schema: r.Schema, Sessions: []stats.Session{gamma}}, "sessions", stats.FormatJSON)
	if !strings.Contains(js, `"today": null`) || !strings.Contains(js, `"last_7d": null`) {
		t.Fatalf("JSON of an unknown session must carry null windows:\n%s", js)
	}

	for _, f := range []stats.Format{stats.FormatText, stats.FormatMarkdown} {
		for _, view := range []string{"sessions", "costs"} {
			out := render(t, r, view, f)
			var line string
			for _, l := range strings.Split(out, "\n") {
				if strings.Contains(l, "agy explore") || (view == "costs" && strings.Contains(l, "antigravity")) {
					line = l
				}
			}
			if line == "" {
				t.Fatalf("%s/%v: no row for the unknown session:\n%s", view, f, out)
			}
			if !strings.Contains(line, "n/a") || strings.Contains(line, "$0") {
				t.Fatalf("%s/%v: unknown usage must print n/a, never 0 or $0: %q", view, f, line)
			}
		}
	}
}

func TestArchivedExcludedByDefault(t *testing.T) {
	db, _ := fixtureDB(t, statstest.FixtureOptions{})
	r := build(t, db, stats.Filter{})
	for _, id := range ids(r) {
		if id == "s-delta" {
			t.Fatalf("archived s-delta in the default report: %v", ids(r))
		}
	}
	if r.Totals.Sessions != 4 || r.Totals.Archived != 0 {
		t.Fatalf("totals = %+v, want 4 sessions, 0 archived", r.Totals)
	}
	all := build(t, db, stats.Filter{IncludeArchived: true})
	if d := session(t, all, "s-delta"); !d.Archived {
		t.Fatalf("s-delta not marked archived with IncludeArchived: %+v", d)
	}
	if all.Totals.Sessions != 5 || all.Totals.Archived != 1 {
		t.Fatalf("totals with archived = %+v, want 5 sessions, 1 archived", all.Totals)
	}
}

func TestFiltersAndOrder(t *testing.T) {
	db, _ := fixtureDB(t, statstest.FixtureOptions{})
	for _, tc := range []struct {
		name   string
		filter stats.Filter
		want   []string
	}{
		// Sorted by status (waiting, error, running, starting, queued, idle,
		// stopped), then most recent activity first.
		{"default order", stats.Filter{}, []string{"s-alpha", "s-eps", "s-beta", "s-gamma"}},
		{"tool", stats.Filter{Tools: []string{"claude"}}, []string{"s-alpha"}},
		{"group and subgroups", stats.Filter{Groups: []string{"work"}}, []string{"s-alpha", "s-beta"}},
		{"group exact", stats.Filter{Groups: []string{"work/core"}}, []string{"s-beta"}},
		{"group prefix is not a path prefix", stats.Filter{Groups: []string{"wor"}}, []string{}},
		{"account", stats.Filter{Accounts: []string{"acme"}}, []string{"s-alpha"}},
		{"account archived", stats.Filter{Accounts: []string{"acme"}, IncludeArchived: true}, []string{"s-alpha", "s-delta"}},
		{"statuses", stats.Filter{Statuses: []string{"idle", "error"}}, []string{"s-eps", "s-gamma"}},
		{"since", stats.Filter{Since: 2 * time.Hour}, []string{"s-alpha", "s-beta"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := build(t, db, tc.filter)
			if got := ids(r); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ids = %v, want %v", got, tc.want)
			}
			if tc.filter.Since > 0 && r.Filter.SinceSeconds != int64(tc.filter.Since/time.Second) {
				t.Fatalf("filter echo since_seconds = %d", r.Filter.SinceSeconds)
			}
		})
	}
}

// Building the record never writes: the state.db bytes and mtime are
// unchanged, and the handle the CLI uses is query_only.
func TestBuildLeavesStateDBUnchanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	if err := statstest.WriteFixture(path, statstest.FixtureOptions{WithHistory: true}); err != nil {
		t.Fatal(err)
	}
	fingerprint := func() string {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		return info.ModTime().String() + string(sum[:])
	}
	before := fingerprint()
	ro, err := statedb.OpenReadOnlyLive(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, view := range stats.ViewNames() {
		r := build(t, ro.DB(), stats.Filter{IncludeArchived: true})
		for _, f := range []stats.Format{stats.FormatText, stats.FormatMarkdown, stats.FormatJSON} {
			render(t, r, view, f)
		}
	}
	if err := ro.Close(); err != nil {
		t.Fatal(err)
	}
	if after := fingerprint(); after != before {
		t.Fatal("building stats changed state.db")
	}
}

// No state.db yet is an empty, valid record, not an error.
func TestBuildWithoutStateDB(t *testing.T) {
	r, err := stats.Build(context.Background(), stats.Options{Box: "box1", Profile: "p", Now: statstest.Now, Location: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	if r.Schema != stats.SchemaV1 || r.Sources.StateDB || r.Sessions == nil || len(r.Sessions) != 0 {
		t.Fatalf("empty report = %+v", r)
	}
	js := render(t, r, "sessions", stats.FormatJSON)
	if !strings.Contains(js, `"sessions": []`) {
		t.Fatalf("an empty report must carry sessions: [] not null:\n%s", js)
	}
}

// Without a status_history table (a state.db from before it existed) the
// record skips history instead of failing.
func TestStatusHistoryOptional(t *testing.T) {
	db, _ := fixtureDB(t, statstest.FixtureOptions{})
	r := build(t, db, stats.Filter{})
	if r.Sources.StatusHistory || r.Status.HistoryAvailable {
		t.Fatalf("sources = %+v, history_available = %v, want no status history", r.Sources, r.Status.HistoryAvailable)
	}
	for _, s := range r.Sessions {
		if s.History != nil {
			t.Fatalf("%s has history without a status_history table", s.ID)
		}
	}
	for _, c := range r.Status.Counts {
		if c.SecondsToday != nil {
			t.Fatalf("status %s has seconds_today without history", c.Status)
		}
	}
	if !r.Sources.StatusChanges || !r.Sources.CostEvents || !r.Sources.Substates || !r.Sources.StateDB {
		t.Fatalf("sources = %+v, want state_db, status_changes, substates and cost_events", r.Sources)
	}
}

func TestStatusHistoryTimeToday(t *testing.T) {
	db, _ := fixtureDB(t, statstest.FixtureOptions{WithHistory: true})
	r := build(t, db, stats.Filter{})
	alpha := session(t, r, "s-alpha")
	if alpha.History == nil {
		t.Fatal("s-alpha has no history")
	}
	wantTrans := []stats.Transition{
		{Status: "idle", At: time.Date(2026, 12, 6, 8, 0, 0, 0, time.UTC)},
		{Status: "running", At: time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)},
		{Status: "waiting", At: time.Date(2026, 12, 6, 11, 55, 0, 0, time.UTC)},
	}
	if !reflect.DeepEqual(alpha.History.Transitions, wantTrans) {
		t.Fatalf("transitions = %+v, want %+v", alpha.History.Transitions, wantTrans)
	}
	// running from midnight (carried from yesterday) to 08:00 and 10:00-11:55.
	wantDwell := []stats.Dwell{{Status: "running", Seconds: 35700}, {Status: "idle", Seconds: 7200}, {Status: "waiting", Seconds: 300}}
	if !reflect.DeepEqual(alpha.History.TimeToday, wantDwell) {
		t.Fatalf("time today = %+v, want %+v", alpha.History.TimeToday, wantDwell)
	}
	gamma := session(t, r, "s-gamma")
	if gamma.History == nil || len(gamma.History.Transitions) != 0 || len(gamma.History.TimeToday) != 0 {
		t.Fatalf("s-gamma (no rows) history = %+v, want empty", gamma.History)
	}
	byStatus := map[string]*int64{}
	for _, c := range r.Status.Counts {
		byStatus[c.Status] = c.SecondsToday
	}
	if p := byStatus["running"]; p == nil || *p != 35700+1800 {
		t.Fatalf("running seconds today = %v, want 37500", p)
	}
	// s-eps has been in error since yesterday (status_changes).
	if p := byStatus["error"]; p == nil || *p != 12*3600 {
		t.Fatalf("error seconds today = %v, want 43200", p)
	}
	if out := render(t, r, "status", stats.FormatText); !strings.Contains(out, "waiting") || !strings.Contains(out, "10h25m") {
		t.Fatalf("status view does not show time in state today:\n%s", out)
	}
}

// Free-form metadata is scrubbed and working_on never carries more than
// title, description, substate and branch.
func TestWorkingOnIsScrubbedMetadata(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	if err := statstest.WriteFixture(path, statstest.FixtureOptions{}); err != nil {
		t.Fatal(err)
	}
	rw, err := statedb.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	const secret = "sk-ant-api03-FIXTURESECRETVALUE1234567890"
	if _, err := rw.DB().Exec(`UPDATE instances SET auto_name_description = ? WHERE id = 's-beta'`, "rotate key "+secret); err != nil {
		t.Fatal(err)
	}
	_ = rw.Close()
	ro, err := statedb.OpenReadOnlyLive(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	r := build(t, ro.DB(), stats.Filter{})
	for _, f := range []stats.Format{stats.FormatText, stats.FormatMarkdown, stats.FormatJSON} {
		if out := render(t, r, "sessions", f); strings.Contains(out, secret) {
			t.Fatalf("secret-shaped description reached %v output", f)
		}
	}
	alpha := session(t, r, "s-alpha")
	if alpha.WorkingOn != "Fixing the OAuth login redirect (permission) on feat/login" {
		t.Fatalf("working_on = %q", alpha.WorkingOn)
	}
	if beta := session(t, r, "s-beta"); beta.WorkingOn != "rotate key [redacted]" {
		t.Fatalf("working_on = %q", beta.WorkingOn)
	}
}

func TestBillingAndLimit(t *testing.T) {
	db, _ := fixtureDB(t, statstest.FixtureOptions{})
	r := build(t, db, stats.Filter{})
	alpha := session(t, r, "s-alpha")
	if alpha.Billing != stats.BillingSubscription || alpha.Limit == nil || *alpha.Limit.FiveHourPct != 42 {
		t.Fatalf("s-alpha billing=%q limit=%+v, want subscription with 42%% 5h", alpha.Billing, alpha.Limit)
	}
	if beta := session(t, r, "s-beta"); beta.Billing != stats.BillingEstimate || beta.Limit != nil {
		t.Fatalf("s-beta billing=%q limit=%+v, want estimate, no limit", beta.Billing, beta.Limit)
	}
	if !r.Sources.Quota {
		t.Fatal("sources.quota false with a quota lookup that answered")
	}
	// 7d window of s-alpha: three events (2h, 1h, 72h ago).
	want := stats.TokenWindow{Input: 8000, Output: 2700, CacheRead: 50000, CacheWrite: 13000, Events: 3, CostMicrodollars: 500000}
	if alpha.Usage.Last7 == nil || *alpha.Usage.Last7 != want {
		t.Fatalf("s-alpha last_7d = %+v, want %+v", alpha.Usage.Last7, want)
	}
	if out := render(t, r, "sessions", stats.FormatText); !strings.Contains(out, "42%/63%") {
		t.Fatalf("limit column missing:\n%s", out)
	}
}

func TestViewsAndSections(t *testing.T) {
	names := stats.ViewNames()
	for _, want := range []string{"sessions", "costs", "status"} {
		found := false
		for _, n := range names {
			found = found || n == want
		}
		if !found {
			t.Fatalf("view %q missing from %v", want, names)
		}
	}
	if names[0] != "sessions" {
		t.Fatalf("default view = %q, want sessions", names[0])
	}
	db, _ := fixtureDB(t, statstest.FixtureOptions{})
	r := build(t, db, stats.Filter{})
	if err := stats.Render(&bytes.Buffer{}, r, "bogus", stats.FormatText); err == nil {
		t.Fatal("unknown view rendered without error")
	}
	costs := render(t, r, "costs", stats.FormatText)
	for _, want := range []string{"/home/u/src/api", "acme", "codex", "subscription"} {
		if !strings.Contains(costs, want) {
			t.Fatalf("costs view lacks %q:\n%s", want, costs)
		}
	}
	md := render(t, r, "sessions", stats.FormatMarkdown)
	if !strings.Contains(md, "| status |") || !strings.Contains(md, "| --- |") {
		t.Fatalf("markdown view is not a table:\n%s", md)
	}
	text := render(t, r, "sessions", stats.FormatText)
	if !strings.Contains(text, "box1/default") || !strings.Contains(text, "4 sessions") {
		t.Fatalf("text view lacks the box/profile summary line:\n%s", text)
	}
}

// fixtureWithEdits writes the small fixture, applies edit through a
// writable handle, and reopens it read-only the way the CLI does.
func fixtureWithEdits(t *testing.T, opts statstest.FixtureOptions, edit func(*sql.DB)) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	if err := statstest.WriteFixture(path, opts); err != nil {
		t.Fatal(err)
	}
	rw, err := statedb.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	edit(rw.DB())
	if err := rw.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := statedb.OpenReadOnlyLive(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ro.Close() })
	return ro.DB()
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// A session created a moment ago that nobody has opened or sent to yet is
// active: created_at counts as activity.
func TestCreatedAtCountsAsActivity(t *testing.T) {
	created := statstest.Now.Add(-20 * time.Minute)
	db := fixtureWithEdits(t, statstest.FixtureOptions{}, func(db *sql.DB) {
		mustExec(t, db, `INSERT INTO instances (id, title, project_path, group_path, tool, status, created_at, last_accessed)
			VALUES ('s-new', 'new one', '/home/u/src/new', 'lab', 'claude', 'idle', ?, 0)`, created.Unix())
		// The insert trigger stamped status_changes with the real clock,
		// which on the fixture's own date can fall between created_at and
		// the report time: pin it to the creation time.
		mustExec(t, db, `UPDATE status_changes SET changed_at = ? WHERE id = 's-new'`, created.UnixMilli())
	})
	r := build(t, db, stats.Filter{Since: time.Hour})
	s := session(t, r, "s-new")
	if s.LastActivity == nil || !s.LastActivity.Equal(created) {
		t.Fatalf("s-new last_activity = %v, want created_at %v", s.LastActivity, created)
	}
}

// status_history rows in mixed units (seconds and milliseconds), written
// out of time order, still sort by real time and keep the midnight status.
func TestStatusHistoryMixedUnits(t *testing.T) {
	db := fixtureWithEdits(t, statstest.FixtureOptions{WithHistory: true}, func(db *sql.DB) {
		cols, ok, err := stats.DetectHistory(db)
		if err != nil || !ok {
			t.Fatalf("DetectHistory: ok=%v err=%v", ok, err)
		}
		//nolint:gosec // G201: column names come from DetectHistory's allow-list
		q := fmt.Sprintf(`INSERT INTO status_history (%s, %s, %s, %s) VALUES (?, ?, ?, ?)`, cols.ID, cols.Status, cols.At, cols.Prev)
		// Newest rowid, stored in seconds, earlier in the day than the
		// millisecond row before it. Real changes (a status left), not seeds.
		mustExec(t, db, q, "s-beta", "waiting", time.Date(2026, 12, 6, 11, 45, 0, 0, time.UTC).Unix(), "running")
		mustExec(t, db, q, "s-beta", "idle", time.Date(2026, 12, 6, 11, 0, 0, 0, time.UTC).Unix(), "stopped")
	})
	r := build(t, db, stats.Filter{})
	beta := session(t, r, "s-beta")
	want := []stats.Transition{
		{Status: "idle", At: time.Date(2026, 12, 6, 11, 0, 0, 0, time.UTC)},
		{Status: "running", At: time.Date(2026, 12, 6, 11, 30, 0, 0, time.UTC)},
		{Status: "waiting", At: time.Date(2026, 12, 6, 11, 45, 0, 0, time.UTC)},
	}
	if beta.History == nil || !reflect.DeepEqual(beta.History.Transitions, want) {
		t.Fatalf("s-beta transitions = %+v, want %+v", beta.History, want)
	}
	alpha := session(t, r, "s-alpha")
	wantDwell := []stats.Dwell{{Status: "running", Seconds: 35700}, {Status: "idle", Seconds: 7200}, {Status: "waiting", Seconds: 300}}
	if alpha.History == nil || !reflect.DeepEqual(alpha.History.TimeToday, wantDwell) {
		t.Fatalf("s-alpha time today = %+v, want %+v", alpha.History, wantDwell)
	}
}

// With no state.db the status view still lists the known statuses, at 0.
func TestStatusCountsWithoutStateDB(t *testing.T) {
	r, err := stats.Build(context.Background(), stats.Options{Box: "box1", Profile: "p", Now: statstest.Now, Location: time.UTC})
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, c := range r.Status.Counts {
		if c.Sessions != 0 {
			t.Fatalf("status %s counts %d sessions in an empty profile", c.Status, c.Sessions)
		}
		got = append(got, c.Status)
	}
	want := []string{"waiting", "error", "running", "starting", "queued", "idle", "stopped"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("statuses = %v, want %v", got, want)
	}
	if out := render(t, r, "status", stats.FormatText); !strings.Contains(out, "waiting") {
		t.Fatalf("status view of an empty profile lists no statuses:\n%s", out)
	}
}

// Every stored string a table prints is stripped of control characters,
// not only title, description, branch and path.
func TestDisplayFieldsAreCleaned(t *testing.T) {
	const esc = "\x1b[2J"
	db := fixtureWithEdits(t, statstest.FixtureOptions{}, func(db *sql.DB) {
		mustExec(t, db, `UPDATE instances SET tool = ?, group_path = ?, account = ?, status = ? WHERE id = 's-gamma'`,
			"agy"+esc, "lab"+esc, "acct"+esc, "idle"+esc)
		mustExec(t, db, `INSERT INTO session_substates (id, substate, detail, changed_at, observed_at) VALUES ('s-gamma', ?, '', 0, 0)`,
			"think"+esc)
	})
	r := build(t, db, stats.Filter{})
	for _, view := range stats.ViewNames() {
		for _, f := range []stats.Format{stats.FormatText, stats.FormatMarkdown, stats.FormatJSON} {
			if out := render(t, r, view, f); strings.Contains(out, "\x1b") {
				t.Fatalf("%s/%v output carries an escape sequence:\n%q", view, f, out)
			}
		}
	}
}

// A Claude session on the default login (no account slot) reads the
// default login's quota: the lookup gets "" and the session shows as a
// subscription. Other tools without an account are not looked up.
func TestDefaultLoginQuota(t *testing.T) {
	db := fixtureWithEdits(t, statstest.FixtureOptions{}, func(db *sql.DB) {
		mustExec(t, db, `UPDATE instances SET tool = 'claude', account = '' WHERE id = 's-beta'`)
	})
	var asked []string
	quota := func(account string) (stats.Limit, bool) {
		asked = append(asked, account)
		if account == "" {
			five := 10.0
			return stats.Limit{FiveHourPct: &five}, true
		}
		return acmeQuota(account)
	}
	r, err := stats.Build(context.Background(), stats.Options{
		DB: db, Box: "box1", Profile: "default", Now: statstest.Now, Location: time.UTC, Quota: quota,
	})
	if err != nil {
		t.Fatal(err)
	}
	beta := session(t, r, "s-beta")
	if beta.Billing != stats.BillingSubscription || beta.Limit == nil || *beta.Limit.FiveHourPct != 10 {
		t.Fatalf("s-beta (claude, default login) billing=%q limit=%+v, want subscription 10%%", beta.Billing, beta.Limit)
	}
	if eps := session(t, r, "s-eps"); eps.Limit != nil {
		t.Fatalf("s-eps (shell, no account) has a limit: %+v", eps.Limit)
	}
	if len(asked) != 2 {
		t.Fatalf("quota lookups = %q, want one per distinct account (acme, default login)", asked)
	}
}

// With history, a session with no rows near today takes its midnight status
// from status_changes when that change is older than today.
func TestStatusHistoryPriorFromStatusChanges(t *testing.T) {
	db, _ := fixtureDB(t, statstest.FixtureOptions{WithHistory: true})
	r := build(t, db, stats.Filter{})
	eps := session(t, r, "s-eps")
	want := []stats.Dwell{{Status: "error", Seconds: 12 * 3600}}
	if eps.History == nil || !reflect.DeepEqual(eps.History.TimeToday, want) {
		t.Fatalf("s-eps (error since yesterday) time today = %+v, want %+v", eps.History, want)
	}
}

// A cost_events table from an older or partial schema, without the token
// and cost columns stats sums, makes usage unavailable (n/a), not an error.
func TestCostEventsOlderShapeIsUnavailable(t *testing.T) {
	db := fixtureWithEdits(t, statstest.FixtureOptions{}, func(db *sql.DB) {
		mustExec(t, db, `DROP TABLE cost_events`)
		mustExec(t, db, `CREATE TABLE cost_events (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, timestamp DATETIME, model TEXT)`)
		mustExec(t, db, `INSERT INTO cost_events (id, session_id, timestamp, model) VALUES ('e1', 's-alpha', ?, 'm')`,
			statstest.Now.UTC().Format(time.RFC3339))
	})
	r := build(t, db, stats.Filter{})
	if r.Sources.CostEvents {
		t.Fatalf("sources.cost_events = true for a cost_events table without token columns")
	}
	for _, s := range r.Sessions {
		if s.Usage.Known || s.Billing != stats.BillingUnknown {
			t.Fatalf("%s usage = %+v billing=%q, want unknown", s.ID, s.Usage, s.Billing)
		}
	}
}

// Usage outside the report is not consulted: a filtered report knows the
// usage of its own sessions, in and out of the window, and nothing else.
func TestKnownUsageFollowsReportSessions(t *testing.T) {
	db, _ := fixtureDB(t, statstest.FixtureOptions{})
	r := build(t, db, stats.Filter{Statuses: []string{"error", "idle"}})
	if eps := session(t, r, "s-eps"); !eps.Usage.Known {
		t.Fatalf("s-eps (events 10 days old) usage unknown in a filtered report")
	}
	if gamma := session(t, r, "s-gamma"); gamma.Usage.Known {
		t.Fatalf("s-gamma (no events) usage known")
	}
	if r.Totals.WithUsage != 1 || r.Totals.WithoutUsage != 1 {
		t.Fatalf("totals = %+v, want 1 with usage, 1 without", r.Totals)
	}
}

// History rows today but none in the lookback: a status_changes stamp from
// before midnight still says what held at midnight.
func TestStatusHistoryPriorFromStatusChangesWithRowsToday(t *testing.T) {
	db := fixtureWithEdits(t, statstest.FixtureOptions{WithHistory: true}, func(db *sql.DB) {
		cols, ok, err := stats.DetectHistory(db)
		if err != nil || !ok {
			t.Fatalf("DetectHistory: ok=%v err=%v", ok, err)
		}
		//nolint:gosec // G201: column names come from DetectHistory's allow-list
		q := fmt.Sprintf(`INSERT INTO status_history (%s, %s, %s) VALUES (?, ?, ?)`, cols.ID, cols.Status, cols.At)
		mustExec(t, db, q, "s-eps", "error", time.Date(2026, 12, 6, 6, 0, 0, 0, time.UTC).UnixMilli())
	})
	r := build(t, db, stats.Filter{})
	eps := session(t, r, "s-eps")
	want := []stats.Dwell{{Status: "error", Seconds: 12 * 3600}}
	if eps.History == nil || !reflect.DeepEqual(eps.History.TimeToday, want) {
		t.Fatalf("s-eps time today = %+v, want %+v", eps.History, want)
	}
}

// Only Claude sessions read the (Claude-only) quota cache: a Codex session
// on a named account gets no Claude plan limits and stays an estimate, even
// when it comes before a Claude session on the same account.
func TestQuotaOnlyForClaudeSessions(t *testing.T) {
	db := fixtureWithEdits(t, statstest.FixtureOptions{}, func(db *sql.DB) {
		mustExec(t, db, `UPDATE instances SET account = 'acme' WHERE id = 's-beta'`)
		// s-beta (codex) is read before s-alpha (claude).
		mustExec(t, db, `UPDATE instances SET rowid = -1 WHERE id = 's-beta'`)
	})
	var asked []string
	quota := func(account string) (stats.Limit, bool) {
		asked = append(asked, account)
		return acmeQuota(account)
	}
	r, err := stats.Build(context.Background(), stats.Options{
		DB: db, Box: "box1", Profile: "default", Now: statstest.Now, Location: time.UTC, Quota: quota,
	})
	if err != nil {
		t.Fatal(err)
	}
	beta := session(t, r, "s-beta")
	if beta.Limit != nil || beta.Billing != stats.BillingEstimate {
		t.Fatalf("s-beta (codex, account acme) limit=%+v billing=%q, want no limit, estimate", beta.Limit, beta.Billing)
	}
	alpha := session(t, r, "s-alpha")
	if alpha.Limit == nil || alpha.Billing != stats.BillingSubscription {
		t.Fatalf("s-alpha (claude, account acme) limit=%+v billing=%q, want subscription", alpha.Limit, alpha.Billing)
	}
	if !reflect.DeepEqual(asked, []string{"acme"}) {
		t.Fatalf("quota lookups = %q, want only acme for the claude session", asked)
	}
}

// Filters match the cleaned values the output shows: a value copied from
// the output selects the session even when the stored one carried controls.
func TestFiltersMatchCleanedValues(t *testing.T) {
	db := fixtureWithEdits(t, statstest.FixtureOptions{}, func(db *sql.DB) {
		mustExec(t, db, `UPDATE instances SET tool = ?, group_path = ?, account = ?, status = ? WHERE id = 's-gamma'`,
			"agy\u202e", "lab\x07/x", "acct\u200b", "idle\x00")
	})
	for _, f := range []stats.Filter{
		{Tools: []string{"agy"}}, {Groups: []string{"lab/x"}}, {Accounts: []string{"acct"}}, {Statuses: []string{"idle"}},
	} {
		r := build(t, db, f)
		if got := ids(r); !reflect.DeepEqual(got, []string{"s-gamma"}) {
			t.Fatalf("filter %+v ids = %v, want [s-gamma]", f, got)
		}
	}
}

// A timestamp after the report time is shown as such, not as "<1m".
func TestFutureTimestampAge(t *testing.T) {
	future := statstest.Now.Add(time.Hour)
	r := &stats.Report{Schema: stats.SchemaV1, GeneratedAt: statstest.Now, Sessions: []stats.Session{
		{ID: "s", Title: "t", Status: "idle", StatusSince: &future, LastActivity: &future},
	}}
	r.Totals.Sessions = 1
	out := render(t, r, "sessions", stats.FormatText)
	if strings.Contains(out, "<1m") || !strings.Contains(out, "future") {
		t.Fatalf("future timestamps render as:\n%s", out)
	}
}

// A Markdown cell never breaks its table, whatever the text holds.
func TestMarkdownCellsStayOnOneLine(t *testing.T) {
	r := &stats.Report{Schema: stats.SchemaV1, GeneratedAt: statstest.Now, Sessions: []stats.Session{
		{ID: "s", Title: "one\ntwo\r\nthree\rfour|five", Status: "idle"},
	}}
	r.Totals.Sessions = 1
	out := render(t, r, "sessions", stats.FormatMarkdown)
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "|") != strings.HasSuffix(line, "|") ||
			(line != "" && !strings.HasPrefix(line, "|") && strings.Contains(line, "two")) {
			t.Fatalf("markdown table broken at %q:\n%s", line, out)
		}
	}
	if !strings.Contains(out, `one two three four\|five`) {
		t.Fatalf("title cell not joined onto one line:\n%s", out)
	}
}

// A seed row (status_history row with no status left) is what a save writes
// the first time it records a session, e.g. for every dormant session right
// after an upgrade. It is not activity and not a transition: a session idle
// for ten days stays out of --since 7d, and time in state comes from the
// status_changes stamp, not from the seed's time.
func TestStatusHistorySeedRowIsNotActivity(t *testing.T) {
	dormant := statstest.Now.Add(-10 * 24 * time.Hour)
	gammaSince := statstest.Now.Add(-3 * time.Hour)
	db := fixtureWithEdits(t, statstest.FixtureOptions{WithHistory: true}, func(db *sql.DB) {
		cols, ok, err := stats.DetectHistory(db)
		if err != nil || !ok || cols.Prev == "" {
			t.Fatalf("DetectHistory: cols=%+v ok=%v err=%v, want a status-left column", cols, ok, err)
		}
		mustExec(t, db, `INSERT INTO instances (id, title, project_path, group_path, tool, status, created_at, last_accessed)
			VALUES ('s-dorm', 'dormant', '/home/u/src/old', 'lab', 'claude', 'idle', ?, ?)`, dormant.Unix(), dormant.Unix())
		mustExec(t, db, `INSERT OR REPLACE INTO status_changes (id, status, changed_at) VALUES ('s-dorm', 'idle', ?)`, dormant.UnixMilli())
		mustExec(t, db, `DELETE FROM status_history WHERE instance_id IN ('s-dorm', 's-gamma')`)
		//nolint:gosec // G201: column names come from DetectHistory's allow-list
		q := fmt.Sprintf(`INSERT INTO status_history (%s, %s, %s, %s) VALUES (?, ?, ?, NULL)`, cols.ID, cols.Status, cols.At, cols.Prev)
		mustExec(t, db, q, "s-dorm", "idle", statstest.Now.Add(-time.Minute).UnixMilli())
		mustExec(t, db, q, "s-gamma", "idle", statstest.Now.Add(-10*time.Minute).UnixMilli())
	})

	r := build(t, db, stats.Filter{Since: 7 * 24 * time.Hour})
	for _, s := range r.Sessions {
		if s.ID == "s-dorm" {
			t.Fatalf("s-dorm (inactive 10 days, seed row a minute ago) in --since 7d: last_activity %v", s.LastActivity)
		}
	}

	r = build(t, db, stats.Filter{})
	dorm := session(t, r, "s-dorm")
	if dorm.LastActivity == nil || !dorm.LastActivity.Equal(dormant.Truncate(time.Second)) {
		t.Fatalf("s-dorm last_activity = %v, want %v", dorm.LastActivity, dormant)
	}
	if dorm.History == nil || len(dorm.History.Transitions) != 0 {
		t.Fatalf("s-dorm transitions = %+v, want none", dorm.History)
	}
	if want := []stats.Dwell{{Status: "idle", Seconds: 12 * 3600}}; !reflect.DeepEqual(dorm.History.TimeToday, want) {
		t.Fatalf("s-dorm time today = %+v, want %+v", dorm.History.TimeToday, want)
	}
	gamma := session(t, r, "s-gamma")
	if gamma.History == nil || len(gamma.History.Transitions) != 0 {
		t.Fatalf("s-gamma transitions = %+v, want none", gamma.History)
	}
	if want := []stats.Dwell{{Status: "idle", Seconds: int64(statstest.Now.Sub(gammaSince) / time.Second)}}; !reflect.DeepEqual(gamma.History.TimeToday, want) {
		t.Fatalf("s-gamma time today = %+v, want %+v (since its status_changes stamp)", gamma.History.TimeToday, want)
	}
	if gamma.LastActivity == nil || gamma.LastActivity.After(gammaSince) {
		t.Fatalf("s-gamma last_activity = %v, want no later than %v", gamma.LastActivity, gammaSince)
	}
}

// Key-shaped values planted in every stored metadata field never reach any
// view in any format: not only title and description pass the scrubber, but
// id, tool, group, account, project path, status, substate, branch and the
// status history too.
func TestEveryStoredFieldIsSecretScrubbed(t *testing.T) {
	gh := "ghp_" + strings.Repeat("A1b2C3d4E5", 3) + "f6G7h8"
	ant := "sk-ant-api03-" + strings.Repeat("Zy9Xw8Vu7T", 4)
	aws := "AKIA" + "ABCDEFGHIJKLMNOP"
	if len(gh) != 40 {
		t.Fatalf("ghp_ token is %d chars, want 4+36", len(gh))
	}
	secrets := []string{gh, ant, aws}
	id := "s-" + gh
	db := fixtureWithEdits(t, statstest.FixtureOptions{WithHistory: true}, func(db *sql.DB) {
		mustExec(t, db, `UPDATE instances SET tool = ?, group_path = ?, account = ?, project_path = ?, status = ?, worktree_branch = ?
			WHERE id = 's-gamma'`,
			"agy "+ant, "lab/"+gh, "acct "+aws, "/home/u/"+gh+"/src", "idle "+gh, "feat/"+ant)
		mustExec(t, db, `INSERT INTO session_substates (id, substate, detail, changed_at, observed_at) VALUES ('s-gamma', ?, '', 0, 0)`,
			"think "+aws)
		mustExec(t, db, `INSERT INTO instances (id, title, project_path, group_path, tool, status, created_at, last_accessed)
			VALUES (?, 'planted id', '/home/u/src/x', 'lab', 'shell', 'idle', ?, ?)`,
			id, statstest.Now.Add(-time.Hour).Unix(), statstest.Now.Add(-time.Hour).Unix())
		cols, ok, err := stats.DetectHistory(db)
		if err != nil || !ok {
			t.Fatalf("DetectHistory: ok=%v err=%v", ok, err)
		}
		//nolint:gosec // G201: column names come from DetectHistory's allow-list
		q := fmt.Sprintf(`INSERT INTO status_history (%s, %s, %s) VALUES (?, ?, ?)`, cols.ID, cols.Status, cols.At)
		// One row before midnight (the prior status) and one today.
		mustExec(t, db, q, "s-gamma", "running "+ant, statstest.Now.Add(-20*time.Hour).UnixMilli())
		mustExec(t, db, q, "s-gamma", "waiting "+gh, statstest.Now.Add(-2*time.Hour).UnixMilli())
	})
	noSessionFields := map[string]bool{"security": true, "harnesses": true, "errors": true}
	for _, f := range []stats.Filter{{}, {IncludeArchived: true}} {
		r := build(t, db, f)
		if len(r.Sessions) < 5 {
			t.Fatalf("report has %d sessions: %v", len(r.Sessions), ids(r))
		}
		for _, view := range stats.ViewNames() {
			for _, format := range []stats.Format{stats.FormatText, stats.FormatMarkdown, stats.FormatJSON} {
				out := render(t, r, view, format)
				for _, s := range secrets {
					if strings.Contains(out, s) {
						t.Fatalf("%s/%v output carries planted secret %q:\n%s", view, format, s[:8], out)
					}
				}
				// security, harnesses and errors print no state.db
				// session field here (no stored signals, links or
				// errors), so they have nothing to redact.
				if !noSessionFields[view] && !strings.Contains(out, "[redacted]") {
					t.Fatalf("%s/%v output shows no [redacted] marker:\n%s", view, format, out)
				}
			}
		}
	}
}

// Status strings read from status_history are cleaned like every other
// printed field: no control or escape sequences reach the terminal.
func TestHistoryStatusesAreCleaned(t *testing.T) {
	const esc = "\x1b[2J"
	db := fixtureWithEdits(t, statstest.FixtureOptions{WithHistory: true}, func(db *sql.DB) {
		cols, ok, err := stats.DetectHistory(db)
		if err != nil || !ok {
			t.Fatalf("DetectHistory: ok=%v err=%v", ok, err)
		}
		//nolint:gosec // G201: column names come from DetectHistory's allow-list
		q := fmt.Sprintf(`INSERT INTO status_history (%s, %s, %s) VALUES (?, ?, ?)`, cols.ID, cols.Status, cols.At)
		mustExec(t, db, q, "s-gamma", "idle"+esc, statstest.Now.Add(-20*time.Hour).UnixMilli())
		mustExec(t, db, q, "s-gamma", "think"+esc, statstest.Now.Add(-time.Hour).UnixMilli())
	})
	r := build(t, db, stats.Filter{})
	for _, view := range stats.ViewNames() {
		for _, f := range []stats.Format{stats.FormatText, stats.FormatMarkdown, stats.FormatJSON} {
			if out := render(t, r, view, f); strings.Contains(out, "\x1b") || strings.Contains(out, `\u001b`) {
				t.Fatalf("%s/%v output carries an escape sequence:\n%q", view, f, out)
			}
		}
	}
}

// cost_events timestamps with fractional seconds count by their real time:
// an event half a second after the start of today or of the 7-day window is
// inside it, and one just before midnight is in the 7 days but not today.
func TestUsageWindowsFractionalSeconds(t *testing.T) {
	dayStart := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	weekStart := statstest.Now.Add(-7 * 24 * time.Hour)
	db := fixtureWithEdits(t, statstest.FixtureOptions{}, func(db *sql.DB) {
		for i, ts := range []string{
			dayStart.Add(500 * time.Millisecond).Format(time.RFC3339Nano),   // today
			dayStart.Format("2006-01-02T15:04:05.000Z"),                     // today, exactly at the bound
			dayStart.Add(-100 * time.Millisecond).Format(time.RFC3339Nano),  // 7d only
			weekStart.Add(500 * time.Millisecond).Format(time.RFC3339Nano),  // 7d only
			weekStart.Add(-500 * time.Millisecond).Format(time.RFC3339Nano), // outside
		} {
			mustExec(t, db, `INSERT INTO cost_events (id, session_id, timestamp, model, input_tokens, output_tokens,
					cache_read_tokens, cache_write_tokens, cost_microdollars)
				VALUES (?, 's-gamma', ?, 'fixture-model', 1, 1, 0, 0, 10)`, fmt.Sprintf("frac-%d", i), ts)
		}
	})
	g := session(t, build(t, db, stats.Filter{}), "s-gamma")
	if !g.Usage.Known || g.Usage.Today == nil || g.Usage.Last7 == nil {
		t.Fatalf("s-gamma usage = %+v, want known", g.Usage)
	}
	if g.Usage.Today.Events != 2 || g.Usage.Last7.Events != 4 {
		t.Fatalf("s-gamma events today=%d 7d=%d, want 2 and 4", g.Usage.Today.Events, g.Usage.Last7.Events)
	}
}

// History is read only for the sessions the filters select: no row of an
// unselected session is scanned, even one that cannot be decoded.
func TestHistoryReadOnlyForSelectedSessions(t *testing.T) {
	db := fixtureWithEdits(t, statstest.FixtureOptions{WithHistory: true}, func(db *sql.DB) {
		cols, ok, err := stats.DetectHistory(db)
		if err != nil || !ok {
			t.Fatalf("DetectHistory: ok=%v err=%v", ok, err)
		}
		//nolint:gosec // G201: column names come from DetectHistory's allow-list
		q := fmt.Sprintf(`INSERT INTO status_history (%s, %s, %s) VALUES (?, ?, ?)`, cols.ID, cols.Status, cols.At)
		mustExec(t, db, q, "s-gamma", "idle", statstest.Now.Add(-time.Hour).UnixMilli())
		mustExec(t, db, q, "s-gamma", "idle", "not-a-time")
	})
	scanned := map[string]int{}
	defer stats.SetHistoryRowHook(func(id string) { scanned[id]++ })()
	r := build(t, db, stats.Filter{Tools: []string{"claude"}})
	if got := ids(r); !reflect.DeepEqual(got, []string{"s-alpha"}) {
		t.Fatalf("ids = %v, want [s-alpha]", got)
	}
	if a := session(t, r, "s-alpha"); a.History == nil || len(a.History.Transitions) == 0 {
		t.Fatalf("s-alpha lost its history: %+v", a.History)
	}
	for id, n := range scanned {
		if id != "s-alpha" {
			t.Fatalf("--tool claude scanned %d status_history rows of unselected session %s", n, id)
		}
	}
	if scanned["s-alpha"] == 0 {
		t.Fatalf("hook saw no rows of s-alpha: %v", scanned)
	}
}

// A status_history row whose time is not an integer (another writer, a
// damaged row) is skipped; it does not fail the report or drop the
// session's other rows.
func TestHistorySkipsUndecodableTime(t *testing.T) {
	plain := build(t, fixtureWithEdits(t, statstest.FixtureOptions{WithHistory: true}, func(*sql.DB) {}), stats.Filter{})
	db := fixtureWithEdits(t, statstest.FixtureOptions{WithHistory: true}, func(db *sql.DB) {
		cols, ok, err := stats.DetectHistory(db)
		if err != nil || !ok {
			t.Fatalf("DetectHistory: ok=%v err=%v", ok, err)
		}
		//nolint:gosec // G201: column names come from DetectHistory's allow-list
		q := fmt.Sprintf(`INSERT INTO status_history (%s, %s, %s) VALUES (?, ?, ?)`, cols.ID, cols.Status, cols.At)
		mustExec(t, db, q, "s-alpha", "error", "not-a-time")
		mustExec(t, db, q, "s-alpha", "error", float64(statstest.Now.Add(-30*time.Minute).UnixMilli())+0.5)
		mustExec(t, db, q, "s-beta", "idle", []byte{0x01, 0x02})
	})
	r := build(t, db, stats.Filter{})
	for _, id := range []string{"s-alpha", "s-beta"} {
		if got, want := session(t, r, id).History, session(t, plain, id).History; !reflect.DeepEqual(got, want) {
			t.Fatalf("%s history with undecodable rows = %+v, want %+v", id, got, want)
		}
	}
}

// cost_events after the report time (a writer's clock ahead of the reader)
// are not usage yet, and a space-separated timestamp on the first day of the
// 7-day window still counts.
func TestUsageWindowBounds(t *testing.T) {
	weekStart := statstest.Now.Add(-7 * 24 * time.Hour)
	db := fixtureWithEdits(t, statstest.FixtureOptions{}, func(db *sql.DB) {
		for i, ts := range []string{
			statstest.Now.Add(time.Hour).Format(time.RFC3339),             // future: left out
			statstest.Now.Add(time.Second).Format(time.RFC3339),           // future: left out
			statstest.Now.Format(time.RFC3339),                            // at the report time: counts
			weekStart.Add(30 * time.Minute).Format("2006-01-02 15:04:05"), // 7d, space form
			weekStart.Add(-time.Minute).Format("2006-01-02 15:04:05"),     // outside
		} {
			mustExec(t, db, `INSERT INTO cost_events (id, session_id, timestamp, model, input_tokens, output_tokens,
					cache_read_tokens, cache_write_tokens, cost_microdollars)
				VALUES (?, 's-gamma', ?, 'fixture-model', 1, 1, 0, 0, 10)`, fmt.Sprintf("bound-%d", i), ts)
		}
	})
	g := session(t, build(t, db, stats.Filter{}), "s-gamma")
	if !g.Usage.Known || g.Usage.Today == nil || g.Usage.Last7 == nil {
		t.Fatalf("s-gamma usage = %+v, want known", g.Usage)
	}
	if g.Usage.Today.Events != 1 || g.Usage.Last7.Events != 2 {
		t.Fatalf("s-gamma events today=%d 7d=%d, want 1 and 2", g.Usage.Today.Events, g.Usage.Last7.Events)
	}
}

// The no-history fixture stands for a state.db from before status_history.
// When this build's schema also adds triggers on instances that write to
// status_history (the status history slice), dropping the table must not
// leave them behind: later writes to instances still work.
func TestNoHistoryFixtureSurvivesHistoryTriggers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	pre, err := statedb.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := pre.Migrate(); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS status_history (id INTEGER PRIMARY KEY AUTOINCREMENT, instance_id TEXT NOT NULL,
			status TEXT NOT NULL, prev_status TEXT, changed_at INTEGER NOT NULL)`,
		`CREATE TRIGGER IF NOT EXISTS sim_history_after_update AFTER UPDATE OF status ON instances
			WHEN NEW.status IS NOT OLD.status
			BEGIN INSERT INTO status_history (instance_id, status, prev_status, changed_at) VALUES (NEW.id, NEW.status, OLD.status, 1); END`,
		`CREATE TRIGGER IF NOT EXISTS sim_history_after_insert AFTER INSERT ON instances
			BEGIN INSERT INTO status_history (instance_id, status, changed_at) VALUES (NEW.id, NEW.status, 1); END`,
	} {
		mustExec(t, pre.DB(), q)
	}
	if err := pre.Close(); err != nil {
		t.Fatal(err)
	}
	if err := statstest.WriteFixture(path, statstest.FixtureOptions{}); err != nil {
		t.Fatal(err)
	}
	rw, err := statedb.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Close()
	mustExec(t, rw.DB(), `INSERT INTO instances (id, title, project_path, group_path, tool, status, created_at, last_accessed)
		VALUES ('s-later', 'later', '/p', 'lab', 'shell', 'idle', 1, 1)`)
	mustExec(t, rw.DB(), `UPDATE instances SET status = 'running' WHERE id = 's-gamma'`)
	if _, ok, err := stats.DetectHistory(rw.DB()); err != nil || ok {
		t.Fatalf("no-history fixture has status_history: ok=%v err=%v", ok, err)
	}
}

// A status_history row dated after the report time (clock skew, a writer
// ahead of the reader) is not part of today's history: it is not a
// transition, does not change the time in each status and is not activity.
func TestStatusHistoryIgnoresRowsAfterReportTime(t *testing.T) {
	plain := build(t, fixtureWithEdits(t, statstest.FixtureOptions{WithHistory: true}, func(*sql.DB) {}), stats.Filter{})
	db := fixtureWithEdits(t, statstest.FixtureOptions{WithHistory: true}, func(db *sql.DB) {
		cols, ok, err := stats.DetectHistory(db)
		if err != nil || !ok {
			t.Fatalf("DetectHistory: ok=%v err=%v", ok, err)
		}
		//nolint:gosec // G201: column names come from DetectHistory's allow-list
		q := fmt.Sprintf(`INSERT INTO status_history (%s, %s, %s) VALUES (?, ?, ?)`, cols.ID, cols.Status, cols.At)
		mustExec(t, db, q, "s-beta", "idle", statstest.Now.Add(time.Hour).UnixMilli())
		mustExec(t, db, q, "s-alpha", "error", statstest.Now.Add(2*time.Hour).Unix())
	})
	r := build(t, db, stats.Filter{})
	for _, id := range []string{"s-alpha", "s-beta"} {
		got, want := session(t, r, id), session(t, plain, id)
		if !reflect.DeepEqual(got.History, want.History) {
			t.Fatalf("%s history with a future row = %+v, want %+v", id, got.History, want.History)
		}
		if !reflect.DeepEqual(got.LastActivity, want.LastActivity) {
			t.Fatalf("%s last_activity with a future row = %v, want %v", id, got.LastActivity, want.LastActivity)
		}
	}
}

// A state.db that another program damaged (text in a number column) fails
// the report, and the error quotes the stored value: that value is scrubbed
// like every other stored string before it can reach stderr.
func TestBuildErrorsAreScrubbed(t *testing.T) {
	gh := "ghp_" + strings.Repeat("K9j8H7g6F5", 3) + "d4S3a2"
	for _, tc := range []struct{ name, q string }{
		{"instances.last_accessed", `UPDATE instances SET last_accessed = ? WHERE id = 's-gamma'`},
		{"status_changes.changed_at", `UPDATE status_changes SET changed_at = ? WHERE id = 's-gamma'`},
	} {
		db := fixtureWithEdits(t, statstest.FixtureOptions{}, func(db *sql.DB) {
			mustExec(t, db, tc.q, "token "+gh)
		})
		_, err := stats.Build(context.Background(), stats.Options{
			DB: db, Box: "box1", Profile: "default", Now: statstest.Now, Location: time.UTC,
		})
		if err == nil {
			t.Fatalf("%s: Build accepted text in a number column", tc.name)
		}
		if strings.Contains(err.Error(), gh) {
			t.Fatalf("%s: error carries the stored secret unscrubbed", tc.name)
		}
		if strings.Contains(err.Error(), "\x1b") {
			t.Fatalf("%s: error carries an escape sequence", tc.name)
		}
	}
}
