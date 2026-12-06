package trace

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	"github.com/asheshgoplani/agent-deck/internal/obs/links"
	"github.com/asheshgoplani/agent-deck/internal/obs/security"

	_ "modernc.org/sqlite"
)

// SchemaVersion is the trace.db schema version (schema_version table).
//
//	1: traces, spans, events.
//	2: the observability tables: obs_security_signal and obs_security_state
//	   (internal/obs/security), obs_session_link, obs_session_error and
//	   obs_scan_cursor (internal/obs/links).
//
// Migrations are forward only and additive (CREATE ... IF NOT EXISTS), so
// an older binary sharing the file keeps working: it ignores the new tables
// and never rewrites the version row.
const SchemaVersion = 2

// schemaDB is what a migration step runs against.
type schemaDB = *sql.DB

// migrateStepHook, when set (tests only), runs after migration step v and
// before its version bump.
var migrateStepHook func(v int)

// migrations[v] moves a database from version v-1 to v. Each step is
// idempotent: a crash between a step and its version bump re-runs it.
var migrations = map[int]func(db schemaDB) error{
	2: func(db schemaDB) error {
		if err := security.EnsureSchema(db); err != nil {
			return err
		}
		return links.EnsureSchema(db)
	},
}

const schemaSQL = `
CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS traces (
	trace_id        TEXT PRIMARY KEY,
	session_id      TEXT,
	tool            TEXT NOT NULL,
	profile         TEXT,
	instance_id     TEXT,
	parent_trace_id TEXT,
	host            TEXT,
	started_at      INTEGER,
	ended_at        INTEGER,
	extras          TEXT
);
CREATE TABLE IF NOT EXISTS spans (
	span_id            TEXT PRIMARY KEY,
	trace_id           TEXT NOT NULL,
	parent_span_id     TEXT,
	kind               TEXT NOT NULL CHECK (kind IN ('turn','tool_call','subagent','wait')),
	name               TEXT,
	started_at         INTEGER,
	ended_at           INTEGER,
	duration_ms        INTEGER,
	status             TEXT NOT NULL DEFAULT 'unset' CHECK (status IN ('ok','error','unset')),
	tokens_in          INTEGER,
	tokens_out         INTEGER,
	tokens_cache_read  INTEGER,
	tokens_cache_write INTEGER,
	cost_usd           REAL,
	model              TEXT,
	attrs              TEXT
);
CREATE INDEX IF NOT EXISTS spans_trace_started ON spans(trace_id, started_at);
CREATE INDEX IF NOT EXISTS spans_kind_name ON spans(kind, name);
CREATE TABLE IF NOT EXISTS events (
	id       TEXT PRIMARY KEY,
	trace_id TEXT NOT NULL,
	span_id  TEXT,
	kind     TEXT NOT NULL,
	at       INTEGER NOT NULL,
	attrs    TEXT
);
CREATE INDEX IF NOT EXISTS events_trace_at ON events(trace_id, at);
`

// Store is an open trace.db.
type Store struct {
	db       *sql.DB
	path     string
	readOnly bool
}

// Open opens (creating if needed) trace.db at path with WAL and a busy
// timeout, the same DSN rules as internal/statedb.Open (per-connection
// pragmas in the DSN, WAL once on the file), and applies the schema.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("trace: mkdir: %w", err)
	}
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, fmt.Errorf("trace: open: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		db.Close()
		return nil, fmt.Errorf("trace: wal: %w", err)
	}
	s := &Store{db: db, path: path}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	// The WAL side files hold the same rows until a checkpoint: same mode.
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		_ = os.Chmod(p, 0o600)
	}
	return s, nil
}

func (s *Store) migrate() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(schemaSQL); err != nil {
		return fmt.Errorf("trace: schema: %w", err)
	}
	var n int
	if err := tx.QueryRow("SELECT COUNT(*) FROM schema_version").Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		// A new file: version 1 now, the steps below bring it up to date.
		if _, err := tx.Exec("INSERT INTO schema_version(version) VALUES (1)"); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return s.migrateForward()
}

// migrateForward runs every migration step above the stored version, each
// followed by its version bump. A version above SchemaVersion (a newer
// binary migrated the file) is left as it is.
func (s *Store) migrateForward() error {
	var version int
	if err := s.db.QueryRow("SELECT COALESCE(MAX(version), 0) FROM schema_version").Scan(&version); err != nil {
		return fmt.Errorf("trace: reading schema version: %w", err)
	}
	for v := version + 1; v <= SchemaVersion; v++ {
		step, ok := migrations[v]
		if !ok {
			return fmt.Errorf("trace: no migration to schema version %d", v)
		}
		// The steps take the *sql.DB (the obs packages' EnsureSchema); the
		// pool has one connection, so they run outside a transaction and
		// are idempotent instead.
		if err := step(s.db); err != nil {
			return fmt.Errorf("trace: migrating to schema version %d: %w", v, err)
		}
		if migrateStepHook != nil {
			migrateStepHook(v)
		}
		if _, err := s.db.Exec("UPDATE schema_version SET version = ? WHERE version < ?", v, v); err != nil {
			return fmt.Errorf("trace: recording schema version %d: %w", v, err)
		}
	}
	return nil
}

// DB exposes the handle for tests and ad-hoc queries.
func (s *Store) DB() *sql.DB { return s.db }

// Close checkpoints the WAL and closes the database.
func (s *Store) Close() error {
	if !s.readOnly {
		_, _ = s.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	}
	return s.db.Close()
}
