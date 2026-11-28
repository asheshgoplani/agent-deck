package ui

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// One TUI status sweep reads config.toml a fixed number of times, not once
// or more per session. The hook feed (HookStatusTool) and the conductor
// clear-on-compact scan (IsClaudeCompatible) each read it for every session
// on every sweep before the sweep shared one StatusUpdatePass with them.
func TestBackgroundStatusUpdate_ReadsUserConfigOncePerSweep(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	watcher, err := session.NewStatusFileWatcher(nil)
	if err != nil {
		t.Fatalf("NewStatusFileWatcher: %v", err)
	}
	t.Cleanup(watcher.Stop)

	const n = 120
	tools := []string{"shell", "codex", "gemini", "claude"}
	h := &Home{hookWatcher: watcher}
	for i := 0; i < n; i++ {
		h.instances = append(h.instances, &session.Instance{
			ID: fmt.Sprintf("cfg%d", i), Tool: tools[i%len(tools)], GroupPath: "conductor",
			Status: session.StatusRunning,
		})
	}

	h.backgroundStatusUpdate() // warm caches outside the measured sweep
	before := session.UserConfigLoadCount()
	h.backgroundStatusUpdate()
	loads := session.UserConfigLoadCount() - before
	if loads > 3 {
		t.Fatalf("one status sweep over %d sessions read config.toml %d times, want at most 3 (once per sweep, not per session)", n, loads)
	}
}
