package session

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writePassTestConfig points HOME at a fresh dir and writes config.toml
// there, returning its path. The cache is cleared before and after.
func writePassTestConfig(t *testing.T, body string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	dir := filepath.Join(home, ".agent-deck")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

// rewritePassTestConfig replaces config.toml and moves its mtime forward, so
// the change is visible on filesystems with coarse mtimes.
func rewritePassTestConfig(t *testing.T, path, body string, bump time.Duration) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}
	at := time.Now().Add(bump)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
}

// A status pass reads config.toml once, however many sessions it refreshes.
// It used to read it (path resolution plus a stat of config.toml) several
// times per session through IsClaudeCompatible, IsCodexCompatible,
// HookStatusTool and the shell indicator check, about a fifth of the pass's
// own CPU with hundreds of sessions. The verdicts must stay the ones a plain
// UpdateStatus (no pass, reads per call) reaches.
func TestStatusUpdatePass_ReadsUserConfigOncePerPass(t *testing.T) {
	skipIfNoTmuxBinary(t)
	writePassTestConfig(t, `[status]
shell_running_indicator = true

[tools.mycli]
command = "mycli"
compatible_with = "claude"
`)
	// No opencode: its session-ID sync shells out to the opencode CLI and
	// resolves the launcher per call; that subprocess, not the config read,
	// is its cost, and it is rate-limited separately.
	tools := []string{"shell", "claude", "codex", "mycli", "gemini", "pi"}
	statuses := []Status{StatusRunning, StatusIdle, StatusWaiting}
	var names []string
	for i := 0; i < len(tools)*len(statuses); i++ {
		names = append(names, fmt.Sprintf("spc-%d-%d", os.Getpid(), i))
	}
	socket := deadRowSocket(t, "cfg", names...)

	var withPass, plain []*Instance
	for i, name := range names {
		p, q := deadRowPairStatus(name, socket, tools[i%len(tools)], statuses[i/len(tools)])
		withPass, plain = append(withPass, p), append(plain, q)
	}
	for _, inst := range plain {
		_ = inst.UpdateStatus()
	}

	before := UserConfigLoadCount()
	var pass StatusUpdatePass
	for _, inst := range withPass {
		_ = pass.UpdateStatus(inst)
	}
	loads := UserConfigLoadCount() - before

	// One read for the pass. A little slack for a stray reader elsewhere in
	// the process; a per-session read would be at least len(names).
	if loads > 2 {
		t.Errorf("one status pass over %d sessions read config.toml %d times, want 1", len(names), loads)
	}
	for i := range withPass {
		requireSameVerdict(t, withPass[i], plain[i])
	}
}

// The pass pins the config it read, and the next pass reads the edited file:
// an edit to config.toml takes effect on the next status pass, as before.
func TestStatusUpdatePass_ConfigEditTakesEffectNextPass(t *testing.T) {
	path := writePassTestConfig(t, `[status]
shell_running_indicator = false

[tools.mycli]
command = "mycli"
compatible_with = "claude"
`)

	var first StatusUpdatePass
	if !first.IsClaudeCompatible("mycli") || first.IsCodexCompatible("mycli") {
		t.Fatalf("first pass: mycli should be claude-compatible")
	}
	if !first.HookStatusTool("mycli") {
		t.Fatalf("first pass: mycli should be a hook status tool")
	}
	if first.UserConfig().Status.ShellRunningIndicator {
		t.Fatalf("first pass: shell_running_indicator should be false")
	}

	rewritePassTestConfig(t, path, `[status]
shell_running_indicator = true

[tools.mycli]
command = "mycli"
compatible_with = "codex"
`, 2*time.Second)

	// Within the running pass the config it started with holds.
	if !first.IsClaudeCompatible("mycli") || first.UserConfig().Status.ShellRunningIndicator {
		t.Errorf("first pass changed its config mid-pass")
	}

	var next StatusUpdatePass
	if next.IsClaudeCompatible("mycli") || !next.IsCodexCompatible("mycli") {
		t.Errorf("next pass: mycli should be codex-compatible after the edit")
	}
	if !next.UserConfig().Status.ShellRunningIndicator {
		t.Errorf("next pass: shell_running_indicator should be true after the edit")
	}
	// The package functions (no pass) still read per call.
	if IsClaudeCompatible("mycli") || !IsCodexCompatible("mycli") {
		t.Errorf("package IsClaudeCompatible/IsCodexCompatible did not see the edit")
	}

	// Removing the custom tool is seen by the next pass too.
	rewritePassTestConfig(t, path, "", 4*time.Second)
	var third StatusUpdatePass
	if third.IsClaudeCompatible("mycli") || third.IsCodexCompatible("mycli") || third.HookStatusTool("mycli") {
		t.Errorf("third pass: mycli removed from config but still resolved as a custom tool")
	}
}

// The pass's answers match the package functions for every built-in tool
// and for custom tools, and a nil pass is the package function.
func TestStatusUpdatePass_ToolChecksMatchPackageFunctions(t *testing.T) {
	writePassTestConfig(t, `[tools.cl]
command = "cl"
compatible_with = "claude"

[tools.cx]
command = "cx"
compatible_with = "codex"

[tools.plain]
command = "plain"
`)
	tools := []string{"", "shell", "claude", "codex", "gemini", "opencode", "pi", "hermes", "kimi", "cursor", "antigravity", "cl", "cx", "plain", "missing"}
	var pass StatusUpdatePass
	var nilPass *StatusUpdatePass
	for _, tool := range tools {
		for _, p := range []*StatusUpdatePass{&pass, nilPass} {
			if got, want := p.IsClaudeCompatible(tool), IsClaudeCompatible(tool); got != want {
				t.Errorf("pass(nil=%v).IsClaudeCompatible(%q) = %v, want %v", p == nil, tool, got, want)
			}
			if got, want := p.IsCodexCompatible(tool), IsCodexCompatible(tool); got != want {
				t.Errorf("pass(nil=%v).IsCodexCompatible(%q) = %v, want %v", p == nil, tool, got, want)
			}
			if got, want := p.HookStatusTool(tool), HookStatusTool(tool); got != want {
				t.Errorf("pass(nil=%v).HookStatusTool(%q) = %v, want %v", p == nil, tool, got, want)
			}
			if got, want := shouldDebounceTmuxFlipForPass(p, tool), shouldDebounceTmuxFlipForTool(tool); got != want {
				t.Errorf("shouldDebounceTmuxFlipForPass(nil=%v, %q) = %v, want %v", p == nil, tool, got, want)
			}
		}
	}
}
