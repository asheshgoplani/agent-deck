package statedb

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/safeio"
	"github.com/google/uuid"

	_ "modernc.org/sqlite"
)

// ErrRefusingEmptySweep is returned by SaveInstances when it is asked to
// persist an EMPTY instance set while the instances table still holds rows.
//
// S1 data-loss safeguard (added after the 2026-06-04 incident, the third of
// its class): SaveInstances' DELETE+re-insert sweep used to run an
// unconditional `DELETE FROM instances` for an empty payload, so a stray
// SaveInstances([]) wiped the live profile index. Refusing the destructive
// empty sweep turns silent data loss into a loud, recoverable error. Callers
// that genuinely intend to empty the table must use ClearAllInstances.
var ErrRefusingEmptySweep = errors.New("statedb: refusing to wipe populated instances table with an empty SaveInstances payload (use ClearAllInstances to intentionally clear)")

// backupDBFile copies the live SQLite database file to "<path>.bak" so a
// destructive sweep is recoverable (S2 data-loss safeguard, 2026-06-04
// incident). It is best-effort: a failed backup must NOT abort the save (the
// save is the operation the caller actually asked for; the backup is an
// insurance copy). To capture a consistent snapshot we checkpoint the WAL into
// the main file first, then copy. Errors are returned so callers can log them,
// but the only current caller intentionally ignores the error.
//
// No-op (nil) when path is empty (in-memory DB) — there is no file to copy.
func (s *StateDB) backupDBFile() error {
	if s.path == "" {
		return nil
	}
	// Fold the WAL back into the main db file so the .bak is self-contained and
	// doesn't depend on a sidecar -wal that the next write will overwrite.
	_, _ = s.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")

	// safeio.Backup performs the shared read → temp-write → rename copy (no torn
	// .bak, 0600 to keep the snapshot as private as the original). The
	// sqlite-specific WAL checkpoint above stays here; the copy itself is the
	// generic primitive. A missing source returns ("", nil) — a benign no-op.
	if _, err := safeio.Backup(s.path); err != nil {
		return err
	}
	return nil
}

// withBusyRetry runs op with linear backoff (10ms, 20ms, 30ms, 40ms, 50ms;
// ~150ms total) when op fails with SQLITE_BUSY. Non-BUSY errors are returned
// immediately; the final BUSY error is returned if every attempt fails.
//
// WAL + busy_timeout=5000 handles most contention internally, but the
// modernc.org/sqlite driver still surfaces transient BUSY at the application
// level under heavy multi-writer load (multiple processes plus goroutines).
// This helper acts as a belt-and-suspenders retry. Pulled out of
// SaveWatcherEvent (the original site) so every short-lived writer can use
// the same policy.
//
// op MUST be idempotent or otherwise safe to retry (e.g. idempotent UPDATEs,
// INSERT OR IGNORE/REPLACE, DELETE).
func withBusyRetry(op func() error) error {
	const attempts = 5
	var err error
	for attempt := 0; attempt < attempts; attempt++ {
		err = op()
		if err == nil {
			return nil
		}
		if !isSQLiteBusy(err) {
			return err
		}
		if attempt == 1 {
			slog.Warn("statedb: SQLITE_BUSY retry", slog.Int("attempt", attempt+1), slog.String("err", err.Error()))
		}
		time.Sleep(time.Duration(10*(attempt+1)) * time.Millisecond)
	}
	if err != nil {
		slog.Error("statedb: SQLITE_BUSY exhausted retries", slog.Int("attempts", attempts), slog.String("err", err.Error()))
	}
	return err
}

// SchemaVersion tracks the current database schema version.
// Bump this when adding migrations.
const SchemaVersion = 13

// costMessageIDBackfillKey marks the one-time message_id backfill of legacy
// cost_events rows as done.
const costMessageIDBackfillKey = "cost_events_message_id_backfill_v1"

// StateDB wraps a SQLite database for session/group persistence.
// Thread-safe for concurrent use from multiple goroutines within one process.
// Multiple OS processes can safely read/write via WAL mode + busy timeout.
type StateDB struct {
	db       *sql.DB
	pid      int
	readOnly bool
	// token identifies this StateDB's owning process instance for session
	// claim ownership (see ClaimSessions). Raw PID alone is not a safe
	// ownership key: after this process exits, the OS can recycle its PID for
	// an unrelated process, which would then silently inherit this process's
	// ghost claims. Combining pid + process start time + random bytes makes
	// the token practically unique for the life of the machine. Generated
	// once per Open(), stable for the process's lifetime.
	token string
	// path is the on-disk path of the SQLite database file. Retained so
	// destructive write paths can snapshot the file to "<path>.bak" before a
	// large DELETE+re-insert sweep (S2 data-loss safeguard, 2026-06-04
	// incident). Empty for in-memory databases (no file to back up).
	path string
	// profile is the profile BindProfile confirmed this database belongs to;
	// empty when the handle was never bound.
	profile string
	// registryStatusReadHook is a test seam (#3425 review N1): it runs inside
	// a registry load's read transaction, after the registry rows and before
	// the status/acknowledged columns, so a test can commit a concurrent write
	// between the two reads. Nil outside tests.
	registryStatusReadHook atomic.Pointer[func()]
}

// SetRegistryStatusReadHookForTest installs f as the registry status-read
// seam and returns a func that removes it. Tests only.
func (s *StateDB) SetRegistryStatusReadHookForTest(f func()) (restore func()) {
	s.registryStatusReadHook.Store(&f)
	return func() { s.registryStatusReadHook.Store(nil) }
}

func (s *StateDB) runRegistryStatusReadHook() {
	if s == nil {
		return
	}
	if f := s.registryStatusReadHook.Load(); f != nil && *f != nil {
		(*f)()
	}
}

// newOwnerToken builds a claim-ownership token unique to this process
// instance: `<pid>-<started-unix>-<uuid>`. The pid/started prefix keeps the
// token self-describing when inspecting session_claims by hand; the UUID makes
// it collision-proof under PID reuse.
func newOwnerToken(pid int) string {
	return fmt.Sprintf("%d-%d-%s", pid, time.Now().Unix(), uuid.NewString())
}

// backupRowDropThreshold is the minimum number of rows a single
// saveInstancesOnce sweep must DELETE before it is worth snapshotting the DB
// file to "<path>.bak". A sweep that drops one or two rows is routine session
// churn (a session was removed/renamed); backing the file up on every such save
// would thrash the disk. The 2026-06-04 incident wiped the entire populated
// table at once, so a meaningful-drop gate catches the catastrophic case while
// staying quiet during normal operation.
const backupRowDropThreshold = 3

// InstanceRow represents a session row in the database.
type InstanceRow struct {
	ID                 string
	Title              string
	ProjectPath        string
	GroupPath          string
	Order              int
	Command            string
	Wrapper            string
	Tool               string
	Status             string
	TmuxSession        string
	CreatedAt          time.Time
	LastAccessed       time.Time
	ParentSessionID    string
	IsConductor        bool
	NoTransitionNotify bool
	// TmuxSocketName mirrors Instance.TmuxSocketName (v1.7.50+, issue #687).
	// Empty for pre-v1.7.50 rows — those keep targeting the default server
	// after upgrade.
	TmuxSocketName string
	// TitleLocked blocks Claude session-name sync into Title (v1.7.52+, issue #697).
	TitleLocked bool
	// AutoName marks Title as a machine-generated quick-session handle (v12).
	// AutoNameDescription holds the last captured Claude task description so an
	// auto-named session can show its meaningful name on reopen even when
	// stopped/idle (no live pane title). Both default to zero for legacy rows.
	AutoName            bool
	AutoNameDescription string
	WorktreePath        string
	WorktreeRepo        string
	WorktreeBranch      string
	// Account is the per-session named account (v1.9.22+, issue #924). Maps to
	// `[profiles.<account>.claude].config_dir` at spawn time and becomes the
	// most-specific level in the CLAUDE_CONFIG_DIR resolution chain. Empty
	// means "fall through to conductor/group/env/profile/global/default".
	Account string
	// Pin anchors the session to the top/bottom of its group (pin-sessions
	// feature). "", "top", or "bottom"; empty (the column default) means not
	// pinned, so legacy rows need no backfill.
	Pin      string
	ToolData json.RawMessage // JSON blob for tool-specific data
	// ArchivedAt is non-zero when the session is archived (hidden from active lists).
	ArchivedAt time.Time
}

type existingAutoNameFields struct {
	found       bool
	autoName    bool
	description string
}

func mergeAutoNameFields(inst *InstanceRow, existing existingAutoNameFields) (bool, string) {
	if !existing.found {
		return inst.AutoName, inst.AutoNameDescription
	}

	autoName := inst.AutoName
	if !existing.autoName && inst.AutoName {
		// A stale full-row save must not resurrect AutoName after a newer writer
		// cleared it through an explicit rename/title sync.
		autoName = false
	}

	description := inst.AutoNameDescription
	if description == "" && existing.description != "" {
		// The capture path writes non-empty descriptions with a targeted UPDATE.
		// Keep that fresher value when a stale snapshot still has the old empty
		// column value.
		description = existing.description
	}
	return autoName, description
}

// NOTE: title/title_locked are deliberately NOT merge-protected the way
// auto_name is. auto_name's merge is safe because it only blocks one
// direction (stale payload resurrecting true after a fresher writer cleared
// it) — a row-level heuristic can't safely do that for title_locked, because
// an incoming "unlocked" payload is ambiguous: it's either a stale snapshot
// from a racing writer (must be rejected) or a deliberate `session
// set-title-lock off` (must be honored), and both look identical as plain
// row data. That ambiguity can only be resolved at the write site that
// actually knows its own freshness — see UpdateTitleIfUnlocked, used by the
// hook-triggered Claude title sync (cmd/agent-deck/hook_name_sync.go) instead
// of a full stale-snapshot round-trip through UpsertInstances.

// WatcherRow represents a watcher row in the database.
type WatcherRow struct {
	ID         string
	Name       string
	Type       string
	ConfigPath string
	Status     string
	Conductor  string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// WatcherEventRow represents a single event row from the watcher_events table.
type WatcherEventRow struct {
	ID              int64
	WatcherID       string
	DedupKey        string
	Sender          string
	Subject         string
	RoutedTo        string
	SessionID       string
	TriageSessionID string
	Body            string
	CreatedAt       time.Time
}

// CostEventRow mirrors the cost_events table for raw round-trip operations
// (e.g., cross-profile migration). The canonical CostEvent type lives in
// internal/costs, but we keep this minimal struct here so the statedb package
// can read/write rows without a circular import.
type CostEventRow struct {
	ID                  string
	SessionID           string
	Timestamp           string // RFC3339; preserve verbatim — cost_events stores TEXT
	Model               string
	InputTokens         int64
	OutputTokens        int64
	CacheReadTokens     int64
	CacheWriteTokens    int64
	CostMicrodollars    int64
	BudgetStopTriggered bool
}

// GroupRow represents a group row in the database.
type GroupRow struct {
	Path        string
	Name        string
	Expanded    bool
	Order       int
	DefaultPath string
	// MaxConcurrent caps simultaneous running sessions in this group (v1.9.1).
	// 0 = unlimited (legacy default for groups predating this field); 1 = serial
	// (default for newly-created groups); N>=2 = bounded parallelism.
	MaxConcurrent int
}

// StatusRow holds status + acknowledgment for a session.
type StatusRow struct {
	Status       string
	Tool         string
	Acknowledged bool
	// AcknowledgedAt is when the user last marked the session seen (zero when
	// not acknowledged).
	AcknowledgedAt time.Time
	// HookLag is the persisted tool_data.hook_lag extra (nil when absent):
	// the completed-turn samples a CLI pass recorded for a Claude session
	// whose hook still says running (session/hook_lag.go).
	HookLag json.RawMessage
}

// RecentSessionRow captures the config of a deleted session for quick re-creation.
type RecentSessionRow struct {
	ID             string // SHA-256 dedup key (title+path+tool+group)
	Title          string
	ProjectPath    string
	GroupPath      string
	Command        string
	Wrapper        string
	Tool           string
	ToolOptions    json.RawMessage // serialized ToolOptionsWrapper
	SandboxEnabled bool
	GeminiYoloMode *bool
	DeletedAt      time.Time
}

// global singleton for cross-package access (status writes from background worker)
var (
	globalDB   *StateDB
	globalDBMu sync.RWMutex
)

// SetGlobal sets the global StateDB instance.
func SetGlobal(db *StateDB) {
	globalDBMu.Lock()
	globalDB = db
	globalDBMu.Unlock()
}

// GetGlobal returns the global StateDB instance (may be nil).
func GetGlobal() *StateDB {
	globalDBMu.RLock()
	defer globalDBMu.RUnlock()
	return globalDB
}

// BeforeCreate, when set, runs before Open creates a database file that does
// not exist yet. The session package uses it to record a new install
// (install_kind.go) before this release creates its first state.db.
var BeforeCreate func(dbPath string)

// Open creates or opens a SQLite database at dbPath with WAL mode and busy timeout.
//
// busy_timeout and foreign_keys are PER-CONNECTION pragmas in SQLite, so they
// MUST be passed via the DSN's `_pragma` parameter — setting them once via
// db.Exec only affects whichever pool connection happened to run the PRAGMA.
// Pre-fix, fresh connections in the pool defaulted to busy_timeout=0, which
// turned every transient lock into an immediate SQLITE_BUSY at the application
// level. journal_mode=WAL is persistent on the database file, so it can stay
// as a one-shot Exec.
func Open(dbPath string) (*StateDB, error) {
	db, _, err := OpenCreating(dbPath)
	return db, err
}

// OpenCreating is Open that also reports whether this call created the
// database file. Of several processes opening a missing database at once,
// exactly one sees created: the file is made with O_EXCL.
func OpenCreating(dbPath string) (*StateDB, bool, error) {
	if BeforeCreate != nil {
		if _, err := os.Lstat(dbPath); errors.Is(err, os.ErrNotExist) {
			BeforeCreate(dbPath)
		}
	}
	// Ensure parent directory exists
	if err := os.MkdirAll(filepath.Dir(dbPath), 0700); err != nil {
		return nil, false, fmt.Errorf("statedb: mkdir: %w", err)
	}

	created, err := createPrivateDB(dbPath)
	if err != nil {
		return nil, false, err
	}
	dsn, err := FileDSN(dbPath, "mode=rw&_pragma=busy_timeout(5000)&_pragma=foreign_keys(on)")
	if err != nil {
		return nil, created, err
	}
	db, err := openReadWrite(dbPath, dsn)
	return db, created, err
}

// OpenExisting opens a database that must already exist, read-write like
// Open. It never creates the file or its directory: a database removed
// after the caller checked for it is an error here, not a new empty store.
func OpenExisting(dbPath string) (*StateDB, error) {
	fi, err := os.Stat(dbPath)
	if err != nil {
		return nil, fmt.Errorf("statedb: open existing: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("statedb: open existing: not a regular file")
	}
	tightenPrivate(dbPath)
	// mode=rw: SQLite fails instead of creating a missing file.
	dsn, err := FileDSN(dbPath, "mode=rw&_pragma=busy_timeout(5000)&_pragma=foreign_keys(on)")
	if err != nil {
		return nil, err
	}
	return openReadWrite(dbPath, dsn)
}

// FileDSN is the SQLite URI for exactly the file at path, with query as its
// parameters. The path is percent-encoded (net/url), so '%', '#' and '?' in
// it stay part of the name: SQLite decodes the URI back to the same path the
// caller checked, and the parameters (mode=rw in particular) cannot be cut
// off or replaced by the path. Never build a file: name by concatenation.
// A relative path is made absolute first: in file://<relative> SQLite would
// read the first path element as the URI authority, failing the open or (for
// "localhost/...") opening a different, absolute file.
func FileDSN(path, query string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("statedb: absolute path: %w", err)
	}
	u := url.URL{Scheme: "file", Path: abs, RawQuery: query}
	return u.String(), nil
}

func openReadWrite(dbPath, dsn string) (*StateDB, error) {
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("statedb: open: %w", err)
	}

	// WAL mode: persistent on the file, not per-connection.
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		db.Close()
		return nil, fmt.Errorf("statedb: wal mode: %w", err)
	}
	// The WAL side files hold the same rows until a checkpoint: same mode.
	// SQLite gives new ones the database file's mode; ones left by an older
	// release (or a 0644 database) are tightened here.
	tightenPrivate(dbPath + "-wal")
	tightenPrivate(dbPath + "-shm")

	pid := os.Getpid()
	return &StateDB{db: db, pid: pid, path: dbPath, token: newOwnerToken(pid)}, nil
}

