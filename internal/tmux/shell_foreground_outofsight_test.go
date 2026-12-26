package tmux

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// noSuchPID is above any pid the kernel hands out, so /proc never has it.
const noSuchPID = "2147483646"

// fakeTmuxOutOfSight puts a tmux on PATH that answers display-message the
// way a real server answers a caller in another PID namespace (a sandbox, a
// container): the pane's pid, and the server's own, name nothing in the
// caller's /proc. front is the program the server reports in front of the
// pane.
func fakeTmuxOutOfSight(t *testing.T, serverPID, front string) *PinnedPane {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the pane's processes are read from /proc")
	}
	dir := t.TempDir()
	script := `#!/bin/sh
for format; do :; done
printf '%s\n' "$format" | sed \
	-e "s|#{pane_pid}|` + noSuchPID + `|g" \
	-e "s|#{pane_tty}|/dev/pts/99|g" \
	-e "s|#{pane_dead}|0|g" \
	-e "s|#{pid}|` + serverPID + `|g" \
	-e "s|#{pane_current_command}|` + front + `|g"
`
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return &PinnedPane{s: &Session{Name: "out-of-sight", SocketName: "agent-deck-out-of-sight-test"}, id: "%1"}
}

// A sender in a sandbox cannot read the pane's processes, but the tmux
// server names the program in front of the pane. The agent there is running:
// the send must not be refused.
func TestForegroundShell_PaneOutOfSight_AgentInFront(t *testing.T) {
	for _, tc := range []struct{ family, front string }{
		{"claude", "claude"},
		{"codex", "codex"},
		{"codex", "codex-x86_64-unknown-linux-musl"},
		{"antigravity", "agy"},
	} {
		pane := fakeTmuxOutOfSight(t, noSuchPID, tc.front)
		shell, err := pane.ForegroundShell(tc.family)
		if err != nil || shell != "" {
			t.Errorf("%s with %s in front: ForegroundShell = %q, %v; want no shell and no error", tc.family, tc.front, shell, err)
		}
	}
}

// Anything but the agent in front may be a shell that took over or a
// program it started: from the sandbox that cannot be told, so it stays an
// error and nothing is typed.
func TestForegroundShell_PaneOutOfSight_NotTheAgent(t *testing.T) {
	for _, front := range []string{"bash", "zsh", "nano", "ssh", "node", "claude-usage"} {
		pane := fakeTmuxOutOfSight(t, noSuchPID, front)
		shell, err := pane.ForegroundShell("claude")
		if err == nil {
			t.Errorf("%s in front of an unseen pane: ForegroundShell = %q, nil; want an error", front, shell)
		} else if !strings.Contains(err.Error(), front) {
			t.Errorf("%s in front of an unseen pane: error %q does not name it", front, err)
		}
	}
}

// With the tmux server in this process table, a pane pid that is not there
// has ended: tmux's word for the program in front is not taken.
func TestForegroundShell_PaneGone_ServerInSight(t *testing.T) {
	pane := fakeTmuxOutOfSight(t, strconv.Itoa(os.Getpid()), "claude")
	if shell, err := pane.ForegroundShell("claude"); err == nil {
		t.Errorf("pane process gone, server in sight: ForegroundShell = %q, nil; want an error", shell)
	}
}
