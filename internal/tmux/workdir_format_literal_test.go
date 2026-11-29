package tmux

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// tmux format-expands the -c start directory of new-session, new-window and
// split-window, so a "#(cmd)" in a project folder or worktree path ran cmd
// when the session (or a shell pane in it) started. Every -c must reach tmux
// with '#' doubled so the path is taken literally.

func TestStartCommandSpec_EscapesFormatInWorkDir(t *testing.T) {
	pinInitialWindowSize(t, 120, 40, true)
	s := &Session{Name: "agentdeck_rs1_1234abcd", LaunchAs: "direct"}
	_, args := s.startCommandSpec("/tmp/p#(touch x)", "")
	got := ""
	for i, a := range args {
		if a == "-c" && i+1 < len(args) {
			got = args[i+1]
			break
		}
	}
	if want := "/tmp/p##(touch x)"; got != want {
		t.Fatalf("new-session -c = %q, want %q (args: %v)", got, want, args)
	}
}

func TestWorkDirFormatJobDoesNotRun(t *testing.T) {
	requireTmux(t)
	pinInitialWindowSize(t, 120, 40, true)

	base := t.TempDir()
	marker := filepath.Join(base, "pwned")
	// The payload cannot contain '/', so it names the marker through an
	// environment variable inherited by the tmux server.
	t.Setenv("RS1_MARKER", marker)
	dir := filepath.Join(base, `p#(touch "$RS1_MARKER")`)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	socket := fmt.Sprintf("rs%x", sha256.Sum256([]byte(t.Name())))[:14]
	_ = exec.Command("tmux", "-L", socket, "kill-server").Run()
	t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-server").Run() })

	s := &Session{Name: "rs1", SocketName: socket, LaunchAs: "direct", RunCommandAsInitialProcess: true}
	launcher, args := s.startCommandSpec(dir, "sleep 30")
	if out, err := exec.Command(launcher, args...).CombinedOutput(); err != nil {
		t.Fatalf("start: %v: %s\nargs: %v", err, out, args)
	}
	if err := s.NewShellWindow(dir); err != nil {
		t.Fatalf("NewShellWindow: %v", err)
	}
	if err := s.SplitShellPane(dir); err != nil {
		t.Fatalf("SplitShellPane: %v", err)
	}

	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(marker); err == nil {
			t.Fatalf("#(...) in the -c workdir ran a command: %s exists", marker)
		}
		time.Sleep(50 * time.Millisecond)
	}

	// Positive half: tmux took each -c as written. The session's pane, the
	// shell window and the split pane all run in the literal directory, so
	// each of the three -c sites reached tmux escaped (an unescaped one
	// would expand to a different path and fail the cwd assertion).
	want, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	out, err := exec.Command("tmux", "-L", socket, "list-panes", "-s", "-t", "rs1", "-F", "#{pane_current_path}").Output()
	if err != nil {
		t.Fatalf("list-panes: %v", err)
	}
	paths := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(paths) != 3 {
		t.Fatalf("want 3 panes (session, shell window, split), got %d: %q", len(paths), out)
	}
	for _, p := range paths {
		if p != want {
			t.Errorf("pane cwd = %q, want the literal %q", p, want)
		}
	}
}