// createPrivateDB makes sure a state.db that Open is about to create
// starts private: a missing file is created empty with mode 0600 (O_EXCL,
// so nothing put there first is opened through; SQLite treats an empty file
// as a new database and gives its -wal and -shm files the same mode). An
// existing regular file wider than 0600, such as one an older release
// created 0644, is tightened best-effort without being opened (see
// tightenPrivate): state.db holds session titles, paths and prompts, and
// only its owner needs it. A symlink or anything else that is not a regular
// file is left as it is, as before.
//
// createMu serializes it across goroutines: the new file's descriptor is
// closed before createPrivateDB returns, and every Open calls this before
// SQLite touches the path, so no SQLite connection in this process can hold
// a lock on the file when that descriptor is closed (closing any descriptor
// of a file drops the process's POSIX locks on it).
func createPrivateDB(path string) (bool, error) {
	createMu.Lock()
	defer createMu.Unlock()
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		// The umask may have taken more than group/other bits.
		chErr := f.Chmod(0o600)
		if cErr := f.Close(); cErr != nil {
			return true, fmt.Errorf("statedb: close new database file: %w", cErr)
		}
		if chErr != nil {
			return true, fmt.Errorf("statedb: chmod new database file: %w", chErr)
		}
		return true, nil
	}
	if !errors.Is(err, os.ErrExist) {
		return false, fmt.Errorf("statedb: create: %w", err)
	}
	tightenPrivate(path)
	return false, nil
}

// createMu guards createPrivateDB; see there.
var createMu sync.Mutex

// tightenPrivate sets a regular file that is group- or world-accessible to
// 0600. It never opens the file: SQLite keeps its locks as POSIX fcntl
// locks, and closing any other descriptor of the database or its -shm in
// this process would drop the locks every open connection here holds. So
// it checks the path with Lstat (a symlink, FIFO or other non-regular file
// is left alone) and changes the mode by path, only when it is wider than
// 0600. The path is in agent-deck's own data dir, which only its owner can
// write, so only the owner could swap the file between Lstat and chmod. Errors are ignored:
// a file it cannot change keeps working, and the security probe still
// reports it.
func tightenPrivate(path string) {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 == 0 {
		return
	}
	_ = os.Chmod(path, 0o600)
}

// OpenReadOnly opens an existing database without creating files, changing
// pragmas, migrating schema, or checkpointing WAL state. It is intended for
// product surfaces whose contract forbids every filesystem mutation.
func OpenReadOnly(dbPath string) (*StateDB, error) {
	if _, err := os.Stat(dbPath); err != nil {
		return nil, err
	}
	// immutable=1 prevents SQLite from creating/updating WAL/SHM sidecars and
	// is required by the byte-zero-effect contract of callers using this API.
	return openReadOnlyDatabase(dbPath, true)
}

// OpenReadOnlyLive reads the current WAL-backed database without initializing
// schema, writing rows, changing journal mode or checkpointing. Unlike the
// immutable evidence reader, SQLite may access WAL/SHM coordination files.
func OpenReadOnlyLive(dbPath string) (*StateDB, error) {
	if _, err := os.Stat(dbPath); err != nil {
		return nil, err
	}
	return openReadOnlyDatabase(dbPath, false)
}

// OpenReadOnlyNoCreate reads an existing WAL, even if its shared memory
// index needs rebuilding. A mode=ro connection can otherwise create a
// missing WAL just by reading a previously checkpointed database.
func OpenReadOnlyNoCreate(dbPath string) (*StateDB, error) {
	path, err := filepath.EvalSymlinks(dbPath)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(path + "-wal"); os.IsNotExist(err) {
		return OpenReadOnly(path)
	} else if err != nil {
		return nil, err
	}
	return OpenReadOnlyLive(path)
}

func openReadOnlyDatabase(dbPath string, immutable bool) (*StateDB, error) {
	query := "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(5000)"
	if immutable {
		query += "&immutable=1"
	}
	dsn, err := FileDSN(dbPath, query)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("statedb: open read-only: %w", err)
	}
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("statedb: open read-only: %w", err)
	}
	pid := os.Getpid()
	return &StateDB{db: db, pid: pid, path: dbPath, token: newOwnerToken(pid), readOnly: true}, nil
}

// Path is the on-disk path of the database file; empty for an in-memory one.
func (s *StateDB) Path() string { return s.path }

// Close checkpoints WAL and closes the database.
func (s *StateDB) Close() error {
	if s.readOnly {
		return s.db.Close()
	}
	// Checkpoint WAL to merge it back into the main database file
	_, _ = s.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	return s.db.Close()
}

// DB returns the underlying sql.DB for advanced use cases (e.g., testing).
func (s *StateDB) DB() *sql.DB {
	return s.db
}

