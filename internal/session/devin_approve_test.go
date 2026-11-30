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
