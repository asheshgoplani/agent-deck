package tmux

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Codex round 3 asked whether the raw workDir inside the start command
// (`bash -c 'cd -- "<workDir>" && <cmd>'`, from cwdAssertCommand) could still
// be format-expanded by tmux. It cannot: tmux format-expands the -c start
// directory but hands the command argv to execvp untouched. This test proves
// it on a private tmux server (its own -S socket, TMUX and TMUX_PANE unset),
// never the developer's server.
//
// The folder name carries a plain format, #{session_name}, next to a #() job.
// Both go through the same format pass, but #{session_name} needs no job, so
// whether expansion happened is read back deterministically from the pane's
// directory: expanded, "p#{session_name}..." becomes "pctl" (a real folder
// here); literal, it stays as written. The #() marker is checked too, but
// some tmux builds run format jobs late or not at all without a client, so
// it is never the only proof.
//
//  1. Positive control: the raw path as new-window -c IS expanded.
//  2. The real start command (escaped -c, raw path inside its bash -c
//     argument) runs in the literal folder and runs no job.
//  3. The same bash -c argv, given to new-window, runs in the literal folder.

func privateTmux(t *testing.T, sock string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("tmux", append([]string{"-S", sock}, args...)...)
	env := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "TMUX=") || strings.HasPrefix(kv, "TMUX_PANE=") {
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = env
	return cmd
}

// waitForPath polls for path for up to d, poking the private server each
// round so a finished #() job is reaped.
func waitForPath(t *testing.T, sock, path string, d time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		_ = privateTmux(t, sock, "list-sessions").Run()
		time.Sleep(100 * time.Millisecond)
	}
	_, err := os.Stat(path)
	return err == nil
}

func readRealPath(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(string(b))
	if err != nil {
		t.Fatalf("pane PWD %q: %v", b, err)
	}
	return real
}

func TestStartCommand_RawWorkDirInCommandIsNotFormatExpanded(t *testing.T) {
	requireTmux(t)
	pinInitialWindowSize(t, 120, 40, true)

	base := t.TempDir()
	// A short socket path: unix socket paths are limited to ~100 bytes.
	sockDir, err := os.MkdirTemp("", "rs1s")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "s")
	t.Cleanup(func() {
		for _, name := range []string{"ctl", "rs1"} {
			_ = privateTmux(t, sock, "kill-session", "-t", name).Run()
		}
	})

	marker := filepath.Join(base, "pwned")
	// The payload cannot contain '/', so it names the marker through an
	// environment variable that the private tmux server inherits.
	t.Setenv("RS1_MARKER", marker)
	dir := filepath.Join(base, `p#{session_name}#(touch "$RS1_MARKER")`)
	expandedCtl := filepath.Join(base, "pctl")
	for _, d := range []string{dir, expandedCtl} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
	}
	literal, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	wantExpanded, err := filepath.EvalSymlinks(expandedCtl)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Positive control: tmux expands a raw -c.
	if out, err := privateTmux(t, sock, "new-session", "-d", "-s", "ctl", "sleep 120").CombinedOutput(); err != nil {
		t.Fatalf("control new-session: %v: %s", err, out)
	}
	pwd1 := filepath.Join(base, "pwd1")
	if out, err := privateTmux(t, sock, "new-window", "-t", "ctl", "-c", dir,
		"printf %s \"$PWD\" > "+pwd1+"; sleep 30").CombinedOutput(); err != nil {
		t.Fatalf("control new-window: %v: %s", err, out)
	}
	if !waitForPath(t, sock, pwd1, 8*time.Second) {
		t.Fatalf("control pane never ran")
	}
	if got := readRealPath(t, pwd1); got != wantExpanded {
		t.Fatalf("positive control: raw -c ran in %q, want the expanded %q; this setup cannot show the fix matters", got, wantExpanded)
	}
	_ = waitForPath(t, sock, marker, 3*time.Second) // let a late job land before the negative checks
	_ = os.Remove(marker)

	// 2. The real start command: escaped -c, raw path inside `bash -c`.
	pwd2 := filepath.Join(base, "pwd2")
	s := &Session{Name: "rs1", LaunchAs: "direct", RunCommandAsInitialProcess: true}
	launcher, args := s.startCommandSpec(dir, "printf %s \"$PWD\" > "+pwd2+"; sleep 30")
	if launcher != "tmux" {
		t.Fatalf("launcher = %q, want tmux (direct launch)", launcher)
	}
	var bashArgv []string
	for i, a := range args {
		if a == "-c" && i > 0 && strings.HasSuffix(args[i-1], "bash") && i+1 < len(args) {
			bashArgv = args[i-1 : i+2]
			break
		}
	}
	if len(bashArgv) != 3 || !strings.Contains(bashArgv[2], "cd -- ") || !strings.Contains(bashArgv[2], `p#{session_name}#(touch "$RS1_MARKER")`) {
		t.Fatalf("start command no longer carries the raw path in its bash -c argument; update this test: %q", args)
	}
	if out, err := privateTmux(t, sock, args...).CombinedOutput(); err != nil {
		t.Fatalf("start: %v: %s\nargs: %q", err, out, args)
	}
	if !waitForPath(t, sock, pwd2, 8*time.Second) {
		t.Fatalf("start command never ran: its cd to the literal folder failed or it was expanded")
	}
	if got := readRealPath(t, pwd2); got != literal {
		t.Fatalf("start command ran in %q, want the literal %q", got, literal)
	}

	// 3. The same bash -c argv through new-window, next to the control.
	pwd3 := filepath.Join(base, "pwd3")
	argv3 := []string{bashArgv[0], bashArgv[1], strings.Replace(bashArgv[2], pwd2, pwd3, 1)}
	nw := append([]string{"new-window", "-t", "ctl", "-c", FormatLiteral(dir)}, argv3...)
	if out, err := privateTmux(t, sock, nw...).CombinedOutput(); err != nil {
		t.Fatalf("new-window with the start argv: %v: %s", err, out)
	}
	if !waitForPath(t, sock, pwd3, 8*time.Second) {
		t.Fatalf("new-window command never ran")
	}
	if got := readRealPath(t, pwd3); got != literal {
		t.Fatalf("new-window with the start argv ran in %q, want the literal %q", got, literal)
	}

	if waitForPath(t, sock, marker, 2*time.Second) {
		t.Fatalf("a #() job from the start command ran: %s exists", marker)
	}
}
