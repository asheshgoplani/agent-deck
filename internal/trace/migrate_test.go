package trace

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/sqliteuri"
)

// v1SchemaSQL is the trace.db schema as SchemaVersion 1 shipped it, kept
// literally so the migration test starts from a real v1 file even after the
// live schema grows.
const v1SchemaSQL = `
CREATE TABLE schema_version (version INTEGER NOT NULL);
CREATE TABLE traces (
	trace_id TEXT PRIMARY KEY, session_id TEXT, tool TEXT NOT NULL, profile TEXT, instance_id TEXT,
	parent_trace_id TEXT, host TEXT, started_at INTEGER, ended_at INTEGER, extras TEXT
);
CREATE TABLE spans (
	span_id TEXT PRIMARY KEY, trace_id TEXT NOT NULL, parent_span_id TEXT,
	kind TEXT NOT NULL CHECK (kind IN ('turn','tool_call','subagent','wait')), name TEXT,
	started_at INTEGER, ended_at INTEGER, duration_ms INTEGER,
	status TEXT NOT NULL DEFAULT 'unset' CHECK (status IN ('ok','error','unset')),
	tokens_in INTEGER, tokens_out INTEGER, tokens_cache_read INTEGER, tokens_cache_write INTEGER,
	cost_usd REAL, model TEXT, attrs TEXT
);
CREATE INDEX spans_trace_started ON spans(trace_id, started_at);
CREATE INDEX spans_kind_name ON spans(kind, name);
CREATE TABLE events (id TEXT PRIMARY KEY, trace_id TEXT NOT NULL, span_id TEXT, kind TEXT NOT NULL, at INTEGER NOT NULL, attrs TEXT);
CREATE INDEX events_trace_at ON events(trace_id, at);
INSERT INTO schema_version(version) VALUES (1);
INSERT INTO traces(trace_id, session_id, tool, started_at) VALUES ('tr-1', 'sess-1', 'claude', 1700000000000);
INSERT INTO spans(span_id, trace_id, kind, name, started_at, ended_at, duration_ms, status) VALUES ('sp-1', 'tr-1', 'turn', 'turn', 1700000000000, 1700000001000, 1000, 'ok');
INSERT INTO events(id, trace_id, span_id, kind, at) VALUES ('ev-1', 'tr-1', 'sp-1', 'turn_start', 1700000000000);
`

// v2Tables are the tables schema version 2 adds: the security signal store
// (internal/obs/security) and the session link/error store
// (internal/obs/links).
var v2Tables = []string{"obs_security_signal", "obs_security_state", "obs_session_link", "obs_session_error", "obs_scan_cursor"}

func writeV1(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(v1SchemaSQL); err != nil {
		t.Fatalf("writing v1 trace.db: %v", err)
	}
}

