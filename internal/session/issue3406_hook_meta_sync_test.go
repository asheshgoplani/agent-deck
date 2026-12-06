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

func issue3406HookSync(inst *Instance) (stopped bool) {
	var pass StatusUpdatePass
	inst.mu.Lock()
	defer inst.mu.Unlock()
	return inst.syncHookFastPathMetadataLocked(&pass)
}

// A custom tool that is both Claude-compatible (its command is claude) and
// Antigravity-compatible still gets its Claude prompt refreshed.
func TestIssue3406_HookMetaSync_DualToolRefreshesClaudePrompt(t *testing.T) {
	writePassTestConfig(t, issue3406DualToolConfig)
	claudeDir := filepath.Join(t.TempDir(), "claude-config")
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)

	var pass StatusUpdatePass
	if !pass.IsClaudeCompatible("agclaude") || !pass.IsAntigravityCompatible("agclaude") {
		t.Fatalf("agclaude should be both Claude- and Antigravity-compatible")
	}

	inst := NewInstanceWithTool("test-dual-3406", t.TempDir(), "shell")
	inst.Tool = "agclaude"
	inst.ClaudeSessionID = issue3406ClaudeSessionID
	inst.LatestPrompt = "old prompt"

	projectDir := filepath.Join(claudeDir, "projects", ConvertToClaudeDirName(inst.ProjectPath))
	if err := os.MkdirAll(projectDir, 0o700); err != nil {
		t.Fatalf("mkdir project dir: %v", err)
	}
	transcript := filepath.Join(projectDir, issue3406ClaudeSessionID+".jsonl")
	issue3406Append(t, transcript, issue3406UserLine(t, "old prompt")+issue3406UserLine(t, "new prompt"))

	if issue3406HookSync(inst) {
		t.Fatalf("sync reported stopped")
	}
	inst.mu.RLock()
	got := inst.LatestPrompt
	inst.mu.RUnlock()
	if got != "new prompt" {
		t.Fatalf("LatestPrompt = %q, want %q (Antigravity dispatch starved the Claude refresh)", got, "new prompt")
	}
}

// One second after the last sync, a sync runs only while the tool's own
// session ID is unknown, as on the pane path.
func TestIssue3406_HookMetaSync_IntervalMatchesPanePath(t *testing.T) {
	writePassTestConfig(t, issue3406DualToolConfig)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(t.TempDir(), "claude-config"))

	cases := []struct {
		name     string
		tool     string
		set      func(*Instance)
		wantSync bool
	}{
		{"claude unbound", "claude", func(*Instance) {}, true},
		{"claude bound", "claude", func(i *Instance) { i.ClaudeSessionID = issue3406ClaudeSessionID }, false},
		{"gemini unbound", "gemini", func(*Instance) {}, true},
		{"gemini bound", "gemini", func(i *Instance) { i.GeminiSessionID = "3406bbbb-0000-4000-8000-000000000002" }, false},
		{"antigravity unbound", "antigravity", func(*Instance) {}, true},
		{"antigravity bound", "antigravity", func(i *Instance) { i.AntigravitySessionID = "ag-3406" }, false},
		// Rated by its Claude ID, as the pane path does: the unbound
		// Antigravity ID must not keep it at 500ms.
		{"dual tool claude bound", "agclaude", func(i *Instance) { i.ClaudeSessionID = issue3406ClaudeSessionID }, false},
		{"dual tool claude unbound", "agclaude", func(*Instance) {}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inst := NewInstanceWithTool("test-interval-3406", t.TempDir(), "shell")
			inst.Tool = tc.tool
			tc.set(inst)
			last := time.Now().Add(-time.Second)
			inst.lastSessionMetaSync = last
			issue3406HookSync(inst)
			inst.mu.RLock()
			synced := !inst.lastSessionMetaSync.Equal(last)
			inst.mu.RUnlock()
			if synced != tc.wantSync {
				t.Fatalf("synced 1s after the last sync = %v, want %v", synced, tc.wantSync)
			}
		})
	}
}
