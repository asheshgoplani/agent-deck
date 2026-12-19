package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// countingTmuxOnPath puts a tmux wrapper first on PATH that logs each argv
// (one line per tmux process) and execs the real tmux. It returns a func
// reading the logged lines.
func countingTmuxOnPath(t *testing.T) func() []string {
	t.Helper()
	realTmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed")
	}
	dir := t.TempDir()
	logPath := filepath.Join(dir, "argv.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + logPath + "'\nexec '" + realTmux + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() []string {
		raw, _ := os.ReadFile(logPath)
		s := strings.TrimRight(string(raw), "\n")
		if s == "" {
			return nil
		}
		return strings.Split(s, "\n")
	}
}

// TestDaemonPassListsTmuxOnce is #3657: every notify-daemon pass started a
// `list-windows -a` client and a `list-panes -a` client to warm the shared
// tmux caches. It now takes one batched listing (the TUI's #3419 path), so
// a pass starts one fleet-wide tmux client, not two.
func TestDaemonPassListsTmuxOnce(t *testing.T) {
	const profile = "_test_3657_daemon_listing"
	d, storage := bootstrapDaemonProfile(t, profile)
	newDaemonPrompt(t, storage)

	// Only the listings are under test: keep per-session status probes out.
	original := updateInstanceStatus.Load()
	t.Cleanup(func() { updateInstanceStatus.Store(original) })
	updateInstanceStatus.Store(statusProbeFunc(func(*Instance) error { return nil }))

	argv := countingTmuxOnPath(t)
	fleetWide := func(lines []string) int {
		n := 0
		for _, l := range lines {
			if strings.Contains(l, "list-windows -a") || strings.Contains(l, "list-panes -a") {
				n++
			}
		}
		return n
	}

	const passes = 3
	for i := 0; i < passes; i++ {
		// Past the snapshot reuse age and the session cache TTL, as between
		// two real passes.
		time.Sleep(2100 * time.Millisecond)
		d.passTmuxRefreshedAt = time.Time{}
		d.syncProfile(profile)
	}
	lines := argv()
	if got := fleetWide(lines); got != passes {
		t.Fatalf("%d daemon passes started %d fleet-wide tmux listings, want %d (one per pass)\n%s",
			passes, got, passes, strings.Join(lines, "\n"))
	}
}
