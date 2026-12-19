package session

import (
	"testing"
	"time"
)

// S1 (review of #3631): the CLI's cold-load hook path must apply the same
// foreign-folder check as the watcher path. A nested agy run in another folder
// inherits AGENTDECK_INSTANCE_ID; its hook must neither be noted nor bind.
func TestIssue3631_ColdLoadForeignCwdHookDoesNotNoteOrBind(t *testing.T) {
	_, workDir, dataDir := issue3622Setup(t)
	inst := NewInstanceWithGroupAndTool("agy-3631-cold", workDir, "default", "antigravity")
	inst.Command = "agy"
	inst.captureAntigravitySpawnSnapshot()
	inst.AntigravityStartedAt = time.Now().Add(-2 * time.Second).UnixMilli()
	issue3622WriteDB(t, dataDir, "conv-nested")
	foreign := t.TempDir()

	hs := &HookStatus{Status: "running", Event: "PreInvocation", SessionID: "conv-nested", Cwd: foreign, UpdatedAt: time.Now()}
	inst.mu.Lock()
	inst.adoptColdHookFieldsLocked(hs)
	inst.applyHookSessionIDLocked()
	pending := inst.antigravityHookID
	inst.mu.Unlock()
	if pending != "" {
		t.Fatalf("cold load noted a foreign-folder hook conversation: %q", pending)
	}
	if got := inst.SyncAntigravitySessionID(); got != "" {
		t.Fatalf("cold load bound a foreign-folder hook conversation: %q", got)
	}
}

// The same cold load with a hook from the session's own folder still binds.
func TestIssue3631_ColdLoadOwnCwdHookStillBinds(t *testing.T) {
	_, workDir, dataDir := issue3622Setup(t)
	inst := NewInstanceWithGroupAndTool("agy-3631-cold-own", workDir, "default", "antigravity")
	inst.Command = "agy"
	inst.captureAntigravitySpawnSnapshot()
	inst.AntigravityStartedAt = time.Now().Add(-2 * time.Second).UnixMilli()
	issue3622WriteDB(t, dataDir, "conv-own")

	hs := &HookStatus{Status: "running", Event: "PreInvocation", SessionID: "conv-own", Cwd: workDir, UpdatedAt: time.Now()}
	inst.mu.Lock()
	inst.adoptColdHookFieldsLocked(hs)
	inst.applyHookSessionIDLocked()
	inst.mu.Unlock()
	if got := inst.SyncAntigravitySessionID(); got != "conv-own" {
		t.Fatalf("own-folder hook bound %q, want conv-own", got)
	}
}
