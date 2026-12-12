package tmux

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Regression for #2214: every pane inherited the tmux SERVER's cwd instead of
// the session's project directory on affected tmux builds (a server started
// in a since-removed worktree killed every spawn). The fix makes the pane's
// own command assert its directory (`cd -- <dir> &&`) rather than trusting
// tmux's `-c` alone. Linux tmux honours `-c` even on a poisoned server, so the
// bug cannot be reproduced with a real poisoned server here; instead a `tmux`
// shim on PATH drops the tmux-level `-c <dir>` argument, which is exactly
// "the server ignored -c". Every spawn path must still land in the directory.
func TestRegression_Issue2214_PaneAssertsOwnCwdWhenTmuxIgnoresDashC(t *testing.T) {
	skipIfNoTmuxBinary(t)
	realTmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not available")
	}
	shDir := t.TempDir()
	shim := filepath.Join(shDir, "tmux")
	script := fmt.Sprintf(`#!/bin/sh
# Drop the first "-c <dir>" pair (tmux's own start-directory flag), keep the
# pane command's "bash -c ..." intact.
real=%q
first=1
skip=0
for a in "$@"; do
  shift
  if [ "$skip" = 1 ]; then skip=0; continue; fi
  if [ "$a" = "-c" ] && [ "$first" = 1 ]; then first=0; skip=1; continue; fi
  set -- "$@" "$a"
done
exec "$real" "$@"
`, realTmux)
	if err := os.WriteFile(shim, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	waitFor := func(t *testing.T, marker string) string {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if data, err := os.ReadFile(marker); err == nil && strings.TrimSpace(string(data)) != "" {
				return strings.TrimSpace(string(data))
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("pane never wrote %s", marker)
		return ""
	}
	same := func(t *testing.T, want, got string) {
		t.Helper()
		w, _ := filepath.EvalSymlinks(want)
		g, _ := filepath.EvalSymlinks(got)
		if w != g {
			t.Fatalf("pane process ran in %q, want the session directory %q", got, want)
		}
	}

	t.Run("initial process", func(t *testing.T) {
		socket := privateSocketName2214(t)
		workDir := t.TempDir()
		marker := filepath.Join(t.TempDir(), "pwd.out")
		t.Setenv("PATH", shDir+string(os.PathListSeparator)+os.Getenv("PATH"))

		s := &Session{Name: "agentdeck_2214_shim_init", SocketName: socket, WorkDir: workDir, RunCommandAsInitialProcess: true}
		if err := s.Start("/bin/sh -c 'pwd > " + marker + "; sleep 5'"); err != nil {
			t.Fatalf("Start: %v", err)
		}
		t.Cleanup(func() { _ = s.Kill() })
		same(t, workDir, waitFor(t, marker))
	})

	for _, kind := range []string{"NewShellWindow", "SplitShellPane"} {
		t.Run(kind, func(t *testing.T) {
			socket := privateSocketName2214(t)
			if out, err := exec.Command("tmux", "-L", socket, "new-session", "-d", "-s", "seed", "-x", "120", "-y", "40", "sleep", "300").CombinedOutput(); err != nil {
				t.Fatalf("seed session: %v: %s", err, out)
			}
			workDir := t.TempDir()
			marker := filepath.Join(t.TempDir(), "pwd.out")
			shellScript := filepath.Join(t.TempDir(), "recordshell")
			if err := os.WriteFile(shellScript, []byte("#!/bin/sh\npwd > "+marker+"\nsleep 5\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("SHELL", shellScript)
			t.Setenv("PATH", shDir+string(os.PathListSeparator)+os.Getenv("PATH"))

			s := &Session{Name: "seed", SocketName: socket}
			switch kind {
			case "NewShellWindow":
				err = s.NewShellWindow(workDir)
			default:
				err = s.SplitShellPane(workDir)
			}
			if err != nil {
				t.Fatalf("%s: %v", kind, err)
			}
			same(t, workDir, waitFor(t, marker))
		})
	}
}