func versions(t *testing.T, db *sql.DB) []int {
	t.Helper()
	rows, err := db.Query(`SELECT version FROM schema_version ORDER BY version`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	return out
}

func hasTable(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

func rowCount(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatalf("counting %s: %v", table, err)
	}
	return n
}

// A v1 trace.db is upgraded to v2 on Open: the v2 tables appear, the
// version row moves to 2 (one row), and every v1 row is kept. Opening it
// again changes nothing.
func TestSchemaV1ToV2Migration(t *testing.T) {
	if SchemaVersion != 2 {
		t.Fatalf("SchemaVersion = %d, want 2", SchemaVersion)
	}
	path := filepath.Join(t.TempDir(), DBFileName)
	writeV1(t, path)

	for round := 1; round <= 2; round++ {
		st, err := Open(path)
		if err != nil {
			t.Fatalf("round %d: Open: %v", round, err)
		}
		db := st.DB()
		if got := versions(t, db); len(got) != 1 || got[0] != 2 {
			t.Fatalf("round %d: schema_version rows = %v, want [2]", round, got)
		}
		for _, table := range v2Tables {
			if !hasTable(t, db, table) {
				t.Fatalf("round %d: v2 table %s missing", round, table)
			}
		}
		for table, want := range map[string]int{"traces": 1, "spans": 1, "events": 1} {
			if got := rowCount(t, db, table); got != want {
				t.Fatalf("round %d: %s rows = %d, want %d (v1 data lost)", round, table, got, want)
			}
		}
		var dur int64
		if err := db.QueryRow(`SELECT duration_ms FROM spans WHERE span_id = 'sp-1'`).Scan(&dur); err != nil || dur != 1000 {
			t.Fatalf("round %d: span sp-1 duration = %d (%v), want 1000", round, dur, err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// A new trace.db starts at version 2 with the v2 tables.
func TestSchemaNewDatabaseIsV2(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), DBFileName))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if got := versions(t, st.DB()); len(got) != 1 || got[0] != 2 {
		t.Fatalf("schema_version rows = %v, want [2]", got)
	}
	for _, table := range v2Tables {
		if !hasTable(t, st.DB(), table) {
			t.Fatalf("v2 table %s missing", table)
		}
	}
}

// A v2 step cut short (the process died after some of its statements, and
// before the version bump) leaves version 1 and part of the v2 schema,
// here an obs_security_signal of the shape before last_run existed. The
// next Open runs the step again over it and lands on a whole v2 schema.
func TestSchemaInterruptedV2StepReruns(t *testing.T) {
	path := filepath.Join(t.TempDir(), DBFileName)
	writeV1(t, path)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE obs_security_signal (
		kind TEXT NOT NULL, key TEXT NOT NULL, meta_json TEXT NOT NULL DEFAULT '{}',
		severity TEXT NOT NULL CHECK (severity IN ('info','warn','high')),
		first_seen INTEGER NOT NULL, last_seen INTEGER NOT NULL, PRIMARY KEY (kind, key));
		INSERT INTO obs_security_signal(kind, key, severity, first_seen, last_seen) VALUES ('listen_port', 'tcp4/any/22', 'high', 1, 1);`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	for round := 1; round <= 2; round++ {
		st, err := Open(path)
		if err != nil {
			t.Fatalf("round %d: Open over a half-applied v2 step: %v", round, err)
		}
		if got := versions(t, st.DB()); len(got) != 1 || got[0] != 2 {
			t.Fatalf("round %d: schema_version rows = %v, want [2]", round, got)
		}
		for _, table := range v2Tables {
			if !hasTable(t, st.DB(), table) {
				t.Fatalf("round %d: v2 table %s missing", round, table)
			}
		}
		var lastRun int64
		if err := st.DB().QueryRow(`SELECT last_run FROM obs_security_signal WHERE key = 'tcp4/any/22'`).Scan(&lastRun); err != nil {
			t.Fatalf("round %d: reading last_run of a row kept from the cut-short step: %v", round, err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// An older v1 binary opening a v2 file (a downgrade, or two binaries on one
// profile) runs its own migrate: the v1 schema statements (IF NOT EXISTS)
// in one transaction, then a version row only when there is none. That
// must succeed and leave the v2 file as it was.
func TestSchemaV1BinaryOpensV2File(t *testing.T) {
	path := filepath.Join(t.TempDir(), DBFileName)
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", sqliteuri.File(path)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// internal/trace's migrate as SchemaVersion 1 shipped it; schemaSQL
	// has not changed since (v2 adds tables only through its step).
	v1Migrate := func() error {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.Exec(schemaSQL); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow("SELECT COUNT(*) FROM schema_version").Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			if _, err := tx.Exec("INSERT INTO schema_version(version) VALUES (1)"); err != nil {
				return err
			}
		}
		return tx.Commit()
	}
	if err := v1Migrate(); err != nil {
		t.Fatalf("a v1 binary's migrate on a v2 file: %v", err)
	}
	if got := versions(t, db); len(got) != 1 || got[0] != 2 {
		t.Fatalf("schema_version rows after a v1 open = %v, want [2]", got)
	}
	for _, table := range v2Tables {
		if !hasTable(t, db, table) {
			t.Fatalf("v2 table %s gone after a v1 open", table)
		}
	}
}

// Forward only: a database a newer binary already moved past this one's
// version is never written back down.
func TestSchemaNewerVersionKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), DBFileName)
	writeV1(t, path)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE schema_version SET version = 7`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if got := versions(t, st.DB()); len(got) != 1 || got[0] != 7 {
		t.Fatalf("schema_version rows = %v, want [7]", got)
	}
}

// OpenReadOnly reads an existing file and never migrates or creates it.
func TestOpenReadOnly(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "none", DBFileName)
	if _, err := OpenReadOnly(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("OpenReadOnly(missing) error = %v, want os.ErrNotExist", err)
	}
	if _, err := os.Stat(filepath.Dir(missing)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("OpenReadOnly created the directory of a missing trace.db")
	}

	path := filepath.Join(dir, DBFileName)
	writeV1(t, path)
	st, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	defer st.Close()
	if got := versions(t, st.DB()); len(got) != 1 || got[0] != 1 {
		t.Fatalf("read-only open migrated: schema_version rows = %v, want [1]", got)
	}
	if hasTable(t, st.DB(), "obs_security_signal") {
		t.Fatal("read-only open created a v2 table")
	}
	if _, err := st.DB().Exec(`DELETE FROM events`); err == nil {
		t.Fatal("read-only handle accepted a write")
	}
}

// PruneOlderThan drops spans and events before the cutoff (times are Unix
// milliseconds) and traces left without spans or events, and keeps the rest.
func TestPruneOlderThan(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), DBFileName))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	old := now.Add(-40 * 24 * time.Hour).UnixMilli()
	recent := now.Add(-time.Hour).UnixMilli()
	db := st.DB()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO traces(trace_id, tool, started_at) VALUES ('old', 'claude', ?)`, []any{old}},
		{`INSERT INTO traces(trace_id, tool, started_at) VALUES ('mixed', 'claude', ?)`, []any{old}},
		{`INSERT INTO traces(trace_id, tool, started_at) VALUES ('new', 'codex', ?)`, []any{recent}},
		{`INSERT INTO spans(span_id, trace_id, kind, started_at) VALUES ('s-old', 'old', 'turn', ?)`, []any{old}},
		// No start time (an end seen without its start): aged by its end.
		{`INSERT INTO spans(span_id, trace_id, kind, ended_at) VALUES ('s-old-nostart', 'old', 'turn', ?)`, []any{old}},
		{`INSERT INTO spans(span_id, trace_id, kind, started_at) VALUES ('s-mixed-old', 'mixed', 'turn', ?)`, []any{old}},
		{`INSERT INTO spans(span_id, trace_id, kind, started_at) VALUES ('s-mixed-new', 'mixed', 'turn', ?)`, []any{recent}},
		{`INSERT INTO spans(span_id, trace_id, kind, started_at) VALUES ('s-new', 'new', 'turn', ?)`, []any{recent}},
		{`INSERT INTO events(id, trace_id, kind, at) VALUES ('e-old', 'old', 'x', ?)`, []any{old}},
		{`INSERT INTO events(id, trace_id, kind, at) VALUES ('e-mixed-old', 'mixed', 'x', ?)`, []any{old}},
		{`INSERT INTO events(id, trace_id, kind, at) VALUES ('e-new', 'new', 'x', ?)`, []any{recent}},
	} {
		if _, err := db.Exec(q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
	res, err := st.PruneOlderThan(now.Add(-30 * 24 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if res != (PruneResult{Traces: 1, Spans: 3, Events: 2}) {
		t.Fatalf("PruneOlderThan = %+v, want 1 trace, 3 spans, 2 events", res)
	}
	for table, want := range map[string]int{"traces": 2, "spans": 2, "events": 1} {
		if got := rowCount(t, db, table); got != want {
			t.Fatalf("%s rows after prune = %d, want %d", table, got, want)
		}
	}
	// Idempotent.
	if res, err = st.PruneOlderThan(now.Add(-30 * 24 * time.Hour)); err != nil || res != (PruneResult{}) {
		t.Fatalf("second prune = %+v, %v; want nothing", res, err)
	}
}
