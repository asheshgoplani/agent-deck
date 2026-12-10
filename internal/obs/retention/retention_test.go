package retention_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/retention"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/trace"
)

var now = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

func days(n int) time.Duration { return time.Duration(n) * 24 * time.Hour }

func TestDefaultPolicy(t *testing.T) {
	want := retention.Policy{StatusHistory: days(30), Security: days(90), Links: days(90), Trace: days(30)}
	if got := retention.DefaultPolicy(); got != want {
		t.Fatalf("DefaultPolicy = %+v, want %+v", got, want)
	}
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func rows(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatalf("counting %s: %v", table, err)
	}
	return n
}

// seed writes one row older and one newer than each default window into a
// state.db and a v2 trace.db.
func seed(t *testing.T) (*statedb.StateDB, *trace.Store) {
	t.Helper()
	dir := t.TempDir()
	sdb, err := statedb.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sdb.Close() })
	if err := sdb.Migrate(); err != nil {
		t.Fatal(err)
	}
	st, err := trace.Open(filepath.Join(dir, trace.DBFileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })

	s := sdb.DB()
	mustExec(t, s, `DELETE FROM status_history`)
	// A session that no longer exists: none of its rows is an anchor.
	mustExec(t, s, `INSERT INTO status_history (instance_id, status, changed_at) VALUES ('gone', 'running', ?)`, now.Add(-days(40)).UnixMilli())
	mustExec(t, s, `INSERT INTO status_history (instance_id, status, changed_at) VALUES ('gone', 'idle', ?)`, now.Add(-days(10)).UnixMilli())

	tr := st.DB()
	mustExec(t, tr, `INSERT INTO obs_security_signal (kind, key, severity, first_seen, last_seen) VALUES ('listen_port', 'old', 'high', ?, ?)`,
		now.Add(-days(200)).Unix(), now.Add(-days(100)).Unix())
	mustExec(t, tr, `INSERT INTO obs_security_signal (kind, key, severity, first_seen, last_seen) VALUES ('listen_port', 'new', 'high', ?, ?)`,
		now.Add(-days(200)).Unix(), now.Add(-days(80)).Unix())
	mustExec(t, tr, `INSERT INTO obs_session_link (session_id, kind, owner, repo, number, url, first_seen) VALUES ('s', 'pr', 'o', 'r', 1, 'https://github.com/o/r/pull/1', ?)`,
		now.Add(-days(100)).Unix())
	mustExec(t, tr, `INSERT INTO obs_session_link (session_id, kind, owner, repo, number, url, first_seen) VALUES ('s', 'pr', 'o', 'r', 2, 'https://github.com/o/r/pull/2', ?)`,
		now.Add(-days(10)).Unix())
	mustExec(t, tr, `INSERT INTO obs_session_error (session_id, kind, count, first_at, last_at) VALUES ('s', 'api_error', 3, ?, ?)`,
		now.Add(-days(120)).Unix(), now.Add(-days(95)).Unix())
	mustExec(t, tr, `INSERT INTO obs_session_error (session_id, kind, count, first_at, last_at) VALUES ('s', 'auth', 1, ?, ?)`,
		now.Add(-days(120)).Unix(), now.Add(-days(5)).Unix())
	mustExec(t, tr, `INSERT INTO traces (trace_id, tool, started_at) VALUES ('t-old', 'claude', ?)`, now.Add(-days(40)).UnixMilli())
	mustExec(t, tr, `INSERT INTO traces (trace_id, tool, started_at) VALUES ('t-new', 'claude', ?)`, now.Add(-days(1)).UnixMilli())
	mustExec(t, tr, `INSERT INTO spans (span_id, trace_id, kind, started_at) VALUES ('sp-old', 't-old', 'turn', ?)`, now.Add(-days(40)).UnixMilli())
	mustExec(t, tr, `INSERT INTO spans (span_id, trace_id, kind, started_at) VALUES ('sp-new', 't-new', 'turn', ?)`, now.Add(-days(1)).UnixMilli())
	mustExec(t, tr, `INSERT INTO events (id, trace_id, kind, at) VALUES ('ev-old', 't-old', 'x', ?)`, now.Add(-days(40)).UnixMilli())
	mustExec(t, tr, `INSERT INTO events (id, trace_id, kind, at) VALUES ('ev-new', 't-new', 'x', ?)`, now.Add(-days(1)).UnixMilli())
	return sdb, st
}

// One call prunes every store by the default windows: status history 30 d,
// security 90 d after last_seen, links and errors 90 d, spans/events 30 d.
func TestRunPrunesEveryStore(t *testing.T) {
	sdb, st := seed(t)
	res, err := retention.Run(context.Background(), retention.Targets{State: sdb, Trace: st}, retention.DefaultPolicy(), now)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := retention.Result{StatusHistory: 1, Security: 1, Links: 2, TraceSpans: 1, TraceEvents: 1, Traces: 1}
	if res != want {
		t.Fatalf("Run = %+v, want %+v", res, want)
	}
	for _, c := range []struct {
		db    *sql.DB
		table string
		want  int
	}{
		{sdb.DB(), "status_history", 1},
		{st.DB(), "obs_security_signal", 1},
		{st.DB(), "obs_session_link", 1},
		{st.DB(), "obs_session_error", 1},
		{st.DB(), "traces", 1},
		{st.DB(), "spans", 1},
		{st.DB(), "events", 1},
	} {
		if got := rows(t, c.db, c.table); got != c.want {
			t.Fatalf("%s rows after Run = %d, want %d", c.table, got, c.want)
		}
	}
	if res, err := retention.Run(context.Background(), retention.Targets{State: sdb, Trace: st}, retention.DefaultPolicy(), now); err != nil || res != (retention.Result{}) {
		t.Fatalf("second Run = %+v, %v; want nothing pruned", res, err)
	}
}

// A zero window turns that prune off; nil targets are skipped.
func TestRunZeroWindowKeeps(t *testing.T) {
	sdb, st := seed(t)
	p := retention.DefaultPolicy()
	p.Security, p.Trace = 0, 0
	res, err := retention.Run(context.Background(), retention.Targets{Trace: st}, p, now)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.StatusHistory != 0 || res.Security != 0 || res.TraceSpans != 0 || res.TraceEvents != 0 || res.Links != 2 {
		t.Fatalf("Run with security/trace off and no state.db = %+v", res)
	}
	if got := rows(t, sdb.DB(), "status_history"); got != 2 {
		t.Fatalf("status_history pruned without a state target: %d rows", got)
	}
	if got := rows(t, st.DB(), "obs_security_signal"); got != 2 {
		t.Fatalf("security pruned with its window off: %d rows", got)
	}
}