// Migrate creates tables if they don't exist and runs any pending migrations.
func (s *StateDB) Migrate() error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("statedb: begin migrate: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// metadata table
	if _, err := tx.Exec(`
		CREATE TABLE IF NOT EXISTS metadata (
			key   TEXT PRIMARY KEY,
			value TEXT NOT NULL
		)
	`); err != nil {
		return fmt.Errorf("statedb: create metadata: %w", err)
	}

	// instances table
	if _, err := tx.Exec(`
		CREATE TABLE IF NOT EXISTS instances (
			id              TEXT PRIMARY KEY,
			title           TEXT NOT NULL,
			project_path    TEXT NOT NULL,
			group_path      TEXT NOT NULL DEFAULT 'my-sessions',
			sort_order      INTEGER NOT NULL DEFAULT 0,
			command         TEXT NOT NULL DEFAULT '',
			wrapper         TEXT NOT NULL DEFAULT '',
			tool            TEXT NOT NULL DEFAULT 'shell',
			status          TEXT NOT NULL DEFAULT 'error',
			tmux_session     TEXT NOT NULL DEFAULT '',
			tmux_socket_name TEXT NOT NULL DEFAULT '',
			created_at      INTEGER NOT NULL,
			last_accessed   INTEGER NOT NULL DEFAULT 0,
			parent_session_id TEXT NOT NULL DEFAULT '',
			is_conductor            INTEGER NOT NULL DEFAULT 0,
			no_transition_notify    INTEGER NOT NULL DEFAULT 0,
			title_locked            INTEGER NOT NULL DEFAULT 0,
			worktree_path     TEXT NOT NULL DEFAULT '',
			worktree_repo     TEXT NOT NULL DEFAULT '',
			worktree_branch   TEXT NOT NULL DEFAULT '',
			account           TEXT NOT NULL DEFAULT '',
			archived_at       INTEGER NOT NULL DEFAULT 0,
			auto_name              INTEGER NOT NULL DEFAULT 0,
			auto_name_description  TEXT NOT NULL DEFAULT '',
			pin             TEXT NOT NULL DEFAULT '',
			last_sent_at    INTEGER NOT NULL DEFAULT 0,
			tool_data       TEXT NOT NULL DEFAULT '{}',
			acknowledged    INTEGER NOT NULL DEFAULT 0,
			acknowledged_at INTEGER NOT NULL DEFAULT 0
		)
	`); err != nil {
		return fmt.Errorf("statedb: create instances: %w", err)
	}

	// groups table.
	// max_concurrent (v1.9.1): caps simultaneous running sessions in the
	// group. DEFAULT 0 preserves backward compat (legacy unlimited) for any
	// row inserted before this column existed; newly-created groups set 1.
	if _, err := tx.Exec(`
		CREATE TABLE IF NOT EXISTS groups (
			path           TEXT PRIMARY KEY,
			name           TEXT NOT NULL,
			expanded       INTEGER NOT NULL DEFAULT 1,
			sort_order     INTEGER NOT NULL DEFAULT 0,
			default_path   TEXT NOT NULL DEFAULT '',
			max_concurrent INTEGER NOT NULL DEFAULT 0
		)
	`); err != nil {
		return fmt.Errorf("statedb: create groups: %w", err)
	}

	// ALTER for pre-existing databases (idempotent: ignore "duplicate column").
	if _, err := tx.Exec(`ALTER TABLE groups ADD COLUMN max_concurrent INTEGER NOT NULL DEFAULT 0`); err != nil {
		// SQLite returns "duplicate column name" when the column already exists.
		if !strings.Contains(err.Error(), "duplicate column") {
			return fmt.Errorf("statedb: add groups.max_concurrent: %w", err)
		}
	}

	// instance heartbeats
	if _, err := tx.Exec(`
		CREATE TABLE IF NOT EXISTS instance_heartbeats (
			pid        INTEGER PRIMARY KEY,
			started    INTEGER NOT NULL,
			heartbeat  INTEGER NOT NULL,
			is_primary INTEGER NOT NULL DEFAULT 0
		)
	`); err != nil {
		return fmt.Errorf("statedb: create heartbeats: %w", err)
	}

	// session claims: per-session polling ownership for multi-instance
	// deduplication ([performance] claim_polling). One row per session that
	// some instance actively polls; heartbeat-stale rows are taken over.
	// owner_token, not owner_pid, is the ownership identity: it survives PID
	// reuse (see StateDB.token doc); owner_pid is kept for display/debugging.
	if _, err := tx.Exec(`
		CREATE TABLE IF NOT EXISTS session_claims (
			session_id  TEXT PRIMARY KEY,
			owner_pid   INTEGER NOT NULL,
			owner_token TEXT NOT NULL DEFAULT '',
			claimed_at  INTEGER NOT NULL,
			heartbeat   INTEGER NOT NULL,
			scope       TEXT NOT NULL DEFAULT ''
		)
	`); err != nil {
		return fmt.Errorf("statedb: create session_claims: %w", err)
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_session_claims_owner ON session_claims(owner_token)`); err != nil {
		return fmt.Errorf("statedb: create idx_session_claims_owner: %w", err)
	}

	// recent_sessions table (schema v2)
	if _, err := tx.Exec(`
		CREATE TABLE IF NOT EXISTS recent_sessions (
			id              TEXT PRIMARY KEY,
			title           TEXT NOT NULL,
			project_path    TEXT NOT NULL,
			group_path      TEXT NOT NULL DEFAULT '',
			command         TEXT NOT NULL DEFAULT '',
			wrapper         TEXT NOT NULL DEFAULT '',
			tool            TEXT NOT NULL DEFAULT '',
			tool_options    TEXT NOT NULL DEFAULT '{}',
			sandbox_enabled INTEGER NOT NULL DEFAULT 0,
			gemini_yolo     INTEGER,
			deleted_at      INTEGER NOT NULL
		)
	`); err != nil {
		return fmt.Errorf("statedb: create recent_sessions: %w", err)
	}

	// cost_events table (cost tracking)
	if _, err := tx.Exec(`
		CREATE TABLE IF NOT EXISTS cost_events (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			timestamp DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			model TEXT NOT NULL,
			input_tokens INTEGER NOT NULL DEFAULT 0,
			output_tokens INTEGER NOT NULL DEFAULT 0,
			cache_read_tokens INTEGER NOT NULL DEFAULT 0,
			cache_write_tokens INTEGER NOT NULL DEFAULT 0,
			cost_microdollars INTEGER NOT NULL DEFAULT 0,
			budget_stop_triggered INTEGER NOT NULL DEFAULT 0,
			message_id TEXT NOT NULL DEFAULT '',
			harness_session_id TEXT NOT NULL DEFAULT '',
			project_path TEXT NOT NULL DEFAULT '',
			account TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT ''
		)
	`); err != nil {
		return fmt.Errorf("statedb: create cost_events: %w", err)
	}

	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_cost_events_session ON cost_events(session_id)`); err != nil {
		return fmt.Errorf("statedb: create cost_events session index: %w", err)
	}
	if _, err := tx.Exec(`CREATE INDEX IF NOT EXISTS idx_cost_events_timestamp ON cost_events(timestamp)`); err != nil {
		return fmt.Errorf("statedb: create cost_events timestamp index: %w", err)
	}
	if err := foldLegacyHookCostRows(tx); err != nil {
		return fmt.Errorf("statedb: fold legacy hook cost rows: %w", err)
	}

	// watchers table (v5)
	if _, err := tx.Exec(`
		CREATE TABLE IF NOT EXISTS watchers (
			id          TEXT PRIMARY KEY,
			name        TEXT UNIQUE NOT NULL,
			type        TEXT NOT NULL,
			config_path TEXT NOT NULL,
			status      TEXT NOT NULL DEFAULT 'stopped',
			conductor   TEXT NOT NULL DEFAULT '',
			created_at  INTEGER NOT NULL,
			updated_at  INTEGER NOT NULL
		)
	`); err != nil {
		return fmt.Errorf("statedb: create watchers: %w", err)
	}

	// watcher_events table (v5 + Phase 18: triage_session_id)
	if _, err := tx.Exec(`
		CREATE TABLE IF NOT EXISTS watcher_events (
			id                INTEGER PRIMARY KEY AUTOINCREMENT,
			watcher_id        TEXT NOT NULL REFERENCES watchers(id),
			dedup_key         TEXT NOT NULL,
			sender            TEXT NOT NULL DEFAULT '',
			subject           TEXT NOT NULL DEFAULT '',
			routed_to         TEXT NOT NULL DEFAULT '',
			session_id        TEXT NOT NULL DEFAULT '',
			triage_session_id TEXT NOT NULL DEFAULT '',
			body              TEXT NOT NULL DEFAULT '',
			created_at        INTEGER NOT NULL,
			UNIQUE(watcher_id, dedup_key)
		)
	`); err != nil {
		return fmt.Errorf("statedb: create watcher_events: %w", err)
	}

	if _, err := tx.Exec(`
		CREATE INDEX IF NOT EXISTS idx_watcher_events_watcher_created
		ON watcher_events(watcher_id, created_at DESC)
	`); err != nil {
		return fmt.Errorf("statedb: create watcher_events index: %w", err)
	}

	// Recall phase 1: session_hints / session_tags / session_links.
	// Additive CREATE TABLE IF NOT EXISTS only; SchemaVersion stays at 13
	// (see recall_hints.go for why).
	if err := migrateRecallTables(tx); err != nil {
		return err
	}

	// Triggers view (#2702): additive tables, SchemaVersion unchanged.
	if err := migrateTriggerTables(tx); err != nil {
		return err
	}
	if err := migrateStatusChanges(tx); err != nil {
		return err
	}
	// Append-only status history (observability): additive, SchemaVersion unchanged.
	if err := migrateStatusHistory(tx); err != nil {
		return err
	}
	// Last observed substate per session (#3220): additive, SchemaVersion unchanged.
	if err := migrateSessionSubstates(tx); err != nil {
		return err
	}

	// Watcher delivery refusals: additive table, SchemaVersion unchanged.
	if err := migrateWatcherDeliveryRefusals(tx); err != nil {
		return err
	}

	if _, err := tx.Exec(claudeStatuslineSchema); err != nil {
		return fmt.Errorf("statedb: create Claude statusline cache: %w", err)
	}

	// ALTER TABLE migrations for existing databases.
	// CREATE TABLE IF NOT EXISTS won't add new columns to tables that already exist.
	// Each migration is idempotent: errors from "duplicate column" are silently ignored.
	// See CLAUDE.md "Schema Migration Safety": every new column MUST have a corresponding ALTER TABLE.
	alterMigrations := []string{
		"ALTER TABLE instances ADD COLUMN acknowledged INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE instances ADD COLUMN acknowledged_at INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE watcher_events ADD COLUMN triage_session_id TEXT NOT NULL DEFAULT ''",
		// Slack-truncation fix: full message text alongside the (first-line,
		// 200-byte) subject label, so the conductor bridge can forward the
		// complete message instead of a truncated subject. Default '' keeps
		// pre-fix rows readable (bridge falls back to subject when body is '').
		"ALTER TABLE watcher_events ADD COLUMN body TEXT NOT NULL DEFAULT ''",
		// v7 (issue #687, v1.7.50): per-session tmux socket isolation.
		// Default '' keeps the pre-v1.7.50 behavior for existing rows.
		"ALTER TABLE instances ADD COLUMN tmux_socket_name TEXT NOT NULL DEFAULT ''",
		// v8 (issue #697, v1.7.52): title lock blocks Claude session-name sync.
		// Default 0 keeps the pre-v1.7.52 behavior (#572 sync default-on) for existing rows.
		"ALTER TABLE instances ADD COLUMN title_locked INTEGER NOT NULL DEFAULT 0",
		// v9 (issue #924): per-session named account. Default '' preserves
		// the pre-v1.9.22 behavior for legacy rows (fall through to
		// conductor/group/env/profile/global/default).
		"ALTER TABLE instances ADD COLUMN account TEXT NOT NULL DEFAULT ''",
		// v10 (archive-sessions): ArchivedAt timestamp. Default 0 means
		// "not archived" for all pre-existing rows.
		"ALTER TABLE instances ADD COLUMN archived_at INTEGER NOT NULL DEFAULT 0",
		// v11 (pin-sessions): per-session pin to top/bottom of group. Default ''
		// means "not pinned" for all pre-existing rows.
		"ALTER TABLE instances ADD COLUMN pin TEXT NOT NULL DEFAULT ''",
		// v12 (quick-session Claude-name display): AutoName flag + the last
		// captured task description. Defaults (0, '') keep legacy rows showing
		// their handle until they are recreated as quick sessions.
		"ALTER TABLE instances ADD COLUMN auto_name INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE instances ADD COLUMN auto_name_description TEXT NOT NULL DEFAULT ''",
		// v13 (self-heal Stage 1, #1457-followup): the "we talked to it" clock.
		// Set by the keysender on every delivered injection. The self-heal stuck
		// predicate measures the idle_at_empty_prompt dwell from this timestamp:
		// a session is only stuck at an empty prompt if WE sent it something and
		// nothing happened. Default 0 ("never sent") preserves legacy rows as
		// deliberate-idle (never a self-heal candidate). Additive + targeted-write
		// only (WriteLastSentAt); never part of a whole-row REPLACE/SaveInstances.
		"ALTER TABLE instances ADD COLUMN last_sent_at INTEGER NOT NULL DEFAULT 0",
		// Triggers view (#2702): unit_kind arrived after the first build of the
		// triggers table; a DB made by that build lacks it.
		"ALTER TABLE triggers ADD COLUMN unit_kind TEXT NOT NULL DEFAULT ''",
		// Token tracking for every transcript, not only deck sessions: the
		// API message id (one row per message, across sessions and accounts),
		// the harness's own session id, the project (record cwd), the
		// account (config dir slot) and where the row came from
		// (transcript|hook). Defaults keep legacy rows as they were.
		"ALTER TABLE cost_events ADD COLUMN message_id TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE cost_events ADD COLUMN harness_session_id TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE cost_events ADD COLUMN project_path TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE cost_events ADD COLUMN account TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE cost_events ADD COLUMN source TEXT NOT NULL DEFAULT ''",
	}
	for _, stmt := range alterMigrations {
		if _, err := tx.Exec(stmt); err != nil {
			// Ignore "duplicate column name" errors (column already exists)
			if !strings.Contains(err.Error(), "duplicate column") {
				return fmt.Errorf("statedb: alter migration: %w", err)
			}
		}
	}

	// One row per API message: a forked or resumed transcript repeats the
	// records of the conversation it came from, and a worker home links its
	// projects/ back to the account's, so the same message is read twice.
	// Legacy rows have message_id '' and are not constrained.
	if _, err := tx.Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_cost_events_message ON cost_events(message_id) WHERE message_id != ''`); err != nil {
		return fmt.Errorf("statedb: create cost_events message index: %w", err)
	}
	// Rows stored before message_id existed are keyed "<instance>_<message
	// id>" (Claude ids start "msg_"): give them their message id so a later
	// transcript sync of the same message finds them instead of adding a
	// second row. OR IGNORE keeps the first row of a message stored twice.
	// Count first: Migrate runs on every open.
	// Once (metadata flag): Migrate runs on every open.
	var backfilled string
	if err := tx.QueryRow(`SELECT value FROM metadata WHERE key = ?`, costMessageIDBackfillKey).Scan(&backfilled); err != nil || backfilled == "" {
		if _, err := tx.Exec(`UPDATE OR IGNORE cost_events SET message_id = substr(id, instr(id, '_msg_') + 1)
			WHERE message_id = '' AND instr(id, '_msg_') > 0`); err != nil {
			return fmt.Errorf("statedb: backfill cost_events message_id: %w", err)
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO metadata (key, value) VALUES (?, '1')`, costMessageIDBackfillKey); err != nil {
			return fmt.Errorf("statedb: record cost_events message_id backfill: %w", err)
		}
	}

	// Sessions marked seen before acknowledged_at existed (or by an older
	// binary sharing this database) have no visit time; use the last visit
	// (last_accessed, whole seconds). A Stop that finished after it, even
	// while agent-deck was closed, then still reads as unseen. Rows with no
	// recorded visit stay at 0, so any Stop clears them as before. Count
	// first: Migrate runs on every open, and an unconditional UPDATE would be
	// a write per open.
	var legacyAcks int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM instances WHERE acknowledged = 1 AND acknowledged_at = 0 AND last_accessed > 0`).Scan(&legacyAcks); err != nil {
		return fmt.Errorf("statedb: count legacy acknowledgments: %w", err)
	}
	if legacyAcks > 0 {
		if _, err := tx.Exec(`UPDATE instances SET acknowledged_at = last_accessed * 1000 WHERE acknowledged = 1 AND acknowledged_at = 0 AND last_accessed > 0`); err != nil {
			return fmt.Errorf("statedb: backfill acknowledged_at: %w", err)
		}
	}

	// Set schema version only when missing or changed.
	// Avoiding a write on every open reduces lock contention between CLI processes.
	schemaVersion := fmt.Sprintf("%d", SchemaVersion)
	var existingVersion string
	err = tx.QueryRow(`SELECT value FROM metadata WHERE key = 'schema_version'`).Scan(&existingVersion)
	switch {
	case err == sql.ErrNoRows:
		if _, err := tx.Exec(`
			INSERT INTO metadata (key, value) VALUES ('schema_version', ?)
		`, schemaVersion); err != nil {
			return fmt.Errorf("statedb: insert schema version: %w", err)
		}
	case err != nil:
		return fmt.Errorf("statedb: read schema version: %w", err)
	case existingVersion != schemaVersion:
		oldVer, _ := strconv.Atoi(existingVersion)
		if oldVer < 4 {
			if _, err := tx.Exec(`ALTER TABLE instances ADD COLUMN is_conductor INTEGER NOT NULL DEFAULT 0`); err != nil {
				if !strings.Contains(err.Error(), "duplicate column") {
					return fmt.Errorf("statedb: migrate v4 is_conductor: %w", err)
				}
			}
			// Backfill: mark existing sessions whose title starts with "conductor-"
			if _, err := tx.Exec(`UPDATE instances SET is_conductor = 1 WHERE title LIKE 'conductor-%'`); err != nil {
				return fmt.Errorf("statedb: migrate v4 backfill is_conductor: %w", err)
			}
		}
		// v5: Watcher tables are new (CREATE TABLE IF NOT EXISTS handles creation).
		// No column backfill needed for v5.
		if oldVer < 6 {
			if _, err := tx.Exec(`ALTER TABLE instances ADD COLUMN no_transition_notify INTEGER NOT NULL DEFAULT 0`); err != nil {
				if !strings.Contains(err.Error(), "duplicate column") {
					return fmt.Errorf("statedb: migrate v6 no_transition_notify: %w", err)
				}
			}
		}
		if oldVer < 8 {
			if _, err := tx.Exec(`ALTER TABLE instances ADD COLUMN title_locked INTEGER NOT NULL DEFAULT 0`); err != nil {
				if !strings.Contains(err.Error(), "duplicate column") {
					return fmt.Errorf("statedb: migrate v8 title_locked: %w", err)
				}
			}
		}
		if oldVer < 9 {
			if _, err := tx.Exec(`ALTER TABLE instances ADD COLUMN account TEXT NOT NULL DEFAULT ''`); err != nil {
				if !strings.Contains(err.Error(), "duplicate column") {
					return fmt.Errorf("statedb: migrate v9 account: %w", err)
				}
			}
		}
		if oldVer < 10 {
			if _, err := tx.Exec(`ALTER TABLE instances ADD COLUMN archived_at INTEGER NOT NULL DEFAULT 0`); err != nil {
				if !strings.Contains(err.Error(), "duplicate column") {
					return fmt.Errorf("statedb: migrate v10 archived_at: %w", err)
				}
			}
		}
		if oldVer < 11 {
			if _, err := tx.Exec(`ALTER TABLE instances ADD COLUMN pin TEXT NOT NULL DEFAULT ''`); err != nil {
				if !strings.Contains(err.Error(), "duplicate column") {
					return fmt.Errorf("statedb: migrate v11 pin: %w", err)
				}
			}
		}
		if oldVer < 12 {
			if _, err := tx.Exec(`ALTER TABLE instances ADD COLUMN auto_name INTEGER NOT NULL DEFAULT 0`); err != nil {
				if !strings.Contains(err.Error(), "duplicate column") {
					return fmt.Errorf("statedb: migrate v12 auto_name: %w", err)
				}
			}
			if _, err := tx.Exec(`ALTER TABLE instances ADD COLUMN auto_name_description TEXT NOT NULL DEFAULT ''`); err != nil {
				if !strings.Contains(err.Error(), "duplicate column") {
					return fmt.Errorf("statedb: migrate v12 auto_name_description: %w", err)
				}
			}
		}
		if oldVer < 13 {
			// Self-heal Stage 1: the last_sent_at clock. Default 0 = "never sent",
			// so every legacy row reads as deliberate-idle (never a self-heal
			// candidate) until the keysender stamps it.
			if _, err := tx.Exec(`ALTER TABLE instances ADD COLUMN last_sent_at INTEGER NOT NULL DEFAULT 0`); err != nil {
				if !strings.Contains(err.Error(), "duplicate column") {
					return fmt.Errorf("statedb: migrate v13 last_sent_at: %w", err)
				}
			}
		}
		if _, err := tx.Exec(`
			UPDATE metadata SET value = ? WHERE key = 'schema_version'
		`, schemaVersion); err != nil {
			return fmt.Errorf("statedb: update schema version: %w", err)
		}
	}

	return tx.Commit()
}

// IsEmpty returns true if the instances table has no rows.
func (s *StateDB) IsEmpty() (bool, error) {
	count, err := s.InstanceCount()
	if err != nil {
		return false, err
	}
	return count == 0, nil
}

// InstanceCount returns the number of session rows (archived included). It
// is the "is this store populated" signal the profile-root selection uses
// to never prefer an empty store over a populated one.
func (s *StateDB) InstanceCount() (int, error) {
	var count int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM instances").Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

// --- Instance CRUD ---

func archivedAtUnix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UTC().Unix()
}

// upsertInstanceSQL is the full-row write shared by SaveInstance and
// saveInstancesOnce. InstanceRow does not model the seen mark (acknowledged /
// acknowledged_at): it is written only by targeted paths (SetAcknowledged*,
// and the running-write reset in WriteStatus & co.). INSERT OR REPLACE deletes
// and re-inserts the row, so leaving those columns out reset them to their
// defaults on every full save, wiping a mark another process wrote after this
// process loaded its snapshot (#2986 item 2). The stored values are carried
// over inside the statement itself (the VALUES subqueries run before the
// replace deletes the old row), so a concurrent SetAcknowledged cannot be lost
// in a pre-fetch/commit window. A row saved as "running" clears both, the same
// rule as writeStatusSQL.
//
// Trailing parameters after pin: status, id, status, id.
const upsertInstanceSQL = `
		INSERT OR REPLACE INTO instances (
			id, title, project_path, group_path, sort_order,
			command, wrapper, tool, status, tmux_session, tmux_socket_name,
			created_at, last_accessed,
			parent_session_id, is_conductor, no_transition_notify,
			worktree_path, worktree_repo, worktree_branch, account,
			archived_at, tool_data, title_locked, auto_name, auto_name_description, pin,
			acknowledged, acknowledged_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?,
			CASE WHEN ? = 'running' THEN 0 ELSE COALESCE((SELECT acknowledged FROM instances WHERE id = ?), 0) END,
			CASE WHEN ? = 'running' THEN 0 ELSE COALESCE((SELECT acknowledged_at FROM instances WHERE id = ?), 0) END)
	`

// SaveInstance inserts or replaces a single instance.
func (s *StateDB) SaveInstance(inst *InstanceRow) error {
	toolData := inst.ToolData
	if len(toolData) == 0 {
		toolData = json.RawMessage("{}")
	}

	// Preserve any tool_data keys not modeled by the typed schema (e.g.,
	// manually-set clear_on_compact). Without this merge, every
	// INSERT OR REPLACE silently drops user-managed extras.
	var existingToolData []byte
	existingAutoName := existingAutoNameFields{}
	if err := s.db.QueryRow("SELECT tool_data FROM instances WHERE id = ?", inst.ID).Scan(&existingToolData); err == nil {
		toolData = MergeToolDataExtras(json.RawMessage(existingToolData), toolData)
	}
	var existingAutoNameInt int
	if err := s.db.QueryRow("SELECT auto_name, auto_name_description FROM instances WHERE id = ?", inst.ID).Scan(&existingAutoNameInt, &existingAutoName.description); err == nil {
		existingAutoName.found = true
		existingAutoName.autoName = existingAutoNameInt != 0
	}

	isConductorInt := 0
	if inst.IsConductor {
		isConductorInt = 1
	}
	noTransitionNotifyInt := 0
	if inst.NoTransitionNotify {
		noTransitionNotifyInt = 1
	}
	titleLockedInt := 0
	if inst.TitleLocked {
		titleLockedInt = 1
	}
	autoName, autoNameDescription := mergeAutoNameFields(inst, existingAutoName)
	autoNameInt := 0
	if autoName {
		autoNameInt = 1
	}
	// Same live-claim carry-forward as saveInstancesOnce: a Devin claim
	// committed after the pre-read above must not be replaced away.
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`UPDATE instances SET id = id WHERE 0`); err != nil {
		return err
	}
	liveDevin, err := liveDevinBindings(tx)
	if err != nil {
		return err
	}
	toolData = keepLiveDevinBinding(inst.ID, inst.ToolData, toolData, liveDevin)
	if _, err := tx.Exec(upsertInstanceSQL,
		inst.ID, inst.Title, inst.ProjectPath, inst.GroupPath, inst.Order,
		inst.Command, inst.Wrapper, inst.Tool, inst.Status, inst.TmuxSession, inst.TmuxSocketName,
		inst.CreatedAt.Unix(), inst.LastAccessed.Unix(),
		inst.ParentSessionID, isConductorInt, noTransitionNotifyInt,
		inst.WorktreePath, inst.WorktreeRepo, inst.WorktreeBranch, inst.Account,
		archivedAtUnix(inst.ArchivedAt), string(toolData), titleLockedInt, autoNameInt, autoNameDescription, inst.Pin,
		inst.Status, inst.ID, inst.Status, inst.ID,
	); err != nil {
		return err
	}
	return tx.Commit()
}

// SaveInstances inserts or replaces multiple instances in a single transaction.
// It also removes any rows from the database that are not in the provided list.
//
// DANGER (#1550): the DELETE-NOT-IN sweep deletes any row a concurrent
// process inserted after the caller loaded its snapshot. Routine saves must
// use UpsertInstances instead; SaveInstances is reserved for whole-table
// replaces where the payload is authoritative (JSON->SQLite migration).
//
// Wrapped in withBusyRetry because parallel writers (CLI + TUI + heartbeat
// daemons) contend on the WAL writer slot. The whole save is idempotent at
// the row level (INSERT OR REPLACE + DELETE WHERE NOT IN), so retrying the
// outer transaction on SQLITE_BUSY is safe. Part of the v1.9.1 #909 fix.
func (s *StateDB) SaveInstances(insts []*InstanceRow) error {
	return withBusyRetry(func() error {
		return s.saveInstancesOnce(insts, true)
	})
}

// UpsertInstances inserts or replaces the given instances WITHOUT the
// DELETE-NOT-IN sweep: rows absent from the payload are left untouched, so a
// writer holding a stale snapshot can never delete sessions another process
// created after that snapshot was loaded (#1550). Deletions must be explicit
// and targeted: DeleteInstance / RemoveSessionAndVerify (#909), or
// ClearAllInstances for an intentional full wipe. An empty payload is a no-op.
func (s *StateDB) UpsertInstances(insts []*InstanceRow) error {
	return withBusyRetry(func() error {
		return s.saveInstancesOnce(insts, false)
	})
}

// saveInstancesOnce persists insts. When sweep is true, rows present in the
// database but absent from insts are deleted (see SaveInstances); when false,
// they are left untouched (see UpsertInstances).
func (s *StateDB) saveInstancesOnce(insts []*InstanceRow, sweep bool) error {
	// Upsert path with nothing to upsert: no-op without taking the write lock.
	if !sweep && len(insts) == 0 {
		return nil
	}

	// Pre-fetch existing mutable columns per instance ID so we can preserve state
	// written by targeted UPDATE paths. Without this merge, every INSERT OR
	// REPLACE can silently drop fresher data from another process.
	//
	// IMPORTANT: this read runs OUTSIDE the write transaction below.
	// In SQLite WAL mode, beginning a transaction with a read and then
	// trying to upgrade to a write fails with SQLITE_BUSY (rather than
	// waiting on busy_timeout) when another connection is currently
	// writing. Pre-reading on the raw DB handle avoids the upgrade path.
	// There is a tiny race window where a concurrent writer could modify
	// extras between this read and our commit; we accept it because
	// extras keys are rarely-mutated user-managed flags and the worst-case
	// outcome is one stale-overlay save, recoverable on next save.
	existingToolData := make(map[string]json.RawMessage, len(insts))
	existingAutoNames := make(map[string]existingAutoNameFields, len(insts))
	if len(insts) > 0 {
		placeholders := make([]string, len(insts))
		args := make([]any, len(insts))
		for i, inst := range insts {
			placeholders[i] = "?"
			args[i] = inst.ID
		}
		// #nosec G202 -- placeholders is a fixed sequence of "?" tokens generated
		// from len(insts); all values flow through args[], never the SQL string.
		query := "SELECT id, tool_data, auto_name, auto_name_description FROM instances WHERE id IN (" + strings.Join(placeholders, ",") + ")"
		rows, queryErr := s.db.Query(query, args...)
		if queryErr == nil {
			for rows.Next() {
				var id string
				var td []byte
				var autoNameInt int
				var autoNameDescription string
				if scanErr := rows.Scan(&id, &td, &autoNameInt, &autoNameDescription); scanErr == nil {
					existingToolData[id] = json.RawMessage(td)
					existingAutoNames[id] = existingAutoNameFields{
						found:       true,
						autoName:    autoNameInt != 0,
						description: autoNameDescription,
					}
				}
			}
			_ = rows.Close()
		}
	}
	saveAfterPreRead()

	// S2 data-loss safeguard (2026-06-04 incident): for a NON-empty payload,
	// the sweep below DELETEs every on-disk row whose id is absent from the new
	// set. Count that drop FIRST (on the raw handle, before opening the write
	// transaction — running a wal_checkpoint backup inside an open tx on the
	// same pool would deadlock). When the drop is meaningful
	// (>= backupRowDropThreshold), snapshot the DB file to "<path>.bak" so a
	// buggy-but-non-empty replace (the incident dropped most of the table at
	// once) stays recoverable. S1 already refuses the fully-empty sweep; S2
	// covers the large-but-not-empty replaces S1 cannot catch. The backup is
	// best-effort: a failed copy is logged, never fatal — the caller asked to
	// save, and the insurance copy must not become a new failure mode.
	if sweep && len(insts) > 0 && s.path != "" {
		placeholders := make([]string, len(insts))
		args := make([]any, len(insts))
		for i, inst := range insts {
			placeholders[i] = "?"
			args[i] = inst.ID
		}
		var dropCount int
		// #nosec G202 -- placeholders is a fixed sequence of "?" tokens generated
		// from len(insts); all values flow through args[], never the SQL string.
		countQuery := "SELECT COUNT(*) FROM instances WHERE id NOT IN (" + strings.Join(placeholders, ",") + ")"
		if err := s.db.QueryRow(countQuery, args...).Scan(&dropCount); err == nil && dropCount >= backupRowDropThreshold {
			if bErr := s.backupDBFile(); bErr != nil {
				slog.Warn("statedb: pre-sweep backup failed (continuing with save)",
					"path", s.path, "drop_count", dropCount, "err", bErr)
			}
		}
	}

	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	// A Devin session claim (ClaimDevinSessionBinding) that committed after
	// the pre-read above must survive this save: losing it lets another
	// instance claim the same conversation. Take the write lock first with a
	// write that changes nothing (a write as the first statement waits on
	// busy_timeout, unlike a read upgraded to a write), then read the live
	// devin bindings under it; no claim can commit until this save does.
	if _, err := tx.Exec(`UPDATE instances SET id = id WHERE 0`); err != nil {
		return err
	}
	liveDevin, err := liveDevinBindings(tx)
	if err != nil {
		return err
	}

	// Delete rows not in the new list (sweep callers only, see SaveInstances).
	// The upsert path (#1550) never deletes: rows it doesn't know about are
	// left alone, and an empty payload simply inserts nothing.
	if sweep {
		if len(insts) == 0 {
			// S1 guard: an empty payload would `DELETE FROM instances`, wiping the
			// whole table. If rows already exist this is almost certainly a bug in
			// the caller (a stray empty save), not an intentional clear — refuse it
			// rather than silently destroying the index. Intentional clears go
			// through ClearAllInstances. An empty payload on an already-empty table
			// is a benign no-op.
			var existing int
			if err := tx.QueryRow("SELECT COUNT(*) FROM instances").Scan(&existing); err != nil {
				return err
			}
			if existing > 0 {
				return ErrRefusingEmptySweep
			}
			// Already empty: nothing to delete, nothing to insert.
			return tx.Commit()
		}
		placeholders := make([]string, len(insts))
		args := make([]any, len(insts))
		for i, inst := range insts {
			placeholders[i] = "?"
			args[i] = inst.ID
		}
		// #nosec G202 -- placeholders is a fixed sequence of "?" tokens generated
		// from len(insts); all values flow through args[], never the SQL string.
		query := "DELETE FROM instances WHERE id NOT IN (" + strings.Join(placeholders, ",") + ")"
		if _, err := tx.Exec(query, args...); err != nil {
			return err
		}
		// The same sweep drops the instance-scoped recall rows (hints, tags,
		// links) of the deleted instances; otherwise they accumulate forever
		// in the one database chosen because it must not be wiped.
		if err := pruneOrphanedRecallRows(tx); err != nil {
			return err
		}
	}

	stmt, err := tx.Prepare(upsertInstanceSQL)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, inst := range insts {
		toolData := inst.ToolData
		if len(toolData) == 0 {
			toolData = json.RawMessage("{}")
		}
		if existing, ok := existingToolData[inst.ID]; ok {
			toolData = MergeToolDataExtras(existing, toolData)
		}
		toolData = keepLiveDevinBinding(inst.ID, inst.ToolData, toolData, liveDevin)
		isConductorInt := 0
		if inst.IsConductor {
			isConductorInt = 1
		}
		noTransitionNotifyInt := 0
		if inst.NoTransitionNotify {
			noTransitionNotifyInt = 1
		}
		titleLockedInt := 0
		if inst.TitleLocked {
			titleLockedInt = 1
		}
		autoName, autoNameDescription := mergeAutoNameFields(inst, existingAutoNames[inst.ID])
		autoNameInt := 0
		if autoName {
			autoNameInt = 1
		}
		if _, err := stmt.Exec(
			inst.ID, inst.Title, inst.ProjectPath, inst.GroupPath, inst.Order,
			inst.Command, inst.Wrapper, inst.Tool, inst.Status, inst.TmuxSession, inst.TmuxSocketName,
			inst.CreatedAt.Unix(), inst.LastAccessed.Unix(),
			inst.ParentSessionID, isConductorInt, noTransitionNotifyInt,
			inst.WorktreePath, inst.WorktreeRepo, inst.WorktreeBranch, inst.Account,
			archivedAtUnix(inst.ArchivedAt), string(toolData), titleLockedInt, autoNameInt, autoNameDescription, inst.Pin,
			inst.Status, inst.ID, inst.Status, inst.ID,
		); err != nil {
			return err
		}
	}

	return tx.Commit()
}

// ClearAllInstances is the explicit escape hatch for intentionally emptying the
// instances table. SaveInstances([]) refuses to wipe a populated table (S1
// data-loss safeguard, ErrRefusingEmptySweep); callers that truly mean to clear
// every row must call this method so the destructive intent is unambiguous and
// greppable. It is a no-op on an already-empty table.
func (s *StateDB) ClearAllInstances() error {
	return withBusyRetry(func() error {
		if _, err := s.db.Exec("DELETE FROM instances"); err != nil {
			return err
		}
		return pruneOrphanedRecallRows(s.db)
	})
}

// LoadInstances returns all instances ordered by sort_order.
func (s *StateDB) LoadInstances() ([]*InstanceRow, error) {
	return loadInstances(s.db.Query)
}

func loadInstances(query func(string, ...any) (*sql.Rows, error)) ([]*InstanceRow, error) {
	rows, err := query(`
		SELECT id, title, project_path, group_path, sort_order,
			command, wrapper, tool, status, tmux_session, tmux_socket_name,
			created_at, last_accessed,
			parent_session_id, is_conductor, no_transition_notify,
			worktree_path, worktree_repo, worktree_branch, account,
			archived_at, tool_data, title_locked, auto_name, auto_name_description, pin
		FROM instances ORDER BY sort_order
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []*InstanceRow
	for rows.Next() {
		r := &InstanceRow{}
		var createdUnix, accessedUnix, archivedUnix int64
		var toolDataStr string
		var isConductorInt, noTransitionNotifyInt, titleLockedInt, autoNameInt int
		if err := rows.Scan(
			&r.ID, &r.Title, &r.ProjectPath, &r.GroupPath, &r.Order,
			&r.Command, &r.Wrapper, &r.Tool, &r.Status, &r.TmuxSession, &r.TmuxSocketName,
			&createdUnix, &accessedUnix,
			&r.ParentSessionID, &isConductorInt, &noTransitionNotifyInt,
			&r.WorktreePath, &r.WorktreeRepo, &r.WorktreeBranch, &r.Account,
			&archivedUnix, &toolDataStr, &titleLockedInt, &autoNameInt, &r.AutoNameDescription, &r.Pin,
		); err != nil {
			return nil, err
		}
		r.CreatedAt = time.Unix(createdUnix, 0)
		if accessedUnix > 0 {
			r.LastAccessed = time.Unix(accessedUnix, 0)
		}
		if archivedUnix > 0 {
			r.ArchivedAt = time.Unix(archivedUnix, 0).UTC()
		}
		r.IsConductor = isConductorInt != 0
		r.NoTransitionNotify = noTransitionNotifyInt != 0
		r.TitleLocked = titleLockedInt != 0
		r.AutoName = autoNameInt != 0
		r.ToolData = json.RawMessage(toolDataStr)
		result = append(result, r)
	}
	return result, rows.Err()
}

