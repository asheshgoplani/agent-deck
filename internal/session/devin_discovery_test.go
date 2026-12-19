package session

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/asheshgoplani/agent-deck/internal/sqliteuri"
)

// Devin session discovery tests. Fixtures mirror the real store shape — a
// single SQLite database with a `sessions` table carrying (id,
// working_directory, created_at, last_activity_at, title) — opened through
// the same driver the production reader uses. created_at/last_activity_at
// are unix seconds (verified against a live sessions.db).

// withDevinFixtureDB builds a temp sessions.db with the sessions table and
// redirects discovery at it for one test.
func withDevinFixtureDB(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "sessions.db")
	db, err := sql.Open("sqlite", sqliteuri.File(dbPath))
	if err != nil {
		t.Fatalf("open fixture db: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE sessions (
		id TEXT PRIMARY KEY,
		working_directory TEXT NOT NULL,
		created_at INTEGER NOT NULL,
		last_activity_at INTEGER NOT NULL,
		title TEXT
	)`); err != nil {
		db.Close()
		t.Fatalf("create fixture table: %v", err)
	}
	db.Close()

	old := devinSessionsDBOverride
	devinSessionsDBOverride = dbPath
	t.Cleanup(func() { devinSessionsDBOverride = old })
	return dbPath
}

// writeDevinFixtureSession inserts one session row. createdAt/activityAt are
// unix seconds, matching the live store.
func writeDevinFixtureSession(t *testing.T, dbPath, id, workDir string, createdAt, activityAt time.Time, title string) {
	t.Helper()
	db, err := sql.Open("sqlite", sqliteuri.File(dbPath))
	if err != nil {
		t.Fatalf("open fixture db: %v", err)
	}
	defer db.Close()
	if _, err := db.Exec(
		`INSERT INTO sessions (id, working_directory, created_at, last_activity_at, title) VALUES (?, ?, ?, ?, ?)`,
		id, workDir, createdAt.Unix(), activityAt.Unix(), title,
	); err != nil {
		t.Fatalf("insert fixture row: %v", err)
	}
}

func TestListDevinSessions(t *testing.T) {
	dbPath := withDevinFixtureDB(t)
	now := time.Now()
	writeDevinFixtureSession(t, dbPath, "sess-old", "/ws/a", now.Add(-2*time.Hour), now.Add(-time.Hour), "old")
	writeDevinFixtureSession(t, dbPath, "sess-new", "/ws/b", now.Add(-time.Hour), now, "new")

	sessions := ListDevinSessions()
	if len(sessions) != 2 {
		t.Fatalf("listed %d sessions, want 2", len(sessions))
	}
	// Newest created_at first.
	if sessions[0].SessionID != "sess-new" {
		t.Errorf("first = %q, want sess-new (newest)", sessions[0].SessionID)
	}
	if sessions[1].SessionID != "sess-old" || sessions[1].WorkingDir != "/ws/a" {
		t.Errorf("second = %+v, want sess-old /ws/a", sessions[1])
	}
}

func TestListDevinSessions_NullTitle(t *testing.T) {
	// Devin leaves title NULL until it names the conversation, which is
	// exactly when post-spawn detection scans. A NULL title must not fail
	// the listing (and with it every detection attempt).
	dbPath := withDevinFixtureDB(t)
	ws := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatalf("mkdir ws: %v", err)
	}
	db, err := sql.Open("sqlite", sqliteuri.File(dbPath))
	if err != nil {
		t.Fatalf("open fixture db: %v", err)
	}
	now := time.Now()
	if _, err := db.Exec(`INSERT INTO sessions (id, working_directory, created_at, last_activity_at, title) VALUES (?, ?, ?, ?, NULL)`,
		"sess-untitled", ws, now.Unix(), now.Unix()); err != nil {
		db.Close()
		t.Fatalf("insert fixture row: %v", err)
	}
	db.Close()

	if got := FindLatestDevinSession(ws, now.Add(-time.Minute)); got != "sess-untitled" {
		t.Errorf("FindLatestDevinSession with a NULL title = %q, want sess-untitled", got)
	}
}

func TestListDevinSessions_MissingDB(t *testing.T) {
	old := devinSessionsDBOverride
	devinSessionsDBOverride = filepath.Join(t.TempDir(), "does-not-exist.db")
	t.Cleanup(func() { devinSessionsDBOverride = old })
	if got := ListDevinSessions(); len(got) != 0 {
		t.Errorf("missing db listed %d sessions, want 0", len(got))
	}
}

func TestListDevinSessions_EmptyDB(t *testing.T) {
	withDevinFixtureDB(t)
	if got := ListDevinSessions(); len(got) != 0 {
		t.Errorf("empty db listed %d sessions, want 0", len(got))
	}
}

func TestFindLatestDevinSession(t *testing.T) {
	dbPath := withDevinFixtureDB(t)
	now := time.Now()
	ws := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatalf("mkdir ws: %v", err)
	}
	writeDevinFixtureSession(t, dbPath, "sess-old", ws, now.Add(-2*time.Hour), now.Add(-2*time.Hour), "")
	writeDevinFixtureSession(t, dbPath, "sess-new", ws, now.Add(-time.Hour), now, "")
	writeDevinFixtureSession(t, dbPath, "sess-other", filepath.Join(t.TempDir(), "other"), now, now, "")

	if got := FindLatestDevinSession(ws, time.Time{}); got != "sess-new" {
		t.Errorf("latest = %q, want sess-new", got)
	}
	if got := FindLatestDevinSession(filepath.Join(t.TempDir(), "missing"), time.Time{}); got != "" {
		t.Errorf("missing ws = %q, want empty", got)
	}
}

func TestFindLatestDevinSession_SinceBound(t *testing.T) {
	dbPath := withDevinFixtureDB(t)
	now := time.Now()
	ws := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatalf("mkdir ws: %v", err)
	}
	writeDevinFixtureSession(t, dbPath, "sess-old", ws, now.Add(-2*time.Hour), now.Add(-2*time.Hour), "")

	// Bound after the session: excluded — a restart must not rebind to a
	// conversation older than the instance's last start.
	if got := FindLatestDevinSession(ws, now); got != "" {
		t.Errorf("bounded scan = %q, want empty", got)
	}
	// Bound before the session: included.
	if got := FindLatestDevinSession(ws, now.Add(-3*time.Hour)); got != "sess-old" {
		t.Errorf("bounded scan = %q, want sess-old", got)
	}
}

func TestFindLatestDevinSession_SymlinkResolved(t *testing.T) {
	dbPath := withDevinFixtureDB(t)
	root := t.TempDir()
	realWS := filepath.Join(root, "realproj")
	if err := os.MkdirAll(realWS, 0o755); err != nil {
		t.Fatalf("mkdir ws: %v", err)
	}
	linkWS := filepath.Join(root, "linkproj")
	if err := os.Symlink(realWS, linkWS); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	// Devin records the resolved working directory; query via the symlink.
	writeDevinFixtureSession(t, dbPath, "sess-link", realWS, time.Now(), time.Now(), "")
	if got := FindLatestDevinSession(linkWS, time.Time{}); got != "sess-link" {
		t.Errorf("symlink query = %q, want sess-link", got)
	}
}

func TestDevinSessionBindingToolDataRoundtrip(t *testing.T) {
	var td []byte
	td = WriteDevinSessionIDToToolData(td, "sess-1")
	at := time.Unix(1795990000, 0).UTC()
	td = WriteDevinDetectedAtToToolData(td, at)

	if got := ReadDevinSessionIDFromToolData(td); got != "sess-1" {
		t.Errorf("roundtrip id = %q, want sess-1", got)
	}
	if got := ReadDevinDetectedAtFromToolData(td); !got.Equal(at) {
		t.Errorf("roundtrip detected_at = %v, want %v", got, at)
	}
}

func TestDevinSessionBindingToolData_EmptyOmitsKey(t *testing.T) {
	// An empty id must omit the key: MergeToolDataExtras carries the value
	// already on disk forward, so a writer that never observed the binding
	// cannot wipe it.
	if td := WriteDevinSessionIDToToolData(nil, ""); len(td) != 0 {
		t.Errorf("empty id wrote %s, want nil blob", td)
	}
	if td := WriteDevinDetectedAtToToolData(nil, time.Time{}); len(td) != 0 {
		t.Errorf("zero time wrote %s, want nil blob", td)
	}
}

func TestDevinResumeTarget_RecordedIDWins(t *testing.T) {
	inst := &Instance{Tool: "devin", DevinSessionID: "sess-bound"}
	if got := inst.devinResumeTarget(); got != "sess-bound" {
		t.Errorf("devinResumeTarget() = %q, want the recorded sess-bound", got)
	}
}

func TestDevinResumeTarget_DiscoveryBinds(t *testing.T) {
	dbPath := withDevinFixtureDB(t)
	ws := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatalf("mkdir ws: %v", err)
	}
	now := time.Now()
	writeDevinFixtureSession(t, dbPath, "sess-disc", ws, now.Add(-time.Minute), now, "")

	inst := &Instance{Tool: "devin", ProjectPath: ws, LastStartedAt: now.Add(-2 * time.Minute)}
	if got := inst.devinResumeTarget(); got != "sess-disc" {
		t.Errorf("devinResumeTarget() = %q, want discovered sess-disc", got)
	}
	if inst.DevinSessionID != "sess-disc" {
		t.Errorf("discovery did not bind in memory: DevinSessionID = %q", inst.DevinSessionID)
	}
	if inst.DevinDetectedAt.IsZero() {
		t.Error("discovery did not stamp DevinDetectedAt")
	}
}

func TestDevinResumeTarget_NoMatchReturnsEmpty(t *testing.T) {
	withDevinFixtureDB(t)
	ws := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatalf("mkdir ws: %v", err)
	}
	inst := &Instance{Tool: "devin", ProjectPath: ws, LastStartedAt: time.Now()}
	if got := inst.devinResumeTarget(); got != "" {
		t.Errorf("devinResumeTarget() = %q, want empty for a store with no matching rows", got)
	}
}
