package session

import (
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Issue #3135 known limit: the conditional archive of a gone worker writes
// the archive under the per-instance spawn lock. A Start, StartWithMessage or
// restart that loaded the worker before that write and was already waiting on
// the lock must not spawn it once the lock is released: the row is archived,
// and a running worker behind an archived row is hidden from the active list.
// Each start path re-reads archived_at under the spawn lock and refuses.

func issue3135ArchivedWhileWaiting(t *testing.T, name string, start func(*Instance) error) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	prev := agentDeckDirOverride
	agentDeckDirOverride = filepath.Join(home, ".agent-deck")
	t.Cleanup(func() { agentDeckDirOverride = prev })

	inst := NewInstance("issue3135-"+name, t.TempDir())
	inst.Command = ""
	inst.Status = StatusStopped
	storage, err := NewStorageWithProfile("_issue3135_" + name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { storage.Close() })
	if err := storage.SaveWithGroups([]*Instance{inst}, NewGroupTreeWithGroups([]*Instance{inst}, nil)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.Kill() })

	// The archive holds the spawn lock while it judges and writes.
	release, err := acquireInstanceSpawnLock(inst.ID)
	if err != nil {
		t.Fatalf("acquire spawn lock: %v", err)
	}
	released := false
	t.Cleanup(func() {
		if !released {
			release()
		}
	})
	genBefore := spawnGenerationSnapshot(inst.ID)

	done := make(chan error, 1)
	go func() { done <- start(inst) }()
	select {
	case err := <-done:
		t.Fatalf("%s returned while the spawn lock was held: %v", name, err)
	case <-time.After(300 * time.Millisecond):
	}

	// The archive commits under the lock, then releases it. The waiting
	// start's in-memory copy still says "not archived".
	if err := storage.GetDB().SetArchived(inst.ID, time.Now()); err != nil {
		t.Fatalf("archive row: %v", err)
	}
	release()
	released = true

	var startErr error
	select {
	case startErr = <-done:
	case <-time.After(20 * time.Second):
		t.Fatalf("%s did not return after the spawn lock was released", name)
	}
	if startErr == nil {
		t.Errorf("%s returned nil after the row was archived under the spawn lock; want a refusal", name)
	}
	if inst.Exists() {
		t.Errorf("%s spawned a tmux session for a worker archived while it waited", name)
	}
	if got := spawnGenerationSnapshot(inst.ID); got != genBefore {
		t.Errorf("spawn generation moved %d -> %d: %s recorded a spawn for an archived worker", genBefore, got, name)
	}

	// An explicit start of the archived session still works: it unarchives
	// first (UnarchiveAround), so the re-check sees the cleared flag.
	inst.SetArchivedAtThreadSafe(time.Now())
	unarchived, err := UnarchiveAround(inst, "start", storage.PersistArchived, func() error { return start(inst) })
	if err != nil {
		t.Fatalf("explicit %s of the archived session: %v", name, err)
	}
	if !unarchived {
		t.Fatalf("explicit %s did not report the session unarchived", name)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !inst.Exists() && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if !inst.Exists() {
		t.Fatalf("explicit %s of the archived session spawned no tmux session", name)
	}
}

func TestIssue3135_StartRefusesWorkerArchivedWhileWaitingOnSpawnLock(t *testing.T) {
	issue3135ArchivedWhileWaiting(t, "start", func(i *Instance) error { return i.Start() })
}

func TestIssue3135_StartWithMessageRefusesWorkerArchivedWhileWaitingOnSpawnLock(t *testing.T) {
	issue3135ArchivedWhileWaiting(t, "startmsg", func(i *Instance) error { return i.StartWithMessage("hello") })
}

func TestIssue3135_RestartRefusesWorkerArchivedWhileWaitingOnSpawnLock(t *testing.T) {
	issue3135ArchivedWhileWaiting(t, "restart", func(i *Instance) error { return i.Restart() })
}
