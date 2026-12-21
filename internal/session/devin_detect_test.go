package session

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/sqliteuri"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// Devin writes its sessions row only when the first prompt is submitted,
// seconds (a launch with --message) or minutes (a plain launch) after the
// spawn. These tests pin that id capture still binds a row that appears
// after the first attempts.

// withFastDevinDetection shrinks the detection timings for one test.
func withFastDevinDetection(t *testing.T) {
	t.Helper()
	window, fast, slow, post := devinDetectWindow, devinStatusScanFast, devinStatusScanSlow, devinPostStartPoll
	devinDetectWindow, devinStatusScanFast, devinStatusScanSlow, devinPostStartPoll = 10*time.Second, 0, 0, 10*time.Millisecond
	t.Cleanup(func() {
		devinDetectWindow, devinStatusScanFast, devinStatusScanSlow, devinPostStartPoll = window, fast, slow, post
	})
}

func devinDetectWorkspace(t *testing.T) string {
	t.Helper()
	ws := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatalf("mkdir ws: %v", err)
	}
	return ws
}

func TestUpdateDevinSession_BindsRowWrittenLater(t *testing.T) {
	withFastDevinDetection(t)
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	// A session loaded from storage in a long-lived process: no in-process
	// DevinStartedAt, only the persisted start stamp.
	inst := &Instance{ID: "devin-status", Tool: "devin", ProjectPath: ws, LastStartedAt: time.Now().Add(-time.Minute)}

	inst.UpdateDevinSession()
	if inst.devinSessionRecorded() {
		t.Fatal("bound a session before devin wrote one")
	}
	// The user types the first prompt minutes after the spawn.
	writeDevinFixtureSession(t, dbPath, "typed-later", ws, time.Now(), time.Now(), "")
	inst.UpdateDevinSession()
	if inst.DevinSessionID != "typed-later" {
		t.Fatalf("DevinSessionID = %q, want typed-later", inst.DevinSessionID)
	}
}

func TestUpdateDevinSession_RateLimited(t *testing.T) {
	withFastDevinDetection(t)
	devinStatusScanFast = time.Hour
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	inst := &Instance{ID: "devin-rate", Tool: "devin", ProjectPath: ws, LastStartedAt: time.Now()}

	inst.UpdateDevinSession() // scans, finds nothing
	writeDevinFixtureSession(t, dbPath, "too-soon", ws, time.Now(), time.Now(), "")
	inst.UpdateDevinSession() // inside the interval: no second scan
	if inst.devinSessionRecorded() {
		t.Fatal("the status pass scanned again inside its interval")
	}
}

func TestUpdateDevinSession_NoStartTimeSkips(t *testing.T) {
	withFastDevinDetection(t)
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	writeDevinFixtureSession(t, dbPath, "someone-else", ws, time.Now(), time.Now(), "")
	inst := &Instance{ID: "devin-nostart", Tool: "devin", ProjectPath: ws}
	inst.UpdateDevinSession()
	if inst.devinSessionRecorded() {
		t.Fatalf("an unbounded scan bound %q", inst.DevinSessionID)
	}
}

func TestPostStartSyncDevin_WaitsForRow(t *testing.T) {
	withFastDevinDetection(t)
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	inst := &Instance{ID: "devin-post", Tool: "devin", ProjectPath: ws, DevinStartedAt: time.Now().UnixMilli()}

	written := make(chan struct{})
	go func() {
		defer close(written)
		// Devin writes the row a moment after the prompt lands.
		time.Sleep(100 * time.Millisecond)
		// Not writeDevinFixtureSession: t.Fatal must not run off the test goroutine.
		db, err := sql.Open("sqlite", sqliteuri.File(dbPath))
		if err != nil {
			t.Errorf("open fixture db: %v", err)
			return
		}
		defer db.Close()
		now := time.Now().Unix()
		if _, err := db.Exec(`INSERT INTO sessions (id, working_directory, created_at, last_activity_at, title) VALUES (?, ?, ?, ?, '')`, "after-message", ws, now, now); err != nil {
			t.Errorf("insert fixture row: %v", err)
		}
	}()
	inst.PostStartSync(3 * time.Second)
	<-written
	if inst.DevinSessionID != "after-message" {
		t.Fatalf("DevinSessionID = %q, want after-message", inst.DevinSessionID)
	}
}

// TestDevinDiscovery_SkipsIDBoundToAnotherInstance: two devin sessions in
// one directory. The first has recorded its id (the newest row); the second
// must bind its own row rather than take the first's.
func TestDevinDiscovery_SkipsIDBoundToAnotherInstance(t *testing.T) {
	withFastDevinDetection(t)
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)

	storage, err := NewStorageWithProfile("_devin_peers")
	if err != nil {
		t.Fatalf("NewStorageWithProfile: %v", err)
	}
	t.Cleanup(func() { _ = storage.Close() })
	prev := statedb.GetGlobal()
	statedb.SetGlobal(storage.GetDB())
	t.Cleanup(func() { statedb.SetGlobal(prev) })

	first := NewInstanceWithTool("devin-first", ws, "devin")
	first.GroupPath = DefaultGroupPath
	first.DevinSessionID = "first-conversation"
	second := NewInstanceWithTool("devin-second", ws, "devin")
	second.GroupPath = DefaultGroupPath
	second.LastStartedAt = time.Now().Add(-time.Minute)
	instances := []*Instance{first, second}
	if err := storage.SaveWithGroups(instances, NewGroupTree(instances)); err != nil {
		t.Fatalf("save: %v", err)
	}

	now := time.Now()
	writeDevinFixtureSession(t, dbPath, "second-conversation", ws, now.Add(-30*time.Second), now, "")
	// The first instance's row is the newest one in the directory.
	writeDevinFixtureSession(t, dbPath, "first-conversation", ws, now, now, "")

	if got := FindLatestDevinSession(ws, second.LastStartedAt); got != "first-conversation" {
		t.Fatalf("fixture: newest row = %q, want first-conversation", got)
	}
	second.UpdateDevinSession()
	if second.DevinSessionID != "second-conversation" {
		t.Fatalf("second instance bound %q, want its own second-conversation (first-conversation belongs to %s)", second.DevinSessionID, first.ID)
	}
	if got := second.devinResumeTarget(); got != "second-conversation" {
		t.Fatalf("devinResumeTarget = %q, want second-conversation", got)
	}
}
