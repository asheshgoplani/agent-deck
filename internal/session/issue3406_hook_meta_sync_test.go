package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Review of #3445: the hook fast path's metadata sync must be rate limited
// like the pane path's (500ms while the session ID of the tool's kind is
// unknown, 2s once bound) and must not let Antigravity discovery take the
// place of the Claude prompt refresh for a tool of both kinds.

const issue3406DualToolConfig = `[tools.agclaude]
command = "claude"
compatible_with = "antigravity"
`

// issue3406HookStatusPass delivers a fresh running hook and runs one status
// pass, so the hook fast path decides the status. Tests go through
// UpdateStatus (not the sync helper) so this file also builds on the base.
func issue3406HookStatusPass(t *testing.T, inst *Instance, sessionID string) {
	t.Helper()
	issue3406WriteHook(t, inst.ID, "running", "UserPromptSubmit", sessionID)
	RefreshInstancesForCLIStatus([]*Instance{inst})
	inst.UpdateHookStatus(&HookStatus{Status: "running", Event: "UserPromptSubmit", SessionID: sessionID, UpdatedAt: time.Now()})
	if err := inst.UpdateStatus(); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
	if got := inst.GetStatusThreadSafe(); got != StatusRunning {
		t.Fatalf("Status = %q, want running (hook fast path)", got)
	}
}

// A custom tool that is both Claude-compatible (its command is claude) and
// Antigravity-compatible still gets its Claude prompt refreshed.
func TestIssue3406_HookMetaSync_DualToolRefreshesClaudePrompt(t *testing.T) {
	skipIfNoTmuxBinary(t)
	writePassTestConfig(t, issue3406DualToolConfig)
	t.Setenv("AGENT_DECK_HOME", "")
	claudeDir := filepath.Join(t.TempDir(), "claude-config")
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)

	var pass StatusUpdatePass
	if !pass.IsClaudeCompatible("agclaude") || !pass.IsAntigravityCompatible("agclaude") {
		t.Fatalf("agclaude should be both Claude- and Antigravity-compatible")
	}

	inst := startIssue3406PaneInstance(t, "test-dual-3406", "agclaude")
	projectDir := filepath.Join(claudeDir, "projects", ConvertToClaudeDirName(inst.ProjectPath))
	if err := os.MkdirAll(projectDir, 0o700); err != nil {
		t.Fatalf("mkdir project dir: %v", err)
	}
	transcript := filepath.Join(projectDir, issue3406ClaudeSessionID+".jsonl")
	issue3406Append(t, transcript, issue3406UserLine(t, "old prompt")+issue3406UserLine(t, "new prompt"))

	inst.mu.Lock()
	inst.ClaudeSessionID = issue3406ClaudeSessionID
	inst.LatestPrompt = "old prompt"
	inst.lastSessionMetaSync = time.Time{}
	inst.mu.Unlock()

	issue3406HookStatusPass(t, inst, issue3406ClaudeSessionID)

	inst.mu.RLock()
	got := inst.LatestPrompt
	inst.mu.RUnlock()
	if got != "new prompt" {
		t.Fatalf("LatestPrompt = %q, want %q (Antigravity dispatch starved the Claude refresh)", got, "new prompt")
	}
}

// One second after the last sync, the hook fast path syncs again only while
// the tool's own session ID is unknown, as the pane path does.
func TestIssue3406_HookMetaSync_IntervalMatchesPanePath(t *testing.T) {
	skipIfNoTmuxBinary(t)
	writePassTestConfig(t, issue3406DualToolConfig)
	t.Setenv("AGENT_DECK_HOME", "")
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), "claude-config"))

	const geminiID = "3406bbbb-0000-4000-8000-000000000002"
	cases := []struct {
		name     string
		tool     string
		hookID   string
		set      func(*Instance)
		wantSync bool
	}{
		{"claude unbound", "claude", "", func(*Instance) {}, true},
		{"claude bound", "claude", issue3406ClaudeSessionID, func(i *Instance) { i.ClaudeSessionID = issue3406ClaudeSessionID }, false},
		{"gemini unbound", "gemini", "", func(*Instance) {}, true},
		{"gemini bound", "gemini", geminiID, func(i *Instance) { i.GeminiSessionID = geminiID }, false},
		{"antigravity unbound", "antigravity", "", func(*Instance) {}, true},
		{"antigravity bound", "antigravity", "", func(i *Instance) { i.AntigravitySessionID = "ag-3406" }, false},
		// Rated by its Claude ID, as the pane path does: the unbound
		// Antigravity ID must not keep it at 500ms.
		{"dual tool claude bound", "agclaude", issue3406ClaudeSessionID, func(i *Instance) { i.ClaudeSessionID = issue3406ClaudeSessionID }, false},
		{"dual tool claude unbound", "agclaude", "", func(*Instance) {}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inst := startIssue3406PaneInstance(t, "test-interval-3406", tc.tool)
			last := time.Now().Add(-time.Second)
			inst.mu.Lock()
			tc.set(inst)
			inst.lastSessionMetaSync = last
			inst.mu.Unlock()
			issue3406HookStatusPass(t, inst, tc.hookID)
			inst.mu.RLock()
			synced := !inst.lastSessionMetaSync.Equal(last)
			inst.mu.RUnlock()
			if synced != tc.wantSync {
				t.Fatalf("synced 1s after the last sync = %v, want %v", synced, tc.wantSync)
			}
		})
	}
}