// DeleteInstance removes an instance by ID.
//
// Wrapped in withBusyRetry because parallel `agent-deck rm` invocations
// (e.g. xargs -P 14) all contend on the same WAL writer slot. Without
// retry, transient SQLITE_BUSY silently drops the DELETE while the CLI
// still reports success — the silent-loss half of issue #909.
func (s *StateDB) DeleteInstance(id string) error {
	return withBusyRetry(func() error {
		if _, err := s.db.Exec("DELETE FROM instances WHERE id = ?", id); err != nil {
			return err
		}
		return pruneOrphanedRecallRows(s.db)
	})
}

// UpdateTitleIfUnlocked sets an instance's title (and clears auto_name, since
// a synced title replaces the auto-generated handle) with a single
// conditional UPDATE, atomic at the SQL level: the WHERE clause is evaluated
// by SQLite as part of the same statement, so there is no read-then-write gap
// a concurrent lock can land in. Returns applied=false (no error) when the
// row is already locked or doesn't exist — the caller made no change.
//
// This exists for writers that only intend to touch the title based on a
// possibly-stale decision — namely the hook-triggered Claude title sync
// (cmd/agent-deck/hook_name_sync.go), which loads a full instance snapshot in
// a separate process and used to save it back wholesale via UpsertInstances.
// If a user rename (which sets title_locked) landed between that process's
// load and its save, the stale wholesale save would silently revert the
// rename — the "session name keeps getting overwritten" bug. A general
// storage-layer guard against this is unsafe: an incoming "unlocked" payload
// is ambiguous between "stale snapshot" (reject) and "deliberate `session
// set-title-lock off`" (honor), and both look identical as row data. Only the
// write site itself can resolve that, by asking SQLite to apply the change
// solely if the row is STILL unlocked at the moment of the write.
func (s *StateDB) UpdateTitleIfUnlocked(id, title string) (applied bool, err error) {
	err = withBusyRetry(func() error {
		res, execErr := s.db.Exec(
			"UPDATE instances SET title = ?, auto_name = 0 WHERE id = ? AND title_locked = 0",
			title, id,
		)
		if execErr != nil {
			return execErr
		}
		n, raErr := res.RowsAffected()
		if raErr != nil {
			return raErr
		}
		applied = n > 0
		return nil
	})
	return applied, err
}

// InstanceExists returns true iff a row with the given id is present.
// Used by the rm path's post-commit verify (issue #909) to detect
// resurrection by a concurrent SaveInstances rewrite.
func (s *StateDB) InstanceExists(id string) (bool, error) {
	row := s.db.QueryRow("SELECT 1 FROM instances WHERE id = ? LIMIT 1", id)
	var one int
	err := row.Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// --- Group CRUD ---

const upsertGroupSQL = `
		INSERT INTO groups (path, name, expanded, sort_order, default_path, max_concurrent)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(path) DO UPDATE SET
			name = excluded.name,
			expanded = excluded.expanded,
			sort_order = excluded.sort_order,
			default_path = excluded.default_path,
			max_concurrent = excluded.max_concurrent
	`

// SaveGroups upserts the given groups in a single transaction. It is ADDITIVE:
// groups absent from the slice are left untouched, never deleted.
//
// This deliberately abandons the old replace-all (DELETE FROM groups + insert)
// because a save can run with an incomplete in-memory tree — a stale tree from
// another concurrent instance (allow_multiple), or the instances-only
// NewGroupTree fallback. Replace-all then wiped every group the saver didn't
// know about; populated groups self-healed from their sessions on reload, but
// empty (session-less) groups were lost forever. With upsert, a partial save can
// only add/update; intentional removal must go through DeleteGroupSubtree.
func (s *StateDB) SaveGroups(groups []*GroupRow) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	stmt, err := tx.Prepare(upsertGroupSQL)
	if err != nil {
		return err
	}
	defer stmt.Close()

	for _, g := range groups {
		expanded := 0
		if g.Expanded {
			expanded = 1
		}
		if _, err := stmt.Exec(g.Path, g.Name, expanded, g.Order, g.DefaultPath, g.MaxConcurrent); err != nil {
			return err
		}
	}

	return tx.Commit()
}

// LoadGroups returns all groups ordered by sort_order.
func (s *StateDB) LoadGroups() ([]*GroupRow, error) {
	return loadGroups(s.db.Query)
}

