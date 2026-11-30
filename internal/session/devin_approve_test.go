package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// Follow-ups from the maintainer's approval of #3346.

// The fallback's shared-folder check sees one folder through either
// spelling (a symlink and its target) and counts every unarchived unbound
// devin peer, a stopped one included: by time alone a new row could still
// be the peer's.
func TestDevinFallback_SharedFolderSeenThroughSymlinkAndAnyStatus(t *testing.T) {
	withFastDevinDetection(t)
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	link := filepath.Join(t.TempDir(), "proj-link")
	if err := os.Symlink(ws, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	storage, err := NewStorageWithProfile("_devin_peer_spelling")
	if err != nil {
		t.Fatalf("NewStorageWithProfile: %v", err)
	}
	t.Cleanup(func() { _ = storage.Close() })
	prev := statedb.GetGlobal()
	statedb.SetGlobal(storage.GetDB())
	t.Cleanup(func() { statedb.SetGlobal(prev) })

	start := time.Now().Add(-time.Minute)
	peer := NewInstanceWithTool("devin-peer-via-link", link, "devin") // same folder, other spelling
	peer.Status = StatusStopped
	self := NewInstanceWithTool("devin-self-real-path", ws, "devin")
	instances := []*Instance{peer, self}
	for _, inst := range instances {
		inst.GroupPath, inst.LastStartedAt, inst.tmuxSession = DefaultGroupPath, start, nil
	}
	if err := storage.SaveWithGroups(instances, NewGroupTree(instances)); err != nil {
		t.Fatalf("save: %v", err)
	}
	writeDevinFixtureSession(t, dbPath, "whose-row", ws, time.Now(), time.Now(), "")

	self.UpdateDevinSession()
	if got := self.devinBindingID(); got != "" {
		t.Fatalf("bound %q while a stopped unbound peer shares the folder through a symlink", got)
	}
}

// A stale lock keeps its dead PID. If the OS reuses that PID for a process
// in this pane that is not devin (a shell, a build), the old conversation
// must not be adopted: only a lock held by a devin process counts.
func TestDevinOwnedSession_StaleLockWithReusedPIDIsNotOwned(t *testing.T) {
	withFastDevinDetection(t)
	dbPath := withDevinFixtureDB(t)
	ws := devinDetectWorkspace(t)
	launch := time.Now().Add(-time.Minute)
	writeDevinFixtureSession(t, dbPath, "own-conversation", ws, launch.Add(10*time.Second), time.Now(), "")
	writeDevinFixtureSession(t, dbPath, "stale-old-conversation", ws, launch.Add(20*time.Second), time.Now(), "")
	writeDevinLock(t, dbPath, "own-conversation", 702)
	writeDevinLock(t, dbPath, "stale-old-conversation", 701) // dead PID, now reused below
	withDevinPaneTrees(t, map[string][]int{"devin-reused-pid": {700, 701, 702}})
	devinProcessIsDevin = func(pid int) bool { return pid == 702 } // 701 is a shell in this pane

	inst := &Instance{ID: "devin-reused-pid", Tool: "devin", ProjectPath: ws, LastStartedAt: launch}
	inst.UpdateDevinSession()
	if got := inst.devinBindingID(); got != "own-conversation" {
		t.Fatalf("bound %q, want own-conversation (the stale lock's PID is not a devin process)", got)
	}
}

func TestIsDevinProcessArgs(t *testing.T) {
	for args, want := range map[string]bool{
		"/home/u/.local/share/devin/cli/_versions/3000.15.14/bin/devin acp --process-model=in-process": true,
		"devin --resume luminous-macaroni --permission-mode dangerous":                                 true,
		"-bash":                        false,
		"/usr/bin/python3 devin.py":    false,
		"go test ./internal/devin/...": false,
		"":                             false,
	} {
		if got := isDevinProcessArgs(args); got != want {
			t.Errorf("isDevinProcessArgs(%q) = %v, want %v", args, got, want)
		}
	}
}
