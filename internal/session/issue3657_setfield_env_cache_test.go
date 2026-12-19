package session

import (
	"fmt"
	"os/exec"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// TestSetFieldClaudeSessionID_DropsEnvCache is a #3657 review guard. Editing
// the Claude session id (TUI edit dialog, web mutator) writes the pane env
// through tmux.Exec, not Session.SetEnvironment, so it left this process's
// cached CLAUDE_SESSION_ID in place. A status pass then read the old id back
// from the cache and rebound to it. With that key now cached for minutes the
// post-commit must drop the cache itself.
func TestSetFieldClaudeSessionID_DropsEnvCache(t *testing.T) {
	skipIfNoTmuxBinary(t)
	realTmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not available")
	}
	const oldID = "11111111-1111-4111-8111-111111111111"
	const newID = "22222222-2222-4222-8222-222222222222"

	inst := NewInstance("setfield-envcache", t.TempDir())
	inst.Tool = "claude"
	name := fmt.Sprintf("agentdeck_setfield_env_%d", time.Now().UnixNano())
	inst.tmuxSession = tmux.ReconnectSessionLazy(name, inst.Title, inst.ProjectPath, "claude", "idle")
	if out, err := exec.Command(realTmux, "new-session", "-d", "-s", name, "sleep", "60").CombinedOutput(); err != nil {
		t.Fatalf("new-session: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command(realTmux, "kill-session", "-t", name).Run() })
	if out, err := exec.Command(realTmux, "set-environment", "-t", name, "CLAUDE_SESSION_ID", oldID).CombinedOutput(); err != nil {
		t.Fatalf("set-environment: %v: %s", err, out)
	}

	// A status pass has read (and cached) the current id.
	if got := inst.GetSessionIDFromTmux(); got != oldID {
		t.Fatalf("pane id before edit = %q, want %q", got, oldID)
	}

	_, postCommit, err := SetField(inst, FieldClaudeSessionID, newID, nil)
	if err != nil {
		t.Fatalf("SetField: %v", err)
	}
	if postCommit == nil {
		t.Fatal("SetField on a live session returned no post-commit")
	}
	postCommit()

	if got := inst.GetSessionIDFromTmux(); got != newID {
		t.Fatalf("pane id read right after the edit = %q, want %q: the old cached id would be rebound", got, newID)
	}
}
