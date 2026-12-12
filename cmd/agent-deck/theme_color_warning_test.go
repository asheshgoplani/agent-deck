package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestStartupLogsIgnoredThemeColor boots the TUI with an invalid
// [theme_colors.dark] entry and waits for theme_color_ignored in debug.log.
// ui.InitTheme runs before logging.Init, so without the post-Init flush the
// startup warning goes to the discard logger and never reaches the file.
func TestStartupLogsIgnoredThemeColor(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess integration test in short mode")
	}
	tmpHome := t.TempDir()
	xdgConfigHome := filepath.Join(tmpHome, ".config")
	xdgDataHome := filepath.Join(tmpHome, ".local", "share")
	xdgCacheHome := filepath.Join(tmpHome, ".cache")
	if err := os.MkdirAll(filepath.Join(xdgCacheHome, "agent-deck"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgDir := filepath.Join(xdgConfigHome, "agent-deck")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := "theme = \"dark\"\n\n[theme_colors.dark]\ntext = \"#f0f0f0\"\ngreen = \"not-a-color\"\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	binPath := agentDeckBinaryAs(t, "agent-deck-test")

	// Same environment as TestLogCgroupIsolationDecision_WiredIntoBootstrap:
	// no outer tmux/agent-deck env, isolated HOME and XDG dirs, debug log on.
	// TMUX_TMPDIR stays: the package's test setup points it at an isolated
	// dir, so the binary never reaches the user's tmux server.
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "TMUX=") || strings.HasPrefix(kv, "TMUX_PANE=") ||
			strings.HasPrefix(kv, "AGENTDECK_") || strings.HasPrefix(kv, "HOME=") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env,
		"HOME="+tmpHome,
		"XDG_CONFIG_HOME="+xdgConfigHome,
		"XDG_DATA_HOME="+xdgDataHome,
		"XDG_CACHE_HOME="+xdgCacheHome,
		"AGENTDECK_DEBUG=1",
		"AGENTDECK_SKIP_UPDATE_CHECK=1",
		"AGENTDECK_PROFILE=test-theme-colors",
		"TERM=dumb",
		"AGENT_DECK_ALLOW_NO_TTY=1",
	)
	cmd := exec.Command(binPath)
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start binary: %v", err)
	}
	t.Cleanup(func() { terminateTUI(cmd) })

	// Wait for a line logged after logging.Init so a miss is not a slow boot.
	logPath := filepath.Join(xdgCacheHome, "agent-deck", "debug.log")
	deadline := time.Now().Add(20 * time.Second)
	var data []byte
	for time.Now().Before(deadline) {
		data, _ = os.ReadFile(logPath)
		if strings.Contains(string(data), "tmux cgroup isolation:") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(string(data), "tmux cgroup isolation:") {
		t.Fatalf("TUI did not reach logging.Init within 20s; debug.log:\n%s", data)
	}
	// The flush runs right after logging.Init; give lumberjack a moment.
	deadline = time.Now().Add(5 * time.Second)
	for !strings.Contains(string(data), "theme_color_ignored") && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		data, _ = os.ReadFile(logPath)
	}
	logs := string(data)
	if !strings.Contains(logs, "theme_color_ignored") || !strings.Contains(logs, "not-a-color") {
		t.Fatalf("startup did not log theme_color_ignored for green=not-a-color; debug.log:\n%s", logs)
	}
	if n := strings.Count(logs, "theme_color_ignored"); n != 1 {
		t.Errorf("theme_color_ignored logged %d times at startup, want 1", n)
	}
}
