package ui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3603: typing /exit in an attached Claude pane closes it, and the
// attach return then wiped the hook record (#854 wipe for Claude/Codex). The
// record of that clean exit ("exited") is what tells the closed pane apart
// from a crash; without it the row ends error and the conductor restarts it.
// The attach return keeps it, in the instance and in the hook file.
func TestIssue3603_AttachReturnKeepsCleanExitRecord(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AGENTDECK_PROFILE", "issue3603-test")

	hooksDir := session.GetHooksDir()
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		t.Fatalf("mkdir hooks dir: %v", err)
	}
	instanceID := "issue3603-claude"
	now := time.Now()
	data, err := json.Marshal(map[string]any{"status": "exited", "event": "SessionEnd", "ts": now.Unix()})
	if err != nil {
		t.Fatal(err)
	}
	hookPath := filepath.Join(hooksDir, instanceID+".json")
	if err := os.WriteFile(hookPath, data, 0o644); err != nil {
		t.Fatalf("write hook status file: %v", err)
	}

	h := newAttachReturnTestHome()
	inst := session.NewInstanceWithGroupAndTool("claude", "/tmp/claude", "work", "claude")
	inst.ID = instanceID
	inst.CreatedAt = now.Add(-2 * time.Second)
	inst.Status = session.StatusWaiting
	setAttachReturnTestInstances(h, []*session.Instance{inst})
	inst.UpdateHookStatus(&session.HookStatus{Status: "exited", Event: "SessionEnd", UpdatedAt: now})

	_, cmd := h.Update(statusUpdateMsg{attachedSessionID: inst.ID})
	if !yieldsMsg(cmd, "ui.attachReturnSyncedMsg") {
		t.Fatal("attach-return Update returned no deferred reconcile Cmd")
	}

	if got, _ := inst.GetHookStatus(); got != "exited" {
		t.Errorf("instance hook status = %q after attach-return, want the clean-exit record kept", got)
	}
	if _, err := os.Stat(hookPath); err != nil {
		t.Errorf("attach-return removed the clean-exit hook file: %v", err)
	}
}
