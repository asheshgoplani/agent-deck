package stats_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/coverage"
	"github.com/asheshgoplani/agent-deck/internal/obs/security"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats/statstest"
	"github.com/asheshgoplani/agent-deck/internal/trace"
)

// traceFixture creates a v2 trace.db, lets seed write into it through a
// writable handle, and reopens it read-only the way the CLI does.
func traceFixture(t testing.TB, seed func(db *sql.DB)) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), trace.DBFileName)
	st, err := trace.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if seed != nil {
		seed(st.DB())
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := trace.OpenReadOnly(path)
	if err != nil {
		t.Fatalf("trace.OpenReadOnly: %v", err)
	}
	t.Cleanup(func() { _ = ro.Close() })
	return ro.DB(), path
}

func buildWith(t *testing.T, db *sql.DB, traceDB *sql.DB, live *stats.LiveSecurity) *stats.Report {
	t.Helper()
	r, err := stats.Build(context.Background(), stats.Options{
		DB: db, TraceDB: traceDB, LiveSecurity: live,
		Box: "box1", Profile: "default", Now: statstest.Now, Location: time.UTC, Quota: acmeQuota,
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return r
}

func execT(t testing.TB, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func port(key string, sev security.Severity) security.Signal {
	return security.Signal{Kind: security.KindListenPort, Key: key, Severity: sev, Meta: security.Meta{Port: 1}}
}

func probeReport(sigs ...security.Signal) security.Report {
	return security.Report{Signals: sigs, Probes: []security.ProbeStatus{{Name: "listen_ports", Status: security.ProbeOK}}}
}

func lineWith(out, needle string) string {
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, needle) {
			return l
		}
	}
	return ""
}

func TestObservabilityViews(t *testing.T) {
	names := strings.Join(stats.ViewNames(), ",")
	for _, want := range []string{"security", "harnesses", "errors"} {
		if !strings.Contains(names, want) {
			t.Fatalf("view %q missing from %s", want, names)
		}
	}
}

// Every harness of the coverage registry is in the record with the number
// of the report's sessions that use it; the harnesses view prints it.
func TestHarnessesBlock(t *testing.T) {
	db, _ := fixtureDB(t, statstest.FixtureOptions{})
	r := build(t, db, stats.Filter{})
	if len(r.Harnesses) != len(coverage.Rows()) {
		t.Fatalf("harnesses = %d rows, want %d", len(r.Harnesses), len(coverage.Rows()))
	}
	got := map[string]stats.HarnessCoverage{}
	for _, h := range r.Harnesses {
		got[h.Harness] = h
	}
	for name, want := range map[string]int{"claude": 1, "codex": 1, "antigravity": 1, "shell": 1, "gemini": 0} {
		if got[name].Sessions != want {
			t.Fatalf("harness %s sessions = %d, want %d", name, got[name].Sessions, want)
		}
	}
	if got["antigravity"].Tokens != coverage.None {
		t.Fatalf("antigravity tokens mode = %q, want none", got["antigravity"].Tokens)
	}
	out := render(t, r, "harnesses", stats.FormatText)
	// Antigravity: status from hooks (#3416), no usage reader (none).
	line := lineWith(out, "antigravity")
	if line == "" || !strings.Contains(line, "none") || !strings.Contains(line, "exact") {
		t.Fatalf("harnesses view row for antigravity = %q:\n%s", line, out)
	}
	// A pane-only tool shows its pane modes.
	if line := lineWith(out, "shell"); line == "" || !strings.Contains(line, "pane") {
		t.Fatalf("harnesses view row for shell = %q:\n%s", line, out)
	}
	js := render(t, r, "harnesses", stats.FormatJSON)
	if !strings.Contains(js, `"harnesses"`) || !strings.Contains(js, `"working_on"`) {
		t.Fatalf("JSON lacks the harnesses block:\n%s", js)
	}
}

// The sessions view asks the coverage registry: a harness that cannot
// report tokens or cost prints n/a, never 0 or $0, even when stray usage
// rows exist for it (s-eps is a shell session).
func TestSessionsViewUsesCoverage(t *testing.T) {
	db, _ := fixtureDB(t, statstest.FixtureOptions{})
	r := build(t, db, stats.Filter{})
	for _, f := range []stats.Format{stats.FormatText, stats.FormatMarkdown} {
		out := render(t, r, "sessions", f)
		line := lineWith(out, "| shell |")
		if f == stats.FormatText {
			line = lineWith(out, "  shell  ")
		}
		if line == "" {
			t.Fatalf("no row for s-eps:\n%s", out)
		}
		if !strings.Contains(line, "n/a") || strings.Contains(line, "$0") {
			t.Fatalf("shell session (no token capture) must print n/a: %q", line)
		}
	}
}

// With status history the sessions view shows time in state today; a
// state.db without it has no such column.
func TestSessionsViewTimeInState(t *testing.T) {
	db, _ := fixtureDB(t, statstest.FixtureOptions{WithHistory: true})
	out := render(t, build(t, db, stats.Filter{}), "sessions", stats.FormatText)
	if !strings.Contains(out, "TIME TODAY") {
		t.Fatalf("sessions view lacks the time today column:\n%s", out)
	}
	if line := lineWith(out, "fix login flow"); !strings.Contains(line, "running 9h55m") {
		t.Fatalf("s-alpha row lacks its time running today: %q", line)
	}
	db2, _ := fixtureDB(t, statstest.FixtureOptions{})
	if out := render(t, build(t, db2, stats.Filter{}), "sessions", stats.FormatText); strings.Contains(out, "TIME TODAY") {
		t.Fatalf("time today column without status history:\n%s", out)
	}
}

func seedLinks(db *sql.DB, t testing.TB) {
	execT(t, db, `INSERT INTO obs_session_link (session_id, kind, owner, repo, number, url, first_seen) VALUES
		('s-alpha', 'pr', 'acme', 'api', 12, 'https://github.com/acme/api/pull/12', ?)`, statstest.Now.Add(-time.Hour).Unix())
	execT(t, db, `INSERT INTO obs_session_error (session_id, kind, count, first_at, last_at) VALUES
		('s-alpha', 'rate_limit', 3, ?, ?)`, statstest.Now.Add(-3*time.Hour).Unix(), statstest.Now.Add(-time.Hour).Unix())
	execT(t, db, `INSERT INTO obs_session_error (session_id, kind, count, first_at, last_at) VALUES
		('s-beta', 'tool_error', 1, ?, ?)`, statstest.Now.Add(-2*time.Hour).Unix(), statstest.Now.Add(-2*time.Hour).Unix())
	// A session that is not in the report.
	execT(t, db, `INSERT INTO obs_session_error (session_id, kind, count, first_at, last_at) VALUES
		('other', 'auth', 1, ?, ?)`, statstest.Now.Add(-2*time.Hour).Unix(), statstest.Now.Add(-2*time.Hour).Unix())
}

// PR links and error kinds stored in trace.db are part of each session's
// record (JSON) and of the errors view.
func TestLinksAndErrorsInRecord(t *testing.T) {
	db, _ := fixtureDB(t, statstest.FixtureOptions{})
	tdb, _ := traceFixture(t, func(db *sql.DB) { seedLinks(db, t) })
	r := buildWith(t, db, tdb, nil)
	if !r.Sources.TraceDB || !r.Sources.SessionLinks {
		t.Fatalf("sources = %+v, want trace_db and session_links", r.Sources)
	}
	alpha := session(t, r, "s-alpha")
	if len(alpha.Links) != 1 || alpha.Links[0].URL != "https://github.com/acme/api/pull/12" || alpha.Links[0].Number != 12 || alpha.Links[0].Kind != "pr" {
		t.Fatalf("s-alpha links = %+v", alpha.Links)
	}
	if len(alpha.Errors) != 1 || alpha.Errors[0].Kind != "rate_limit" || alpha.Errors[0].Count != 3 {
		t.Fatalf("s-alpha errors = %+v", alpha.Errors)
	}
	if beta := session(t, r, "s-beta"); len(beta.Errors) != 1 || beta.Errors[0].Kind != "tool_error" || len(beta.Links) != 0 {
		t.Fatalf("s-beta errors/links = %+v / %+v", beta.Errors, beta.Links)
	}
	js := render(t, r, "sessions", stats.FormatJSON)
	if !strings.Contains(js, `"links"`) || !strings.Contains(js, `"rate_limit"`) {
		t.Fatalf("session JSON lacks links/errors:\n%s", js)
	}
	out := render(t, r, "errors", stats.FormatText)
	for _, want := range []string{"rate_limit", "acme/api#12", "tool_error", "fix login flow"} {
		if !strings.Contains(out, want) {
			t.Fatalf("errors view lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "auth") {
		t.Fatalf("errors view shows a session outside the report:\n%s", out)
	}
}

// The default view prints an UNSAFE block first when a high signal is
// active; what the first (baseline) run found is not unsafe.
func TestUnsafeBlockOnDefaultView(t *testing.T) {
	db, _ := fixtureDB(t, statstest.FixtureOptions{})
	ctx := context.Background()
	baselineOnly, _ := traceFixture(t, func(tdb *sql.DB) {
		if _, err := security.StoreRun(ctx, tdb, statstest.Now.Add(-48*time.Hour), probeReport(port("tcp4/any/22", security.SeverityHigh))); err != nil {
			t.Fatal(err)
		}
	})
	r := buildWith(t, db, baselineOnly, nil)
	if r.Security == nil || !r.Sources.SecuritySignals {
		t.Fatalf("security block missing: %+v", r.Sources)
	}
	if len(r.Security.Unsafe) != 0 || r.Security.Counts.High != 1 || r.Security.Live {
		t.Fatalf("baseline only: %+v", r.Security)
	}
	if out := render(t, r, "sessions", stats.FormatText); strings.Contains(out, "UNSAFE") {
		t.Fatalf("UNSAFE shown for the baseline:\n%s", out)
	}

	withNew, _ := traceFixture(t, func(tdb *sql.DB) {
		for _, run := range []struct {
			at   time.Time
			sigs []security.Signal
		}{
			{statstest.Now.Add(-48 * time.Hour), []security.Signal{port("tcp4/any/22", security.SeverityHigh)}},
			{statstest.Now.Add(-time.Hour), []security.Signal{port("tcp4/any/22", security.SeverityHigh), port("tcp4/any/9000", security.SeverityHigh)}},
		} {
			if _, err := security.StoreRun(ctx, tdb, run.at, probeReport(run.sigs...)); err != nil {
				t.Fatal(err)
			}
		}
	})
	r = buildWith(t, db, withNew, nil)
	if r.Security == nil || len(r.Security.Unsafe) != 1 || r.Security.Unsafe[0].Key != "tcp4/any/9000" {
		t.Fatalf("unsafe = %+v", r.Security)
	}
	for _, f := range []stats.Format{stats.FormatText, stats.FormatMarkdown} {
		out := render(t, r, "sessions", f)
		first := strings.TrimLeft(out, "# \n")
		if !strings.HasPrefix(first, "UNSAFE") || !strings.Contains(out, "tcp4/any/9000") {
			t.Fatalf("default view (%v) does not start with the UNSAFE block:\n%s", f, out)
		}
	}
	sec := render(t, r, "security", stats.FormatText)
	for _, want := range []string{"UNSAFE", "tcp4/any/9000", "tcp4/any/22", "high"} {
		if !strings.Contains(sec, want) {
			t.Fatalf("security view lacks %q:\n%s", want, sec)
		}
	}
}

// The default path only reads trace.db: no probe, no write.
func TestDefaultPathLeavesTraceDBUnchanged(t *testing.T) {
	db, _ := fixtureDB(t, statstest.FixtureOptions{})
	tdb, path := traceFixture(t, func(tdb *sql.DB) {
		seedLinks(tdb, t)
		if _, err := security.StoreRun(context.Background(), tdb, statstest.Now.Add(-time.Hour), probeReport(port("tcp4/any/22", security.SeverityHigh))); err != nil {
			t.Fatal(err)
		}
	})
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
	for _, view := range stats.ViewNames() {
		r := buildWith(t, db, tdb, nil)
		if r.Security == nil || r.Security.Live || len(r.Security.Probes) != 0 {
			t.Fatalf("default path reported a live probe run: %+v", r.Security)
		}
		for _, f := range []stats.Format{stats.FormatText, stats.FormatMarkdown, stats.FormatJSON} {
			render(t, r, view, f)
		}
	}
	if fingerprint() != before {
		t.Fatal("building stats changed trace.db")
	}
}

// A trace.db from before schema v2 (opened read-only, so not migrated) has
// no security or link tables: those parts are unavailable, not an error.
func TestTraceDBV1IsUnavailable(t *testing.T) {
	db, _ := fixtureDB(t, statstest.FixtureOptions{})
	path := filepath.Join(t.TempDir(), trace.DBFileName)
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	execT(t, raw, `CREATE TABLE schema_version (version INTEGER NOT NULL); INSERT INTO schema_version VALUES (1)`)
	raw.Close()
	ro, err := trace.OpenReadOnly(path)
	if err != nil {
		t.Fatalf("trace.OpenReadOnly: %v", err)
	}
	defer ro.Close()
	r := buildWith(t, db, ro.DB(), nil)
	if !r.Sources.TraceDB || r.Sources.SecuritySignals || r.Sources.SessionLinks || r.Security != nil {
		t.Fatalf("v1 trace.db: sources=%+v security=%+v", r.Sources, r.Security)
	}
}

// A trace.db whose signal table predates the last_run column, opened
// read-only (so not migrated), shows no security block and is not an
// error: the next writer adds the column.
func TestSecurityTableWithoutLastRunIsUnavailable(t *testing.T) {
	db, _ := fixtureDB(t, statstest.FixtureOptions{})
	path := filepath.Join(t.TempDir(), trace.DBFileName)
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	execT(t, raw, `CREATE TABLE schema_version (version INTEGER NOT NULL); INSERT INTO schema_version VALUES (2)`)
	execT(t, raw, `CREATE TABLE obs_security_signal (kind TEXT NOT NULL, key TEXT NOT NULL, meta_json TEXT NOT NULL DEFAULT '{}',
		severity TEXT NOT NULL, first_seen INTEGER NOT NULL, last_seen INTEGER NOT NULL, PRIMARY KEY (kind, key))`)
	execT(t, raw, `CREATE TABLE obs_security_state (name TEXT PRIMARY KEY, value INTEGER NOT NULL)`)
	execT(t, raw, `INSERT INTO obs_security_signal (kind, key, severity, first_seen, last_seen) VALUES ('listen_port', 'tcp4/any/22', 'high', 1, 2)`)
	execT(t, raw, `INSERT INTO obs_security_state (name, value) VALUES ('run_seq', 1)`)
	raw.Close()
	ro, err := trace.OpenReadOnly(path)
	if err != nil {
		t.Fatalf("trace.OpenReadOnly: %v", err)
	}
	defer ro.Close()
	r := buildWith(t, db, ro.DB(), nil)
	if r.Sources.SecuritySignals || r.Security != nil {
		t.Fatalf("pre-last_run signal table: sources=%+v security=%+v, want no security block", r.Sources, r.Security)
	}
}

// A live run (`stats security`) carries what changed and the probe
// outcomes; the security view prints them.
func TestLiveSecurityView(t *testing.T) {
	db, _ := fixtureDB(t, statstest.FixtureOptions{})
	ctx := context.Background()
	var fresh []security.Signal
	tdb, _ := traceFixture(t, func(tdb *sql.DB) {
		if _, err := security.StoreRun(ctx, tdb, statstest.Now.Add(-48*time.Hour), probeReport(port("tcp4/any/22", security.SeverityHigh))); err != nil {
			t.Fatal(err)
		}
		var err error
		fresh, err = security.StoreRun(ctx, tdb, statstest.Now, probeReport(port("tcp4/any/22", security.SeverityHigh), port("tcp4/any/9000", security.SeverityHigh)))
		if err != nil {
			t.Fatal(err)
		}
	})
	live := &stats.LiveSecurity{Fresh: fresh, Probes: probeReport().Probes, FailedLogins: security.Count{N: 4, Known: true}}
	r := buildWith(t, db, tdb, live)
	if r.Security == nil || !r.Security.Live || len(r.Security.New) != 1 || r.Security.New[0].Change != security.ChangeNew {
		t.Fatalf("live security = %+v", r.Security)
	}
	if r.Security.FailedLogins == nil || *r.Security.FailedLogins != 4 || len(r.Security.Probes) != 1 {
		t.Fatalf("live security probes/failed logins = %+v", r.Security)
	}
	out := render(t, r, "security", stats.FormatText)
	for _, want := range []string{"NEW", "tcp4/any/9000", "listen_ports", "ok"} {
		if !strings.Contains(out, want) {
			t.Fatalf("live security view lacks %q:\n%s", want, out)
		}
	}
	var decoded stats.Report
	if err := json.Unmarshal([]byte(render(t, r, "security", stats.FormatJSON)), &decoded); err != nil || decoded.Security == nil || !decoded.Security.Live {
		t.Fatalf("security JSON does not round-trip: %v", err)
	}
}

// With the link tables present but empty (nothing has scanned transcripts
// yet), the errors view says what fills them instead of only "none".
func TestErrorsViewExplainsEmptyTables(t *testing.T) {
	db, _ := fixtureDB(t, statstest.FixtureOptions{})
	tdb, _ := traceFixture(t, func(*sql.DB) {})
	r := buildWith(t, db, tdb, nil)
	for _, f := range []stats.Format{stats.FormatText, stats.FormatMarkdown} {
		out := render(t, r, "errors", f)
		if !strings.Contains(out, "stats collect") {
			t.Fatalf("errors view with empty link tables does not say they are filled by stats collect:\n%s", out)
		}
		// This build has no collector yet: the view must not tell the
		// user to run a command that is not there.
		if !strings.Contains(out, "not in this build") {
			t.Fatalf("errors view does not say the collector is not in this build:\n%s", out)
		}
	}
}

// Secret-shaped values stored in trace.db (a link URL, owner or repo taken
// from a transcript, an error kind, a security signal key or change, a
// live probe reason) pass the same scrubber as every state.db field before
// any view prints them.
func TestObservabilityFieldsAreSecretScrubbed(t *testing.T) {
	gh := "ghp_" + strings.Repeat("A1b2C3d4E5", 3) + "f6G7h8"
	ant := "sk-ant-api03-" + strings.Repeat("Zy9Xw8Vu7T", 4)
	aws := "AKIA" + "ABCDEFGHIJKLMNOP"
	secrets := []string{gh, ant, aws}
	db, _ := fixtureDB(t, statstest.FixtureOptions{})
	ctx := context.Background()
	var fresh []security.Signal
	tdb, _ := traceFixture(t, func(tdb *sql.DB) {
		execT(t, tdb, `INSERT INTO obs_session_link (session_id, kind, owner, repo, number, url, first_seen) VALUES
			('s-alpha', 'pr', ?, ?, 12, ?, ?)`, "o-"+aws, "r-"+gh,
			"https://github.com/o-"+aws+"/r-"+gh+"/pull/12?t="+ant, statstest.Now.Add(-time.Hour).Unix())
		execT(t, tdb, `INSERT INTO obs_session_error (session_id, kind, count, first_at, last_at) VALUES
			('s-alpha', ?, 2, ?, ?)`, "rate_limit "+gh, statstest.Now.Add(-2*time.Hour).Unix(), statstest.Now.Add(-time.Hour).Unix())
		if _, err := security.StoreRun(ctx, tdb, statstest.Now.Add(-48*time.Hour), probeReport(port("tcp4/any/22", security.SeverityHigh))); err != nil {
			t.Fatal(err)
		}
		var err error
		fresh, err = security.StoreRun(ctx, tdb, statstest.Now.Add(-time.Hour), probeReport(
			port("tcp4/any/22", security.SeverityHigh), port("tcp4/"+ant+"/9000", security.SeverityHigh)))
		if err != nil {
			t.Fatal(err)
		}
	})
	for i := range fresh {
		fresh[i].Change = "new " + aws
	}
	probes := []security.ProbeStatus{{Name: "listen_ports", Status: security.ProbeUnavailable, Reason: "open " + gh + ": denied"}}
	live := &stats.LiveSecurity{Fresh: fresh, Probes: probes}
	r := buildWith(t, db, tdb, live)
	if len(session(t, r, "s-alpha").Links) != 1 || len(r.Security.Signals) == 0 {
		t.Fatalf("fixture did not reach the record: links=%+v security=%+v", session(t, r, "s-alpha").Links, r.Security)
	}
	for _, view := range stats.ViewNames() {
		for _, f := range []stats.Format{stats.FormatText, stats.FormatMarkdown, stats.FormatJSON} {
			out := render(t, r, view, f)
			for _, s := range secrets {
				if strings.Contains(out, s) {
					t.Fatalf("%s/%v output carries planted secret %q:\n%s", view, f, s[:8], out)
				}
			}
		}
	}
}
