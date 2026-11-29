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

	// Positive half: tmux took new-session's -c as written. session_path is
	// tmux's own record of that -c; an unescaped one would hold the
	// expansion (".../p" plus the job's output), not the folder. The pane
	// cwd check below cannot show this on its own: every pane's shell cds
	// into the literal folder itself (cwdAssertCommand). The new-window and
	// split-window -c values are pinned at argv level by
	// TestShellWindowAndSplit_EscapeFormatInWorkDir.
	sp, err := exec.Command("tmux", "-L", socket, "display-message", "-p", "-t", "rs1", "#{session_path}").Output()
	if err != nil {
		t.Fatalf("display-message: %v", err)
	}
	if got := strings.TrimRight(string(sp), "\n"); got != dir {
		t.Errorf("session_path = %q, want the literal -c %q", got, dir)
	}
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

// TestShellWindowAndSplit_EscapeFormatInWorkDir pins the -c argument
// new-window and split-window get: the folder with every '#' doubled, so
// tmux takes it literally. A fake tmux records each call's argv.
func TestShellWindowAndSplit_EscapeFormatInWorkDir(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "argv.log")
	bin := filepath.Join(t.TempDir(), "tmux")
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do printf '%s\\0' \"$a\" >> \"$RS_ARGV_LOG\"; done\n" +
		"printf 'END\\0' >> \"$RS_ARGV_LOG\"\n" +
		"case \" $* \" in *' -V '*) echo 'tmux 3.6a';; *' new-window '*) echo '@7';; esac\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil { // #nosec G306 -- test helper must be executable
		t.Fatal(err)
	}
	t.Setenv("RS_ARGV_LOG", logPath)
	setSocketBinariesForTest(t, map[string]string{"rsargv": bin})

	const dir = "/tmp/p#(touch x)#{session_name}"
	const want = "/tmp/p##(touch x)##{session_name}"
	s := &Session{Name: "rs1", SocketName: "rsargv"}
	if err := s.NewShellWindow(dir); err != nil {
		t.Fatalf("NewShellWindow: %v", err)
	}
	if err := s.SplitShellPane(dir); err != nil {
		t.Fatalf("SplitShellPane: %v", err)
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	var call []string
	for _, a := range strings.Split(string(raw), "\x00") {
		if a != "END" {
			call = append(call, a)
			continue
		}
		for i, verb := range call {
			if verb != "new-window" && verb != "split-window" {
				continue
			}
			got := ""
			for j := i + 1; j+1 < len(call); j++ {
				if call[j] == "-c" {
					got = call[j+1]
					break
				}
			}
			if got != want {
				t.Errorf("%s -c = %q, want %q (argv %q)", verb, got, want, call)
			}
			seen[verb] = true
			break
		}
		call = nil
	}
	if !seen["new-window"] || !seen["split-window"] {
		t.Fatalf("fake tmux did not see both calls: %v\n%q", seen, raw)
	}
}