func loadGroups(query func(string, ...any) (*sql.Rows, error)) ([]*GroupRow, error) {
	rows, err := query(`
		SELECT path, name, expanded, sort_order, default_path, max_concurrent
		FROM groups ORDER BY sort_order
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []*GroupRow
	for rows.Next() {
		g := &GroupRow{}
		var expanded int
		if err := rows.Scan(&g.Path, &g.Name, &expanded, &g.Order, &g.DefaultPath, &g.MaxConcurrent); err != nil {
			return nil, err
		}
		g.Expanded = expanded != 0
		result = append(result, g)
	}
	return result, rows.Err()
}

// DeleteGroup removes a group by path.
func (s *StateDB) DeleteGroup(path string) error {
	_, err := s.db.Exec("DELETE FROM groups WHERE path = ?", path)
	return err
}

// DeleteGroupSubtree removes a group and all of its descendants by path.
// Because SaveGroups is additive (upsert, never prune), intentional group
// removal — delete, rename, move — MUST go through this explicit delete, or the
// old path rows would linger and resurrect on the next reload.
//
// The LIKE pattern matches only true descendants (path + "/"), so a prefix
// look-alike such as "parental" survives a delete of "parent".
func (s *StateDB) DeleteGroupSubtree(path string) error {
	_, err := s.db.Exec(
		"DELETE FROM groups WHERE path = ? OR path LIKE ? || '/%'",
		path, path,
	)
	return err
}

// --- Status + Acknowledgment ---

// WriteStatus updates the status and tool for an instance.
//
// Wrapped in withBusyRetry: the transition daemon (#755 family) calls this
// under contention with other writers (heartbeat, status poller, hook
// handler). Without retry, transient SQLITE_BUSY drops the user-visible
// status update and the TUI shows stale state.
func (s *StateDB) WriteStatus(id, status, tool string) error {
	observe := loadStatusChangeObserver()
	if observe == nil {
		// Only read the prior value when someone listens: the write path
		// stays one statement for every caller otherwise. Guard against
		// no-op rewrites so unchanged rows dirty zero WAL pages (#3414).
		return withBusyRetry(func() error {
			_, err := s.db.Exec(writeStatusSQL+writeStatusChangeGuard, status, tool, status, status, id, status, tool, status)
			return err
		})
	}
	var from, tmuxName string
	var changed bool
	err := withBusyRetry(func() error {
		from, tmuxName = "", ""
		_ = s.db.QueryRow(`SELECT status, tmux_session FROM instances WHERE id = ?`, id).Scan(&from, &tmuxName)
		if afterStatusRead != nil {
			afterStatusRead()
		}
		// The edge is claimed by the write that changes the row: when the
		// TUI and the notify daemon both write the same transition, only
		// one UPDATE matches status IS NOT ?, so only one publishes.
		res, err := s.db.Exec(writeStatusSQL+` AND status IS NOT ?`, status, tool, status, status, id, status)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		changed = n > 0 && from != status
		if n == 0 {
			// Same status: only write when tool changed or running needs to
			// clear an existing acknowledged stamp (skip pure no-op writes).
			_, err = s.db.Exec(writeStatusSQL+writeStatusChangeGuard, status, tool, status, status, id, status, tool, status)
		}
		return err
	})
	if err == nil && changed {
		observe(StatusChange{DBPath: s.path, ID: id, TmuxSession: tmuxName, From: from, To: status, Tool: tool, At: time.Now()})
	}
	return err
}

// WriteStatusIfCurrent applies a sampled verdict only while the stored status
// still matches the value observed before sampling. A concurrent deliberate
// stop must not be overwritten by an older daemon probe.
func (s *StateDB) WriteStatusIfCurrent(id, expected, status, tool string) (bool, error) {
	observe := loadStatusChangeObserver()
	var tmuxName string
	var applied bool
	err := withBusyRetry(func() error {
		applied = false
		if observe != nil {
			_ = s.db.QueryRow(`SELECT tmux_session FROM instances WHERE id = ?`, id).Scan(&tmuxName)
		}
		res, err := s.db.Exec(writeStatusSQL+` AND status = ?`, status, tool, status, status, id, expected)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		applied = n > 0
		return err
	})
	if err == nil && applied && expected != status && observe != nil {
		observe(StatusChange{DBPath: s.path, ID: id, TmuxSession: tmuxName, From: expected, To: status, Tool: tool, At: time.Now()})
	}
	return applied, err
}

// afterStatusRead is a test seam between WriteStatus's read of the prior
// status and its update, where a second writer can interleave.
var afterStatusRead func()

// A running write clears the seen mark and its visit time together, so an
// unacked row never keeps an old acknowledged_at that an older binary's later
// ack (which does not stamp the time) would revive past the Migrate backfill.
const writeStatusSQL = `UPDATE instances
	 SET status = ?, tool = ?,
	     acknowledged = CASE WHEN ? = 'running' THEN 0 ELSE acknowledged END,
	     acknowledged_at = CASE WHEN ? = 'running' THEN 0 ELSE acknowledged_at END
	 WHERE id = ?`

// writeStatusChangeGuard skips the UPDATE when status, tool, and (for running)
// acknowledged/acknowledged_at already hold the target values, avoiding no-op
// WAL frames and fsyncs (#3414).
const writeStatusChangeGuard = ` AND (status IS NOT ? OR tool IS NOT ? OR (? = 'running' AND (acknowledged <> 0 OR acknowledged_at <> 0)))`

// StatusChange is one status row transition written through WriteStatus.
type StatusChange struct {
	DBPath      string
	ID          string
	TmuxSession string
	From        string
	To          string
	Tool        string
	At          time.Time
}

var statusChangeObserver atomic.Pointer[func(StatusChange)]

// SetStatusChangeObserver registers the single process-wide listener for
// status transitions (the event bus tap). nil removes it. The observer runs
// on the writer's goroutine after the write committed and must not block.
func SetStatusChangeObserver(fn func(StatusChange)) {
	if fn == nil {
		statusChangeObserver.Store(nil)
		return
	}
	statusChangeObserver.Store(&fn)
}

func loadStatusChangeObserver() func(StatusChange) {
	if p := statusChangeObserver.Load(); p != nil {
		return *p
	}
	return nil
}

// WriteAutoNameDescription persists the latest Claude task description for an
// auto-named session into the auto_name_description column without a whole-row
// INSERT OR REPLACE. The background status loop captures the live pane title on
// its own cadence; none of those ticks run a full Save, so without this targeted
// write the description would only reach disk on the next user-triggered save —
// and an app exit before then would lose the name on reopen (the bug this fixes).
//
// Wrapped in withBusyRetry for the same reason as WriteStatus: SQLite serializes
// writers, so under contention a transient SQLITE_BUSY would otherwise silently
// drop the update.
func (s *StateDB) WriteAutoNameDescription(id, description string) error {
	return withBusyRetry(func() error {
		_, err := s.db.Exec(
			`UPDATE instances SET auto_name_description = ? WHERE id = ? AND auto_name_description IS NOT ?`,
			description, id, description,
		)
		return err
	})
}

// WriteLastSentAt persists the "we talked to it" clock (Unix seconds) for a
// session into the last_sent_at column with a targeted single-column UPDATE —
// never a whole-row INSERT OR REPLACE and never SaveInstances. The keysender
// stamps this on every delivered injection; the self-heal predicate reads it to
// measure the idle_at_empty_prompt dwell (#1457-followup, self-heal Stage 1).
//
// Like WriteAutoNameDescription this touches ONLY its own column, so a concurrent
// writer's edits to any other field of the same row are preserved (no data-loss
// surface), and it is wrapped in withBusyRetry for the same SQLITE_BUSY reason.
func (s *StateDB) WriteLastSentAt(id string, unixSeconds int64) error {
	return withBusyRetry(func() error {
		_, err := s.db.Exec(
			`UPDATE instances SET last_sent_at = ? WHERE id = ?`,
			unixSeconds, id,
		)
		return err
	})
}

// ReadLastSentAt returns the last_sent_at clock (Unix seconds, 0 if never sent)
// for a session. Read-only; used by the self-heal detection pass.
func (s *StateDB) ReadLastSentAt(id string) (int64, error) {
	var ts int64
	err := s.db.QueryRow(`SELECT last_sent_at FROM instances WHERE id = ?`, id).Scan(&ts)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return ts, err
}

// InstanceStatusUpdate is one targeted status mutation for
// PersistInstanceStatusesTx: set instances.status = Status WHERE id = ID.
// No other column is touched, so a concurrent writer's edits to any other
// field of the same row are preserved.
type InstanceStatusUpdate struct {
	ID     string
	Status string
}

// PersistInstanceStatusesTx applies a batch of targeted status updates inside a
// SINGLE transaction. It is the persistence primitive for `session revive`.
//
// Why a dedicated primitive (two independent guarantees):
//
//  1. ATOMICITY / no partial write. All rows commit together or none do. A
//     mid-loop failure on `revive --all` rolls the whole batch back instead of
//     leaving the table half-healed (some rows StatusRunning, some still
//     StatusError). Per-row INSERT-OR-REPLACE outside a tx could not promise
//     this.
//
//  2. NO clobber of concurrent edits. Each row is written with a TARGETED
//     `UPDATE instances SET status = ? WHERE id = ?` — only the single column
//     revive owns (see Reviver.defaultReviveAction, which mutates nothing but
//     Instance.Status). It deliberately does NOT use INSERT OR REPLACE of the
//     whole row: a full-row write would overwrite every other column from
//     revive's stale in-memory snapshot, clobbering any field (title, group,
//     tool_data, last_accessed, …) a concurrent process edited between
//     revive's load and its save. Mirrors WriteStatus / WriteClaudeSessionBinding,
//     which target single columns for exactly this reason.
//
// There is NO DELETE sweep here — a row absent from `updates` is left entirely
// untouched, so revive can never drop a session a concurrent `add` inserted
// after revive loaded its snapshot (the lost-update race this fixes). Rows
// whose id no longer exists (removed concurrently) simply match zero rows; the
// UPDATE is a benign no-op, never a resurrection.
//
// The acknowledged-reset mirrors WriteStatus: flipping a row to "running"
// clears its acknowledged flag so the TUI re-surfaces the freshly-revived
// session. Wrapped in withBusyRetry because the whole batch is idempotent
// (targeted UPDATEs to fixed ids), matching SaveInstances' retry rationale.
func (s *StateDB) PersistInstanceStatusesTx(updates []InstanceStatusUpdate) error {
	if len(updates) == 0 {
		return nil
	}
	return withBusyRetry(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()

		stmt, err := tx.Prepare(
			`UPDATE instances
			   SET status = ?,
			       acknowledged = CASE WHEN ? = 'running' THEN 0 ELSE acknowledged END,
			       acknowledged_at = CASE WHEN ? = 'running' THEN 0 ELSE acknowledged_at END
			 WHERE id = ?`,
		)
		if err != nil {
			return err
		}
		defer stmt.Close()

		for _, u := range updates {
			if _, err := stmt.Exec(u.Status, u.Status, u.Status, u.ID); err != nil {
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		_ = s.Touch()
		return nil
	})
}

// WriteClaudeSessionBinding atomically updates claude_session_id and
// claude_detected_at inside the tool_data JSON column for the given
// instance. Used by the hook-rebind path (UpdateHookStatus →
// bindClaudeSessionFromHook) to persist the new session ID without a
// whole-row INSERT OR REPLACE — which would clobber any concurrent
// writes to other tool_data fields by writers holding a stale snapshot
// of the instance.
//
// PERSIST-12 (see instance.go:bindClaudeSessionFromHook doc comment)
// originally deferred this to an external "save cycle", but none of the
// three UpdateHookStatus callers (TUI tick, web refresh, CLI status
// refresh) actually call Save after rebind. Without this targeted
// write, tool_data.claude_session_id stays pinned at the pre-/clear
// UUID indefinitely for any DB-direct consumer (claudopticon, etc.) —
// and the lifecycle log accumulates fresh "rebind" entries forever
// because concurrent processes keep reloading the stale row from disk
// and clobbering the in-memory mutation.
//
// Wrapped in withBusyRetry: SQLite serializes writers through a single
// write lock, so under contention with WriteStatus / SaveInstance /
// heartbeat writers a transient SQLITE_BUSY would otherwise drop this
// update — matching the WriteStatus rationale above.
//
// Recall phase 1: the same call also records the mapping in session_links
// (authoritative), because this is one of the two places that already know
// it. The other is the hook confirmation of an id agent-deck minted itself
// (Instance.confirmClaudeSessionLink, via UpsertSessionLink); the adoption
// arbitration retracts a rejected candidate via RetractSessionLink.
func (s *StateDB) WriteClaudeSessionBinding(id, sessionID string, detectedAt time.Time) error {
	return s.writeHarnessSessionBinding(id, sessionID, "claude", detectedAt)
}

// writeHarnessSessionBinding is the shared body of the Claude, Codex and
// Gemini binding writers: one json_set on tool_data plus the session_links
// row, in one transaction so a link never exists without its binding.
func (s *StateDB) writeHarnessSessionBinding(id, sessionID, harness string, detectedAt time.Time) error {
	return withBusyRetry(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		// A clear writes 0, not time.Time{}.Unix(): the -62135596800 sentinel
		// is rejected by the save-path merge as a stale concurrent write.
		detectedUnix := detectedAt.Unix()
		if sessionID == "" {
			detectedUnix = 0
		} else if detectedAt.IsZero() {
			detectedAt = time.Now()
			detectedUnix = detectedAt.Unix()
		}
		idPath := "$." + harness + "_session_id"
		detectedPath := "$." + harness + "_detected_at"
		if _, err := tx.Exec(
			`UPDATE instances
			   SET tool_data = json_set(
			         COALESCE(tool_data, '{}'),
			         ?, ?,
			         ?, ?)
			 WHERE id = ?
			   AND (NOT json_valid(COALESCE(tool_data, '{}'))
			        OR json_extract(COALESCE(tool_data, '{}'), ?) IS NOT ?
			        OR json_extract(COALESCE(tool_data, '{}'), ?) IS NOT ?)`,
			idPath, sessionID,
			detectedPath, detectedUnix,
			id,
			idPath, sessionID,
			detectedPath, detectedUnix,
		); err != nil {
			return err
		}
		if err := writeBindingLink(tx, id, harness, sessionID, detectedAt); err != nil {
			return err
		}
		return tx.Commit()
	})
}

func writeBindingLink(tx *sql.Tx, id, harness, sessionID string, detectedAt time.Time) error {
	if sessionID != "" {
		return upsertSessionLink(tx, id, harness, sessionID, "", true, detectedAt)
	}
	_, err := tx.Exec(
		`UPDATE session_links SET authoritative = 0 WHERE session_id = ? AND harness = ? AND authoritative <> 0`,
		id, harness)
	return err
}

// WriteCodexSessionBinding is the Codex counterpart of
// WriteClaudeSessionBinding: it atomically rewrites $.codex_session_id
// and $.codex_detected_at inside the tool_data JSON column without
// touching any unrelated keys. See WriteClaudeSessionBinding for the
// full rationale (PERSIST-12, json_set vs. tool_data = ?, withBusyRetry).
// This sibling exists because the Codex rebind path in
// bindCodexSessionFromHook has the same in-memory-only mutation shape
// that the Claude fix in #1140 addressed — tracked as #1139.
func (s *StateDB) WriteCodexSessionBinding(id, sessionID string, detectedAt time.Time) error {
	return s.writeHarnessSessionBinding(id, sessionID, "codex", detectedAt)
}

// WriteGeminiSessionBinding is the Gemini counterpart of
// WriteClaudeSessionBinding. See that function's doc comment for the
// PERSIST-12 / json_set / withBusyRetry rationale; the Gemini rebind
// path in bindGeminiSessionFromHook had the same persistence gap
// (#1139).
func (s *StateDB) WriteGeminiSessionBinding(id, sessionID string, detectedAt time.Time) error {
	return s.writeHarnessSessionBinding(id, sessionID, "gemini", detectedAt)
}

// WriteHermesSessionBinding records the Hermes session id an entry's own hook
// events reported (issue #2582), so restart resumes that id rather than the
// newest conversation in a shared workspace. Empty sessionID clears it.
func (s *StateDB) WriteHermesSessionBinding(id, sessionID string, detectedAt time.Time) error {
	return s.writeHarnessSessionBinding(id, sessionID, "hermes", detectedAt)
}

// WriteKimiSessionBinding records the native id from this instance's SessionStart hook.
func (s *StateDB) WriteKimiSessionBinding(id, sessionID string, detectedAt time.Time) error {
	return s.writeHarnessSessionBinding(id, sessionID, "kimi", detectedAt)
}

// WriteAntigravitySessionBinding records the Antigravity CLI conversation id
// for an instance inside tool_data and session_links without overwriting
// unrelated keys. Empty sessionID clears the stored binding.
func (s *StateDB) WriteAntigravitySessionBinding(id, sessionID string, detectedAt time.Time) error {
	return s.WriteAntigravityBindingEdit(id, sessionID, detectedAt, uuid.NewString())
}

// WriteAntigravityBindingEdit invalidates pending claims even when the new
// value repeats a prior one. A clear must also disable automatic discovery
// until the next launch, in the same transaction as the binding and link.
func (s *StateDB) WriteAntigravityBindingEdit(id, sessionID string, detectedAt time.Time, revision string) error {
	var at int64
	if sessionID != "" {
		if detectedAt.IsZero() {
			detectedAt = time.Now()
		}
		at = detectedAt.Unix()
	}
	return withBusyRetry(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.Exec(
			`UPDATE instances SET tool_data = json_set(
			    CASE WHEN ? = '' THEN json_set(COALESCE(tool_data, '{}'), '$.antigravity_spawn_known_ids', json('["*"]'))
			         ELSE json_remove(COALESCE(tool_data, '{}'), '$.antigravity_spawn_known_ids') END,
			    '$.antigravity_session_id', ?, '$.antigravity_detected_at', ?, '$.antigravity_binding_revision', ?)
			  WHERE id = ?`, sessionID, sessionID, at, revision, id); err != nil {
			return err
		}
		if err := writeBindingLink(tx, id, "antigravity", sessionID, detectedAt); err != nil {
			return err
		}
		return tx.Commit()
	})
}

// RecordAntigravityLaunch publishes a new revision and its snapshot together.
// A stale launcher cannot replace a newer launch or an intervening edit.
// New instances without a row include both values in their first save.
// A remote or sandboxed launch has no local snapshot. A null merge patch
// removes the old list while still permitting a trusted tmux environment ID.
func (s *StateDB) RecordAntigravityLaunch(id, previous, revision string, snapshot json.RawMessage) error {
	return withBusyRetry(func() error {
		_, err := s.db.Exec(
			`UPDATE instances SET tool_data = json_patch(COALESCE(tool_data, '{}'), json_object(
			    'antigravity_binding_revision', ?, 'antigravity_spawn_known_ids', json(NULLIF(?, ''))))
			  WHERE id = ? AND tool = 'antigravity'
			    AND COALESCE(json_extract(tool_data, '$.antigravity_session_id'), '') = ''
			    AND COALESCE(json_extract(tool_data, '$.antigravity_binding_revision'), '') = ?`,
			revision, string(snapshot), id, previous)
		return err
	})
}

// AntigravityBindingClaim keeps the proposed ID together with the launch
// state that justified it. Retries must compare the original observations.
type AntigravityBindingClaim struct {
	ConversationID   string
	Command, Wrapper string
	Revision         string
	Snapshot         json.RawMessage
	ExplicitLaunch   bool
}

// ClaimAntigravitySessionBinding consumes the observed snapshot and writes
// the authoritative link in one transaction. An explicit launch may select
// an old conversation. Discovery must also prove novelty and recheck local
// ownership under the write lock, after the cross-profile scan.
func (s *StateDB) ClaimAntigravitySessionBinding(id string, claim AntigravityBindingClaim, detectedAt time.Time) (bool, error) {
	var expected any
	if claim.Snapshot != nil {
		expected = string(claim.Snapshot)
	}
	sessionID := claim.ConversationID
	var claimed bool
	err := withBusyRetry(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		res, err := tx.Exec(
			`UPDATE instances
			    SET tool_data = json_set(json_remove(COALESCE(tool_data, '{}'), '$.antigravity_spawn_known_ids'),
			          '$.antigravity_session_id', ?, '$.antigravity_detected_at', ?)
			  WHERE id = ? AND tool = 'antigravity' AND command = ? AND wrapper = ?
			    AND COALESCE(json_extract(tool_data, '$.antigravity_session_id'), '') = ''
			    AND COALESCE(json_extract(tool_data, '$.antigravity_binding_revision'), '') = ?
			    AND json_extract(tool_data, '$.antigravity_spawn_known_ids') IS json(?)
			    AND (? OR (
			        NOT EXISTS (SELECT 1 FROM json_each(tool_data, '$.antigravity_spawn_known_ids')
			                     WHERE value IN ('*', ?))
			        AND NOT EXISTS (SELECT 1 FROM instances AS other
			                         WHERE other.id <> instances.id AND other.tool = 'antigravity'
			                           AND json_extract(other.tool_data, '$.antigravity_session_id') = ?)
			    ))`,
			sessionID, detectedAt.Unix(), id, claim.Command, claim.Wrapper, claim.Revision, expected,
			claim.ExplicitLaunch, sessionID, sessionID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		claimed = n == 1
		if claimed {
			if err := upsertSessionLink(tx, id, "antigravity", sessionID, "", true, detectedAt); err != nil {
				return err
			}
		}
		return tx.Commit()
	})
	return claimed && err == nil, err
}

// WriteDevinSessionBinding records the Devin session id captured from
// devin's own sessions.db after spawn, so restart resumes that id rather
// than the newest conversation in a shared working directory. Empty
// sessionID writes an explicit empty string, which MergeToolDataExtras
// honors as an intentional clear.
func (s *StateDB) WriteDevinSessionBinding(id, sessionID string, detectedAt time.Time) error {
	return s.writeHarnessSessionBinding(id, sessionID, "devin", detectedAt)
}

// ClaimDevinSessionBinding records sessionID as instance id's Devin session
// unless another instance already holds it, deciding in one conditional
// UPDATE so two instances, or two processes sharing this store, cannot both
// claim one conversation. claimed is false when another instance holds it.
// An instance with no row yet cannot hold a durable claim, so it does not
// claim: the caller publishes nothing and retries once the row is saved.
func (s *StateDB) ClaimDevinSessionBinding(id, sessionID string, detectedAt time.Time) (claimed bool, err error) {
	err = withBusyRetry(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		res, err := tx.Exec(
			`UPDATE instances
			   SET tool_data = json_set(COALESCE(tool_data, '{}'),
			         '$.devin_session_id', ?, '$.devin_detected_at', ?)
			 WHERE id = ? AND NOT EXISTS (
			   SELECT 1 FROM instances o WHERE o.id != ?
			      AND (CASE WHEN json_valid(o.tool_data) THEN json_extract(o.tool_data, '$.devin_session_id') END) = ?)`,
			sessionID, detectedAt.Unix(), id, id, sessionID,
		)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			// Held by another instance, or this instance has no row yet.
			claimed = false
			return tx.Commit()
		}
		if err := upsertSessionLink(tx, id, "devin", sessionID, "", true, detectedAt); err != nil {
			return err
		}
		claimed = true
		return tx.Commit()
	})
	return claimed, err
}

// saveAfterPreRead runs in saveInstancesOnce between its pre-read and its
// write transaction. Tests commit a concurrent claim there.
var saveAfterPreRead = func() {}

// liveDevinBindings reads every stored devin binding (session id and
// detected-at, as JSON) inside tx.
func liveDevinBindings(tx *sql.Tx) (map[string][2]json.RawMessage, error) {
	rows, err := tx.Query(`SELECT id, json_quote(sid), json_quote(at) FROM (
		SELECT id,
		       CASE WHEN json_valid(tool_data) THEN json_extract(tool_data, '$.devin_session_id') END AS sid,
		       CASE WHEN json_valid(tool_data) THEN json_extract(tool_data, '$.devin_detected_at') END AS at
		  FROM instances
	) WHERE sid IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	live := map[string][2]json.RawMessage{}
	for rows.Next() {
		var id, sid, at string
		if err := rows.Scan(&id, &sid, &at); err != nil {
			return nil, err
		}
		live[id] = [2]json.RawMessage{json.RawMessage(sid), json.RawMessage(at)}
	}
	return live, rows.Err()
}

// keepLiveDevinBinding settles devin_session_id for one saved row against
// the live bindings read under the save's write lock. A caller value is kept
// unless another row holds that id now: a stale in-memory snapshot must not
// write back an id this instance released and another one claimed. Without
// a usable caller value the row keeps its own live binding, fresher than the
// pre-read the extras merge used, or none.
func keepLiveDevinBinding(id string, callerToolData, toolData json.RawMessage, live map[string][2]json.RawMessage) json.RawMessage {
	var caller map[string]json.RawMessage
	_ = json.Unmarshal(callerToolData, &caller)
	if v, set := caller["devin_session_id"]; set && !devinIDHeldElsewhere(id, v, live) {
		return toolData
	}
	own, hasOwn := live[id]
	if !hasOwn {
		if _, set := caller["devin_session_id"]; !set {
			return toolData
		}
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(toolData, &m); err != nil {
		return toolData
	}
	if m == nil {
		m = map[string]json.RawMessage{}
	}
	delete(m, "devin_session_id")
	delete(m, "devin_detected_at")
	if hasOwn {
		m["devin_session_id"] = own[0]
		if string(own[1]) != "null" {
			m["devin_detected_at"] = own[1]
		}
	}
	out, err := json.Marshal(m)
	if err != nil {
		return toolData
	}
	return out
}

// devinIDHeldElsewhere reports whether the JSON string raw names a non-empty
// devin id that a row other than id holds in live.
func devinIDHeldElsewhere(id string, raw json.RawMessage, live map[string][2]json.RawMessage) bool {
	var want string
	if json.Unmarshal(raw, &want) != nil || want == "" {
		return false
	}
	for other, b := range live {
		var sid string
		if other != id && json.Unmarshal(b[0], &sid) == nil && sid == want {
			return true
		}
	}
	return false
}

// DevinPeers reads, in one query, what Devin's fallback discovery needs to
// know about the instances other than exceptID: the session ids they hold,
// and the project paths of the unarchived devin instances that hold none,
// whatever their status. With more than one unbound instance in a folder, a
// row in it cannot be attributed by time alone. The caller compares the
// paths, resolving symlinks, since one folder can be spelled more than one
// way.
func (s *StateDB) DevinPeers(exceptID string) (bound map[string]bool, unboundPaths []string, err error) {
	rows, err := s.db.Query(`SELECT tool, project_path, archived_at,
		COALESCE(CASE WHEN json_valid(tool_data) THEN json_extract(tool_data, '$.devin_session_id') END, '')
		FROM instances WHERE id != ?`, exceptID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	bound = map[string]bool{}
	for rows.Next() {
		var tool, path, sid string
		var archivedAt int64
		if err := rows.Scan(&tool, &path, &archivedAt, &sid); err != nil {
			return nil, nil, err
		}
		switch {
		case sid != "":
			bound[sid] = true
		case tool == "devin" && archivedAt == 0:
			unboundPaths = append(unboundPaths, path)
		}
	}
	return bound, unboundPaths, rows.Err()
}

// DevinSessionIDsBoundElsewhere returns the Devin session ids that instances
// other than exceptID have recorded (tool_data devin_session_id), in one
// query. Devin session discovery skips them, so two devin sessions sharing a
// working directory cannot take each other's conversation.
func (s *StateDB) DevinSessionIDsBoundElsewhere(exceptID string) (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT sid FROM (
		SELECT CASE WHEN json_valid(tool_data) THEN json_extract(tool_data, '$.devin_session_id') END AS sid
		  FROM instances WHERE id != ?
	) WHERE sid IS NOT NULL AND sid != ''`, exceptID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	bound := map[string]bool{}
	for rows.Next() {
		var sid string
		if err := rows.Scan(&sid); err != nil {
			return nil, err
		}
		bound[sid] = true
	}
	return bound, rows.Err()
}

// WriteGenericSessionBinding persists a custom-tool conversation id
// (tools configured via [tools.*] with resume_flag) into tool_data.
// Mirrors WriteClaudeSessionBinding's json_set / withBusyRetry shape so a
// live-env capture or `session set tool-session-id` survives reboot when
// tmux is gone. Empty sessionID clears the keys.
//
// tool and location are the scope the id was captured under, written in the
// SAME json_set as the id itself. They are not a separate write on purpose: an
// id that reached disk while its scope did not would be resumed under the
// wrong tool or on the wrong host, which is the failure the scope exists to
// prevent (see internal/session/generic_session_scope.go).
//
// Recall phase 1: the same write records (id, tool, sessionID) in
// session_links as the authoritative link, and a clear demotes the
// instance's links, in the same transaction as the tool_data write.
func (s *StateDB) WriteGenericSessionBinding(id, sessionID, tool, command, location string, detectedAt time.Time) error {
	return withBusyRetry(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		if sessionID == "" {
			if _, err := tx.Exec(
				`UPDATE instances
				   SET tool_data = json_remove(
				         COALESCE(tool_data, '{}'),
				         '$.generic_session_id',
				         '$.generic_detected_at',
				         '$.generic_session_tool',
				         '$.generic_session_command',
				         '$.generic_session_location')
				 WHERE id = ?`,
				id,
			); err != nil {
				return err
			}
			if err := demoteSessionLinks(tx, id); err != nil {
				return err
			}
			return tx.Commit()
		}
		if detectedAt.IsZero() {
			detectedAt = time.Now()
		}
		if _, err := tx.Exec(
			`UPDATE instances
			   SET tool_data = json_set(
			         COALESCE(tool_data, '{}'),
			         '$.generic_session_id', ?,
			         '$.generic_detected_at', ?,
			         '$.generic_session_tool', ?,
			         '$.generic_session_command', ?,
			         '$.generic_session_location', ?)
			 WHERE id = ?`,
			sessionID, detectedAt.Unix(), tool, command, location, id,
		); err != nil {
			return err
		}
		harness := tool
		if harness == "" {
			harness = "generic"
		}
		if err := upsertSessionLink(tx, id, harness, sessionID, "", true, detectedAt); err != nil {
			return err
		}
		return tx.Commit()
	})
}

// WriteLastActivityAt atomically rewrites tool_data.last_activity_at
// (issue #1846's durable activity record) without touching any unrelated
// keys — same json_set/withBusyRetry shape as WriteClaudeSessionBinding,
// and for the same reason: the observing process (TUI hook watcher,
// attach-return) has no save cycle it can rely on to flush the in-memory
// value before the evidence behind it is gone.
func (s *StateDB) WriteLastActivityAt(id string, at time.Time) error {
	unixAt := at.Unix()
	return withBusyRetry(func() error {
		_, err := s.db.Exec(
			`UPDATE instances
			   SET tool_data = json_set(
			         COALESCE(tool_data, '{}'),
			         '$.last_activity_at', ?)
			 WHERE id = ?
			   AND COALESCE(CASE WHEN json_valid(tool_data) THEN json_extract(tool_data, '$.last_activity_at') END, 0) <> ?`,
			unixAt, id, unixAt,
		)
		return err
	})
}

// WriteLastAccessed atomically updates the last_accessed column for one
// instance. MarkAccessed (#1846) uses this so each attach/detach is durable
// on its own instead of waiting for a full saveInstances that may never run
// before the TUI exits.
func (s *StateDB) WriteLastAccessed(id string, at time.Time) error {
	unixAt := at.Unix()
	return withBusyRetry(func() error {
		_, err := s.db.Exec(
			`UPDATE instances SET last_accessed = ? WHERE id = ? AND last_accessed <> ?`,
			unixAt, id, unixAt,
		)
		return err
	})
}

// ReadAllStatuses returns status + acknowledged flag (+ the hook_lag extra)
// for every instance. json_extract raises "malformed JSON" for a tool_data
// value that is not JSON (an empty string, a partial write), which would
// abort the whole query and silently blank every session's shared status;
// the json_valid guard turns such a row into a NULL hook_lag instead.
func (s *StateDB) ReadAllStatuses() (map[string]StatusRow, error) {
	return readAllStatuses(s.db.Query)
}

// readAllStatuses runs the ReadAllStatuses query through query, so a registry
// load can read it inside the same read transaction as the rows (#3425 N1).
func readAllStatuses(query func(string, ...any) (*sql.Rows, error)) (map[string]StatusRow, error) {
	rows, err := query(`SELECT id, status, tool, acknowledged, acknowledged_at,
		CASE WHEN json_valid(tool_data) THEN json_extract(tool_data, '$.hook_lag') ELSE NULL END
		FROM instances`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make(map[string]StatusRow)
	for rows.Next() {
		var id string
		var sr StatusRow
		var ack int
		var ackAt int64
		var hookLag sql.NullString
		if err := rows.Scan(&id, &sr.Status, &sr.Tool, &ack, &ackAt, &hookLag); err != nil {
			return nil, err
		}
		sr.Acknowledged = ack != 0
		if sr.Acknowledged && ackAt > 0 {
			sr.AcknowledgedAt = time.UnixMilli(ackAt)
		}
		if hookLag.Valid && hookLag.String != "" {
			sr.HookLag = json.RawMessage(hookLag.String)
		}
		result[id] = sr
	}
	return result, rows.Err()
}

// WriteToolDataExtra atomically sets one tool_data extras-zone key to the
// given JSON value (a targeted UPDATE like WriteLastActivityAt, so a read
// path can publish a small observation without a full row save).
func (s *StateDB) WriteToolDataExtra(id, key string, value json.RawMessage) error {
	return withBusyRetry(func() error {
		_, err := s.db.Exec(
			`UPDATE instances
			   SET tool_data = json_set(COALESCE(tool_data, '{}'), '$.' || ?, json(?))
			 WHERE id = ?`,
			key, string(value), id,
		)
		return err
	})
}

// touchWithRetry stamps metadata.last_modified, retrying on SQLITE_BUSY.
//
// Every targeted writer that stamps its own signal must retry the stamp as hard
// as it retried the write, or a concurrent writer leaves the row changed but
// the change unannounced. Touch goes through touchStamp, which already retries
// its transaction (withBusyRetry), so this is Touch itself.
func (s *StateDB) touchWithRetry() error {
	return s.Touch()
}

// SetAcknowledged sets or clears the acknowledged flag for an instance.
func (s *StateDB) SetAcknowledged(id string, ack bool) error {
	_, err := s.SetAcknowledgedStamped(id, ack)
	return err
}

// SetAcknowledgedStamped is SetAcknowledged for a caller that is also a reader
// of this database: it returns the WriteStamps identifying the last_modified
// bump this write produced.
//
// The TUI decides whether to save by comparing last_modified against the value
// it captured when it last loaded. This write moves last_modified, so a TUI
// that cannot recognise its own bump reads it as another process's change and
// abandons the save that would have persisted the status change accompanying
// it — then reloads, which rebuilds the session's acknowledged state from the
// STALE stored status. Same self-inflicted false positive WriteRestartOutcome's
// stamps exist to prevent (#1868).
func (s *StateDB) SetAcknowledgedStamped(id string, ack bool) (WriteStamps, error) {
	v, at := 0, int64(0)
	if ack {
		v, at = 1, time.Now().UnixMilli()
	}
	if err := withBusyRetry(func() error {
		_, err := s.db.Exec("UPDATE instances SET acknowledged = ?, acknowledged_at = ? WHERE id = ?", v, at, id)
		return err
	}); err != nil {
		return WriteStamps{}, err
	}
	return s.touchStamp()
}

// SetAcknowledgedAt marks id seen as of at: the moment its owner was shown
// it, which can be a little before this write (a web visit, #3472). A Stop
// received after at stays unseen (session.HookPredatesVisit), so a turn that
// ends between the check and this write is not swallowed. It writes the same
// columns as SetAcknowledged, but only on a row that is not running or
// starting: a session a writer has put back to work since it was shown is
// not marked (the loader would ignore the mark there anyway). It reports
// whether it marked the row; false for a missing or active one.
func (s *StateDB) SetAcknowledgedAt(id string, at time.Time) (bool, error) {
	if at.IsZero() {
		return false, fmt.Errorf("acknowledging %s: visit time is zero", id)
	}
	var n int64
	if err := withBusyRetry(func() error {
		res, err := s.db.Exec(`UPDATE instances SET acknowledged = 1, acknowledged_at = ?
			WHERE id = ? AND status NOT IN ('running', 'starting')`, at.UnixMilli(), id)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	}); err != nil {
		return false, err
	}
	if n == 0 {
		return false, nil
	}
	_, err := s.touchStamp()
	return true, err
}

// SetArchived sets or clears the archive timestamp for a single instance via a
// targeted UPDATE. Archive/unarchive mutate one field on one row, so they must
// NOT go through the full-table saveInstances() path: under concurrent writers
// that path's external-change guard aborts the save and reloads, silently
// discarding the archive (see #archive-abort). A scoped UPDATE always lands.
// A zero `at` clears the flag (unarchive).
//
// The scoped UPDATE bypasses saveInstances(), which is also the only code path
// that calls Touch(). Touch() explicitly here: it stamps metadata.last_modified,
// the timestamp StorageWatcher polls to notice out-of-process writes. Without it
// a running TUI never reloads, and its next forced full-table save replays a
// stale snapshot over this row, reverting the archive.
func (s *StateDB) SetArchived(id string, at time.Time) error {
	var rows int64
	if err := withBusyRetry(func() error {
		res, err := s.db.Exec("UPDATE instances SET archived_at = ? WHERE id = ?", archivedAtUnix(at), id)
		if err != nil {
			return err
		}
		rows, err = res.RowsAffected()
		return err
	}); err != nil {
		return err
	}
	if rows == 0 {
		return fmt.Errorf("session %q not found in state database", id)
	}
	return s.touchWithRetry()
}

// --- Heartbeat ---

// RegisterInstance records this process as an active TUI instance.
func (s *StateDB) RegisterInstance(isPrimary bool) error {
	now := time.Now().Unix()
	primary := 0
	if isPrimary {
		primary = 1
	}
	_, err := s.db.Exec(`
		INSERT OR REPLACE INTO instance_heartbeats (pid, started, heartbeat, is_primary)
		VALUES (?, ?, ?, ?)
	`, s.pid, now, now, primary)
	return err
}

// Heartbeat updates the heartbeat timestamp for this process.
func (s *StateDB) Heartbeat() error {
	_, err := s.db.Exec(
		"UPDATE instance_heartbeats SET heartbeat = ? WHERE pid = ?",
		time.Now().Unix(), s.pid,
	)
	return err
}

// UnregisterInstance removes this process from the heartbeat table.
func (s *StateDB) UnregisterInstance() error {
	_, err := s.db.Exec("DELETE FROM instance_heartbeats WHERE pid = ?", s.pid)
	return err
}

// CleanDeadInstances removes heartbeat entries that haven't been updated within timeout.
func (s *StateDB) CleanDeadInstances(timeout time.Duration) error {
	cutoff := time.Now().Add(-timeout).Unix()
	_, err := s.db.Exec("DELETE FROM instance_heartbeats WHERE heartbeat < ?", cutoff)
	return err
}

// AliveInstanceCount returns how many TUI instances have fresh heartbeats.
func (s *StateDB) AliveInstanceCount() (int, error) {
	var count int
	cutoff := time.Now().Add(-30 * time.Second).Unix()
	err := s.db.QueryRow(
		"SELECT COUNT(*) FROM instance_heartbeats WHERE heartbeat >= ?", cutoff,
	).Scan(&count)
	return count, err
}

// --- Primary Election ---

// ElectPrimary attempts to make this instance the primary.
// Returns true if this instance is now (or already was) the primary.
// Uses a transaction to atomically clear stale primaries and claim if available.
func (s *StateDB) ElectPrimary(timeout time.Duration) (bool, error) {
	var isPrimary bool
	err := withBusyRetry(func() error {
		isPrimary = false
		tx, err := s.db.Begin()
		if err != nil {
			return fmt.Errorf("statedb: begin elect: %w", err)
		}
		defer func() { _ = tx.Rollback() }()

		cutoff := time.Now().Add(-timeout).Unix()

		// Clear is_primary for any heartbeat older than timeout (stale primary)
		if _, err := tx.Exec(
			"UPDATE instance_heartbeats SET is_primary = 0 WHERE heartbeat < ? AND is_primary = 1",
			cutoff,
		); err != nil {
			return fmt.Errorf("statedb: clear stale primary: %w", err)
		}

		// Find a candidate primary that is still fresh by heartbeat.
		var existingPID int
		err = tx.QueryRow(
			"SELECT pid FROM instance_heartbeats WHERE is_primary = 1 AND heartbeat >= ? LIMIT 1",
			cutoff,
		).Scan(&existingPID)

		if err == nil {
			// A fresh-by-heartbeat primary row exists. Trust it as a live owner only
			// if it is our own process OR the recorded PID is actually alive. A row
			// left behind by an unclean exit (SIGKILL, OOM, terminal force-close,
			// crash/panic) never ran ResignPrimary, so its heartbeat can stay within
			// `timeout` for up to the full window after the process is gone. Without
			// the liveness check, the next start sees that ghost as a live primary
			// and exits "already running" — which is why users had to pkill (or wait
			// out the window) before a restart would take. Verifying liveness here
			// reclaims a dead primary immediately. The time-based clear above remains
			// as a safety net against PID reuse.
			if existingPID == s.pid || pidAlive(existingPID) {
				if err := tx.Commit(); err != nil {
					return fmt.Errorf("statedb: commit elect: %w", err)
				}
				isPrimary = existingPID == s.pid
				return nil
			}
			// Dead primary: clear its flag and fall through to claim.
			if _, err := tx.Exec(
				"UPDATE instance_heartbeats SET is_primary = 0 WHERE pid = ?",
				existingPID,
			); err != nil {
				return fmt.Errorf("statedb: clear dead primary: %w", err)
			}
		}

		// No live primary exists: claim it. Upsert rather than UPDATE: our
		// heartbeat row can be missing (RegisterInstance failed, or another
		// instance's CleanDeadInstances deleted it after a missed heartbeat),
		// and an UPDATE matching zero rows would report us primary without
		// recording it, letting the next instance win too.
		now := time.Now().Unix()
		if _, err := tx.Exec(`
			INSERT INTO instance_heartbeats (pid, started, heartbeat, is_primary)
			VALUES (?, ?, ?, 1)
			ON CONFLICT(pid) DO UPDATE SET is_primary = 1
		`, s.pid, now, now); err != nil {
			return fmt.Errorf("statedb: claim primary: %w", err)
		}

		if err := tx.Commit(); err != nil {
			return fmt.Errorf("statedb: commit elect: %w", err)
		}
		isPrimary = true
		return nil
	})
	return isPrimary, err
}

// pidAlive reports whether pid refers to a live process on this host. It uses
// the kill -0 idiom (signal 0 performs permission/existence checks only and is
// never delivered), mirroring filterAliveOurProcesses in
// internal/tmux/ensure_pids_dead.go. A dead or reaped PID returns false so a
// crashed primary is reclaimed immediately by ElectPrimary instead of lingering
// for the full heartbeat-staleness window.
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return proc.Signal(syscall.Signal(0)) == nil
}

// PrimaryInfo identifies the instance that holds the primary role.
type PrimaryInfo struct {
	PID     int
	Started time.Time
}

// PrimaryOwner returns the live primary instance other than this process:
// fresh heartbeat (within timeout), is_primary set, pid alive. ok is false
// when there is none. Read-only; ElectPrimary stays the only writer. The
// "already running" exit uses it to name the dashboard it refuses to
// duplicate, so the user can take it over instead of hunting a pid (#3253).
func (s *StateDB) PrimaryOwner(timeout time.Duration) (PrimaryInfo, bool, error) {
	cutoff := time.Now().Add(-timeout).Unix()
	rows, err := s.db.Query(
		"SELECT pid, started FROM instance_heartbeats WHERE is_primary = 1 AND heartbeat >= ? ORDER BY heartbeat DESC",
		cutoff,
	)
	if err != nil {
		return PrimaryInfo{}, false, fmt.Errorf("statedb: primary owner: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var pid int
		var started int64
		if err := rows.Scan(&pid, &started); err != nil {
			return PrimaryInfo{}, false, fmt.Errorf("statedb: primary owner: %w", err)
		}
		if pid == s.pid || !pidAlive(pid) {
			continue
		}
		return PrimaryInfo{PID: pid, Started: time.Unix(started, 0)}, true, nil
	}
	return PrimaryInfo{}, false, rows.Err()
}

// ResignPrimary clears the is_primary flag for this process.
func (s *StateDB) ResignPrimary() error {
	_, err := s.db.Exec(
		"UPDATE instance_heartbeats SET is_primary = 0 WHERE pid = ?",
		s.pid,
	)
	return err
}

// --- Session Claims ---

// ClaimRow is one row of the session_claims ownership table.
type ClaimRow struct {
	SessionID string
	// OwnerPID is the owning process's OS pid, kept for display/debug only —
	// it is not the ownership key (see OwnerToken) because PIDs are recycled
	// by the OS.
	OwnerPID int
	// OwnerToken is the ownership identity: `<pid>-<started-unix>-<random
	// hex>`, unique per StateDB.Open() and stable for that process's
	// lifetime. Matching/ownership decisions use this field, not OwnerPID.
	OwnerToken string
	Scope      string
	Heartbeat  int64
}

// ClaimSessions atomically claims each id for this process. A claim succeeds
// when the row is absent, already ours (by owner_token), heartbeat-stale, or
// held with a strictly shorter (less specific) scope — longer group path
// wins, equal specificity is first-come (no stealing, no flapping). Returns
// the ids owned by this process after the transaction.
//
// This upsert is also this process's sole heartbeat refresh path for claims:
// the DO UPDATE branch fires for our own already-owned rows (owner_token
// match) every sweep, bumping their heartbeat. Invariant: heartbeats are only
// ever refreshed for rows re-claimed here — never blanket-refreshed by owner —
// so a claim that stops being re-claimed (failed release, ghost row) goes
// stale and gets taken over or pruned instead of living forever.
func (s *StateDB) ClaimSessions(ids []string, scope string, staleAfter time.Duration) (map[string]bool, error) {
	if len(ids) == 0 {
		return make(map[string]bool), nil
	}
	var owned map[string]bool
	err := withBusyRetry(func() error {
		// Reset on every attempt: withBusyRetry may call this closure more than
		// once, and a prior failed attempt (e.g. Commit() returning
		// SQLITE_BUSY after owned was already populated) must not leak stale
		// entries into the next attempt's result.
		owned = make(map[string]bool, len(ids))

		tx, err := s.db.Begin()
		if err != nil {
			return fmt.Errorf("statedb: begin claims: %w", err)
		}
		defer func() { _ = tx.Rollback() }()

		now := time.Now().Unix()
		cutoff := time.Now().Add(-staleAfter).Unix()
		// One prepared statement for the whole loop: this runs every 2s sweep,
		// and modernc/sqlite recompiles a raw-string Exec on each call.
		stmt, err := tx.Prepare(`
			INSERT INTO session_claims (session_id, owner_pid, owner_token, claimed_at, heartbeat, scope)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(session_id) DO UPDATE SET
				owner_pid   = excluded.owner_pid,
				owner_token = excluded.owner_token,
				claimed_at  = excluded.claimed_at,
				heartbeat   = excluded.heartbeat,
				scope       = excluded.scope
			WHERE session_claims.owner_token = excluded.owner_token
			   OR session_claims.heartbeat < ?
			   OR length(excluded.scope) > length(session_claims.scope)
		`)
		if err != nil {
			return fmt.Errorf("statedb: prepare claim: %w", err)
		}
		defer stmt.Close()
		for _, id := range ids {
			if _, err := stmt.Exec(id, s.pid, s.token, now, now, scope, cutoff); err != nil {
				return fmt.Errorf("statedb: claim %s: %w", id, err)
			}
		}

		rows, err := tx.Query("SELECT session_id FROM session_claims WHERE owner_token = ?", s.token)
		if err != nil {
			return fmt.Errorf("statedb: read claims: %w", err)
		}
		defer rows.Close()
		requested := make(map[string]bool, len(ids))
		for _, id := range ids {
			requested[id] = true
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return fmt.Errorf("statedb: scan claim: %w", err)
			}
			if requested[id] {
				owned[id] = true
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		return tx.Commit()
	})
	if err != nil {
		return nil, err
	}
	return owned, nil
}

// ReleaseClaims deletes the given claims when owned by this process (sessions
// that left this instance's scope).
func (s *StateDB) ReleaseClaims(ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, 0, len(ids)+1)
	args = append(args, s.token)
	for i, id := range ids {
		placeholders[i] = "?"
		args = append(args, id)
	}
	// #nosec G202 -- placeholders is a fixed sequence of "?" tokens generated
	// from len(ids); all values flow through args[], never the SQL string.
	query := "DELETE FROM session_claims WHERE owner_token = ? AND session_id IN (" + strings.Join(placeholders, ",") + ")"
	return withBusyRetry(func() error {
		_, err := s.db.Exec(query, args...)
		return err
	})
}

// ReleaseAllClaims deletes every claim owned by this process. Shutdown path,
// same place as ResignPrimary.
func (s *StateDB) ReleaseAllClaims() error {
	return withBusyRetry(func() error {
		_, err := s.db.Exec("DELETE FROM session_claims WHERE owner_token = ?", s.token)
		return err
	})
}

// PruneStaleSessionClaims deletes claims whose session no longer exists in
// the instances table. Cheap single statement; called periodically so claims
// for deleted/archived-then-purged sessions cannot accumulate over a
// long-lived owner process.
func (s *StateDB) PruneStaleSessionClaims() error {
	return withBusyRetry(func() error {
		_, err := s.db.Exec("DELETE FROM session_claims WHERE session_id NOT IN (SELECT id FROM instances)")
		return err
	})
}

// LoadClaims returns all claim rows keyed by session id.
func (s *StateDB) LoadClaims() (map[string]ClaimRow, error) {
	rows, err := s.db.Query("SELECT session_id, owner_pid, owner_token, scope, heartbeat FROM session_claims")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]ClaimRow)
	for rows.Next() {
		var r ClaimRow
		if err := rows.Scan(&r.SessionID, &r.OwnerPID, &r.OwnerToken, &r.Scope, &r.Heartbeat); err != nil {
			return nil, err
		}
		out[r.SessionID] = r
	}
	return out, rows.Err()
}

// --- Metadata ---

// SetMeta sets a key-value pair in the metadata table.
func (s *StateDB) SetMeta(key, value string) error {
	_, err := s.db.Exec(
		"INSERT OR REPLACE INTO metadata (key, value) VALUES (?, ?)",
		key, value,
	)
	return err
}

// GetMeta gets a value from the metadata table. Returns "" if not found.
func (s *StateDB) GetMeta(key string) (string, error) {
	var value string
	err := s.db.QueryRow("SELECT value FROM metadata WHERE key = ?", key).Scan(&value)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return value, err
}

// DeleteMeta removes a key from the metadata table. A missing key is not an
// error.
func (s *StateDB) DeleteMeta(key string) error {
	_, err := s.db.Exec("DELETE FROM metadata WHERE key = ?", key)
	return err
}

// ListMetaPrefix returns every metadata key-value pair whose key starts with
// prefix (compared literally, not as a LIKE pattern).
func (s *StateDB) ListMetaPrefix(prefix string) (map[string]string, error) {
	rows, err := s.db.Query(
		"SELECT key, value FROM metadata WHERE substr(key, 1, ?) = ?",
		len(prefix), prefix,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

// TakeMeta reads a metadata value and clears it (sets to "") for consume-once
// signals (e.g. focus_request). Use it instead of GetMeta-then-SetMeta(""): the
// clear is a compare-and-clear that only wipes the row when it still holds the
// value just read, so a newer value written by a concurrent writer between the
// read and the clear is preserved rather than lost. Returns "" when the key is
// absent or already empty. (RETURNING isn't usable here — the modernc sqlite
// driver routes UPDATE through exec and discards RETURNING rows.)
func (s *StateDB) TakeMeta(key string) (string, error) {
	value, err := s.GetMeta(key)
	if err != nil || value == "" {
		return "", err
	}
	if _, err := s.db.Exec(
		"UPDATE metadata SET value = '' WHERE key = ? AND value = ?",
		key, value,
	); err != nil {
		return "", err
	}
	return value, nil
}

// --- Change Detection (replaces fsnotify) ---

// Touch updates a metadata timestamp that other instances can poll to detect changes.
//
// It goes through touchStamp, so every bump of last_modified is serialized with
// the others and moves forward from the stamp it replaces: a Touch whose clock
// read was delayed cannot write a stamp older than one already committed.
func (s *StateDB) Touch() error {
	_, err := s.touchStamp()
	return err
}

// LastModified returns the last_modified timestamp from metadata.
func (s *StateDB) LastModified() (int64, error) {
	val, err := s.GetMeta("last_modified")
	if err != nil || val == "" {
		return 0, err
	}
	var ts int64
	_, err = fmt.Sscanf(val, "%d", &ts)
	return ts, err
}

// --- Recent Sessions ---

// recentSessionDedupID returns a deterministic key for deduplication.
// It includes all persisted recreation fields so different launch configs do
// not overwrite each other.
func recentSessionDedupID(row *RecentSessionRow) string {
	toolOpts := "{}"
	if len(row.ToolOptions) > 0 {
		toolOpts = string(row.ToolOptions)
	}

	geminiYolo := "unset"
	if row.GeminiYoloMode != nil {
		geminiYolo = strconv.FormatBool(*row.GeminiYoloMode)
	}

	payload := strings.Join([]string{
		row.Title,
		row.ProjectPath,
		row.GroupPath,
		row.Command,
		row.Wrapper,
		row.Tool,
		toolOpts,
		strconv.FormatBool(row.SandboxEnabled),
		geminiYolo,
	}, "\x00")

	h := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(h[:16]) // 32-char hex
}

// SaveRecentSession inserts or replaces a recent session entry, then prunes to 20.
//
// The INSERT and the prune are bundled in a single transaction so a crash
// between them cannot leave the table over-budget (the prune always sees the
// just-inserted row). The whole transaction runs under withBusyRetry to
// absorb transient SQLITE_BUSY from concurrent writers — pre-fix, these
// caused user-visible "recent session lost" reports under contention.
func (s *StateDB) SaveRecentSession(row *RecentSessionRow) error {
	id := recentSessionDedupID(row)

	toolOpts := row.ToolOptions
	if len(toolOpts) == 0 {
		toolOpts = json.RawMessage("{}")
	}

	sandbox := 0
	if row.SandboxEnabled {
		sandbox = 1
	}

	var geminiYolo *int
	if row.GeminiYoloMode != nil {
		v := 0
		if *row.GeminiYoloMode {
			v = 1
		}
		geminiYolo = &v
	}

	return withBusyRetry(func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()

		if _, err := tx.Exec(`
			INSERT OR REPLACE INTO recent_sessions (
				id, title, project_path, group_path,
				command, wrapper, tool, tool_options,
				sandbox_enabled, gemini_yolo, deleted_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`,
			id, row.Title, row.ProjectPath, row.GroupPath,
			row.Command, row.Wrapper, row.Tool, string(toolOpts),
			sandbox, geminiYolo, time.Now().Unix(),
		); err != nil {
			return err
		}

		if _, err := tx.Exec(`
			DELETE FROM recent_sessions WHERE id NOT IN (
				SELECT id FROM recent_sessions ORDER BY deleted_at DESC LIMIT ?
			)
		`, 20); err != nil {
			return err
		}

		return tx.Commit()
	})
}

// LoadRecentSessions returns all recent sessions ordered by most recently deleted.
func (s *StateDB) LoadRecentSessions() ([]*RecentSessionRow, error) {
	rows, err := s.db.Query(`
		SELECT id, title, project_path, group_path,
			command, wrapper, tool, tool_options,
			sandbox_enabled, gemini_yolo, deleted_at
		FROM recent_sessions ORDER BY deleted_at DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var result []*RecentSessionRow
	for rows.Next() {
		r := &RecentSessionRow{}
		var toolOptsStr string
		var sandbox int
		var geminiYolo *int
		var deletedUnix int64
		if err := rows.Scan(
			&r.ID, &r.Title, &r.ProjectPath, &r.GroupPath,
			&r.Command, &r.Wrapper, &r.Tool, &toolOptsStr,
			&sandbox, &geminiYolo, &deletedUnix,
		); err != nil {
			return nil, err
		}
		r.ToolOptions = json.RawMessage(toolOptsStr)
		r.SandboxEnabled = sandbox != 0
		if geminiYolo != nil {
			v := *geminiYolo != 0
			r.GeminiYoloMode = &v
		}
		r.DeletedAt = time.Unix(deletedUnix, 0)
		result = append(result, r)
	}
	return result, rows.Err()
}

// --- Watcher CRUD ---

// SaveWatcher inserts or replaces a watcher row.
func (s *StateDB) SaveWatcher(w *WatcherRow) error {
	_, err := s.db.Exec(`
		INSERT OR REPLACE INTO watchers (id, name, type, config_path, status, conductor, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`, w.ID, w.Name, w.Type, w.ConfigPath, w.Status, w.Conductor,
		w.CreatedAt.Unix(), w.UpdatedAt.Unix())
	return err
}

// LoadWatchers returns all watchers ordered by name.
func (s *StateDB) LoadWatchers() ([]*WatcherRow, error) {
	rows, err := s.db.Query(`SELECT id, name, type, config_path, status, conductor, created_at, updated_at FROM watchers ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []*WatcherRow
	for rows.Next() {
		var w WatcherRow
		var createdAt, updatedAt int64
		if err := rows.Scan(&w.ID, &w.Name, &w.Type, &w.ConfigPath, &w.Status, &w.Conductor, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		w.CreatedAt = time.Unix(createdAt, 0)
		w.UpdatedAt = time.Unix(updatedAt, 0)
		result = append(result, &w)
	}
	return result, rows.Err()
}

// SaveWatcherEvent inserts an event with dedup via INSERT OR IGNORE.
// Returns true if the row was inserted (new event), false if it was a duplicate.
// Prunes to maxEvents after successful insert.
//
// Retries on SQLITE_BUSY: concurrent INSERTs across connections can trip the
// write lock even with WAL + busy_timeout if the driver surfaces BUSY before
// the backoff completes. Retries are cheap because the operation is
// idempotent (INSERT OR IGNORE).
func (s *StateDB) SaveWatcherEvent(watcherID, dedupKey, sender, subject, routedTo, sessionID, body string, maxEvents int) (bool, error) {
	var result sql.Result
	if err := withBusyRetry(func() error {
		var err error
		result, err = s.db.Exec(`
			INSERT OR IGNORE INTO watcher_events (watcher_id, dedup_key, sender, subject, routed_to, session_id, body, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		`, watcherID, dedupKey, sender, subject, routedTo, sessionID, body, time.Now().Unix())
		return err
	}); err != nil {
		return false, err
	}
	n, _ := result.RowsAffected()
	if n > 0 {
		// Prune errors used to be silently dropped, which let the table grow
		// unbounded under sustained BUSY. We log + retry so the next caller
		// gets the intended bound.
		if err := s.pruneWatcherEvents(watcherID, maxEvents); err != nil {
			slog.Warn("statedb: pruneWatcherEvents failed",
				slog.String("watcher_id", watcherID),
				slog.Int("max_events", maxEvents),
				slog.String("err", err.Error()))
		}
	}
	return n > 0, nil
}

// isSQLiteBusy returns true when err is a SQLITE_BUSY / "database is locked"
// transient condition that can be safely retried.
func isSQLiteBusy(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "sqlite_busy") || strings.Contains(msg, "database is locked")
}

// LookupWatcherEventSessionByDedupKey queries the session_id for a specific event.
// Returns ("", nil) if no matching event exists or session_id is empty.
func (s *StateDB) LookupWatcherEventSessionByDedupKey(watcherID, dedupKey string) (string, error) {
	var sessionID string
	err := s.db.QueryRow(
		`SELECT session_id FROM watcher_events WHERE watcher_id = ? AND dedup_key = ?`,
		watcherID, dedupKey,
	).Scan(&sessionID)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return sessionID, err
}

// HasWatcherEvent reports whether the event (watcherID, dedupKey) is stored.
func (s *StateDB) HasWatcherEvent(watcherID, dedupKey string) (bool, error) {
	var one int
	err := s.db.QueryRow(
		`SELECT 1 FROM watcher_events WHERE watcher_id = ? AND dedup_key = ?`,
		watcherID, dedupKey,
	).Scan(&one)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return err == nil, err
}

// UpdateWatcherEventSessionID sets the session_id on an existing watcher event.
// Returns an error if no matching row exists (0 rows affected).
func (s *StateDB) UpdateWatcherEventSessionID(watcherID, dedupKey, sessionID string) error {
	result, err := s.db.Exec(
		`UPDATE watcher_events SET session_id = ? WHERE watcher_id = ? AND dedup_key = ?`,
		sessionID, watcherID, dedupKey,
	)
	if err != nil {
		return err
	}
	n, _ := result.RowsAffected()
	if n == 0 {
		return fmt.Errorf("no watcher event found for watcher_id=%q dedup_key=%q", watcherID, dedupKey)
	}
	return nil
}

// UpdateWatcherEventRoutedTo updates the routed_to and triage_session_id columns
// for the row matching (watcher_id, dedup_key). Returns a wrapped error if no row matches
// (0 rows affected), allowing the caller to distinguish "update OK" from "event not found".
//
// Wrapped in withBusyRetry to match its sister SaveWatcherEvent — both are
// short idempotent writes against watcher_events called from concurrent
// engine + triage_reaper paths. Without retry, SQLITE_BUSY from a sister
// INSERT silently drops the routed_to update and the watcher event sticks
// in "unrouted" forever.
func (s *StateDB) UpdateWatcherEventRoutedTo(watcherID, dedupKey, routedTo, triageSessionID string) error {
	var n int64
	if err := withBusyRetry(func() error {
		res, err := s.db.Exec(
			`UPDATE watcher_events SET routed_to = ?, triage_session_id = ? WHERE watcher_id = ? AND dedup_key = ?`,
			routedTo, triageSessionID, watcherID, dedupKey,
		)
		if err != nil {
			return err
		}
		n, _ = res.RowsAffected()
		return nil
	}); err != nil {
		return fmt.Errorf("statedb: update routed_to: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("statedb: update routed_to: no watcher_events row for watcher_id=%s dedup_key=%s", watcherID, dedupKey)
	}
	return nil
}

// pruneWatcherEvents keeps only the newest maxCount events for a watcher.
//
// Wrapped in withBusyRetry: the DELETE ... NOT IN (SELECT ...) pattern takes
// a stronger lock than a single-row UPDATE, so it is especially BUSY-prone
// under concurrent inserts. If the prune is dropped, the watcher_events
// table grows without bound.
func (s *StateDB) pruneWatcherEvents(watcherID string, maxCount int) error {
	return withBusyRetry(func() error {
		_, err := s.db.Exec(`
			DELETE FROM watcher_events WHERE watcher_id = ? AND id NOT IN (
				SELECT id FROM watcher_events WHERE watcher_id = ?
				ORDER BY id DESC LIMIT ?
			)
		`, watcherID, watcherID, maxCount)
		return err
	})
}

// LoadWatcherByName returns the watcher with the given name, or nil if not found.
// A missing watcher is not an error; (nil, nil) is returned.
func (s *StateDB) LoadWatcherByName(name string) (*WatcherRow, error) {
	var w WatcherRow
	var createdAt, updatedAt int64
	err := s.db.QueryRow(`
		SELECT id, name, type, config_path, status, conductor, created_at, updated_at
		FROM watchers WHERE name = ?
	`, name).Scan(&w.ID, &w.Name, &w.Type, &w.ConfigPath, &w.Status, &w.Conductor, &createdAt, &updatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	w.CreatedAt = time.Unix(createdAt, 0)
	w.UpdatedAt = time.Unix(updatedAt, 0)
	return &w, nil
}

// LoadWatcherEvents returns up to limit events for the given watcher, ordered most recent first.
func (s *StateDB) LoadWatcherEvents(watcherID string, limit int) ([]WatcherEventRow, error) {
	rows, err := s.db.Query(`
		SELECT id, watcher_id, dedup_key, sender, subject, routed_to, session_id, body, created_at
		FROM watcher_events WHERE watcher_id = ?
		ORDER BY created_at DESC LIMIT ?
	`, watcherID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []WatcherEventRow
	for rows.Next() {
		var e WatcherEventRow
		var createdAt int64
		if err := rows.Scan(&e.ID, &e.WatcherID, &e.DedupKey, &e.Sender, &e.Subject, &e.RoutedTo, &e.SessionID, &e.Body, &createdAt); err != nil {
			return nil, err
		}
		e.CreatedAt = time.Unix(createdAt, 0)
		result = append(result, e)
	}
	return result, rows.Err()
}

// LookupWatcherIDByDedupKey returns the watcher_id for the first watcher_events
// row with the given dedup_key. Returns an error if no row is found.
// Used by the triageReaper to correlate a result.json back to its originating event (D-08).
func (s *StateDB) LookupWatcherIDByDedupKey(dedupKey string) (string, error) {
	var id string
	err := s.db.QueryRow(
		`SELECT watcher_id FROM watcher_events WHERE dedup_key = ? LIMIT 1`,
		dedupKey,
	).Scan(&id)
	if err != nil {
		return "", fmt.Errorf("statedb: lookup watcher_id by dedup_key %q: %w", dedupKey, err)
	}
	return id, nil
}

// UpdateWatcherStatus sets the status field on a watcher row.
// Returns an error if no watcher with the given ID exists.
func (s *StateDB) UpdateWatcherStatus(watcherID string, status string) error {
	result, err := s.db.Exec(`
		UPDATE watchers SET status = ?, updated_at = ? WHERE id = ?
	`, status, time.Now().Unix(), watcherID)
	if err != nil {
		return err
	}
	n, _ := result.RowsAffected()
	if n == 0 {
		return fmt.Errorf("no watcher found with id=%q", watcherID)
	}
	return nil
}
