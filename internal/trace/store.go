package trace

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/links"
	"github.com/asheshgoplani/agent-deck/internal/obs/security"
	"github.com/asheshgoplani/agent-deck/internal/statedb"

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

// schemaDB is what a migration step runs against: the connection holding
// the migration's BEGIN IMMEDIATE transaction.
type schemaDB interface {
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
}

// migrateStepHook, when set (tests only), runs after migration step v and
// before its version bump.
var migrateStepHook func(v int)

// beforeMigrateHook, when set (tests only), runs in Open just before the
// schema is applied.
var beforeMigrateHook func()

// migrations[v] moves a database from version v-1 to v. Every step and its
// version bump run in one BEGIN IMMEDIATE transaction (see migrate), so a
// crash or a failed step leaves the file at the old version with nothing
// half-applied, and concurrent openers migrate one after the other. Steps
// stay idempotent anyway (CREATE ... IF NOT EXISTS), for files an older
// build of this code migrated outside a transaction.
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
	if err := createPrivate(path); err != nil {
		return nil, err
	}
	// Percent-encoded URI, never concatenation: '?', '#' or '%' in the path
	// stay part of the file name (see statedb.FileDSN).
	dsn, err := statedb.FileDSN(path, "_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, fmt.Errorf("trace: open: %w", err)
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("trace: open: %w", err)
	}
	db.SetMaxOpenConns(1)
	if err := setWAL(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("trace: wal: %w", err)
	}
	s := &Store{db: db, path: path}
	if beforeMigrateHook != nil {
		beforeMigrateHook()
	}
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

// createPrivate makes sure trace.db exists with mode 0600 before SQLite
// writes to it: a new file is created 0600 (O_EXCL, so a file or link put
// there first is never opened through), and SQLite gives its -wal and -shm
// files the mode of the database file. An existing regular file is
// tightened to 0600 (a failure stops the open); anything else at the path,
// such as a symlink, is refused.
func createPrivate(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		if err := privateChmod(f); err != nil { // the umask may have masked less
			return errors.Join(fmt.Errorf("trace: chmod: %w", err), closeErr(privateClose(f)))
		}
		return closeErr(privateClose(f))
	}
	if !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("trace: create: %w", err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("trace: stat: %w", err)
	}
	if !info.Mode().IsRegular() {
		// SQLite would follow a symlink and use its target.
		return fmt.Errorf("trace: %s is not a regular file", filepath.Base(path))
	}
	if info.Mode().Perm() != 0o600 {
		if err := os.Chmod(path, 0o600); err != nil {
			return fmt.Errorf("trace: chmod: %w", err)
		}
	}
	return nil
}

// privateChmod and privateClose act on the new trace.db handle in
// createPrivate; a test swaps them to check that a failed close is reported.
var (
	privateChmod = func(f *os.File) error { return f.Chmod(0o600) }
	privateClose = func(f *os.File) error { return f.Close() }
)

// closeErr wraps a failed close of the new trace.db handle (nil stays nil).
func closeErr(err error) error {
	if err != nil {
		return fmt.Errorf("trace: close: %w", err)
	}
	return nil
}

// walWait bounds how long Open retries switching a file to WAL while
// another opener holds it (the same 5 s as busy_timeout).
const walWait = 5 * time.Second

// setWAL switches the file to WAL. Changing the journal mode of a file
// still in rollback mode needs it to itself and does not wait on
// busy_timeout, so a concurrent opener doing the same gets SQLITE_BUSY:
// retry for up to walWait. A file already in WAL answers at once.
func setWAL(db *sql.DB) error {
	deadline := time.Now().Add(walWait)
	for {
		_, err := db.Exec("PRAGMA journal_mode=WAL")
		if err == nil || !isBusy(err) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// isBusy reports whether err is SQLite's "database is locked" (SQLITE_BUSY).
func isBusy(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "SQLITE_BUSY") || strings.Contains(msg, "database is locked")
}

func (s *Store) migrate() error {
	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("trace: migrate: %w", err)
	}
	defer conn.Close()
	// BEGIN IMMEDIATE takes the write lock before the version is read, so
	// a second opener waits here (busy_timeout) and then sees the version
	// the first one committed.
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("trace: migrate: begin: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, "ROLLBACK")
		}
	}()
	tx := connDB{ctx: ctx, conn: conn}
	if _, err := tx.Exec(schemaSQL); err != nil {
		return fmt.Errorf("trace: schema: %w", err)
	}
	var n int
	if err := conn.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_version").Scan(&n); err != nil {
		return fmt.Errorf("trace: reading schema version: %w", err)
	}
	if n == 0 {
		// A new file: version 1 now, the steps below bring it up to date.
		if _, err := tx.Exec("INSERT INTO schema_version(version) VALUES (1)"); err != nil {
			return err
		}
	}
	if err := migrateForward(ctx, conn, tx); err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("trace: migrate: commit: %w", err)
	}
	committed = true
	return nil
}

// migrateForward runs every migration step above the stored version, each
// followed by its version bump, inside the caller's transaction. A version
// above SchemaVersion (a newer binary migrated the file) is left as it is.
func migrateForward(ctx context.Context, conn *sql.Conn, tx schemaDB) error {
	var version int
	if err := conn.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_version").Scan(&version); err != nil {
		return fmt.Errorf("trace: reading schema version: %w", err)
	}
	for v := version + 1; v <= SchemaVersion; v++ {
		step, ok := migrations[v]
		if !ok {
			return fmt.Errorf("trace: no migration to schema version %d", v)
		}
		if err := step(tx); err != nil {
			return fmt.Errorf("trace: migrating to schema version %d: %w", v, err)
		}
		if migrateStepHook != nil {
			migrateStepHook(v)
		}
		if _, err := tx.Exec("UPDATE schema_version SET version = ? WHERE version < ?", v, v); err != nil {
			return fmt.Errorf("trace: recording schema version %d: %w", v, err)
		}
	}
	return nil
}

// connDB runs statements on one pinned connection, the one that holds the
// migration transaction.
type connDB struct {
	ctx  context.Context
	conn *sql.Conn
}

func (c connDB) Exec(query string, args ...any) (sql.Result, error) {
	return c.conn.ExecContext(c.ctx, query, args...)
}

func (c connDB) Query(query string, args ...any) (*sql.Rows, error) {
	return c.conn.QueryContext(c.ctx, query, args...)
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
