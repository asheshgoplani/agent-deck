package web

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Issue #3634, review blocker 3: the web terminal's has-session preflight
// must not report "session missing" when tmux's connect was refused while
// the socket file still stands. On macOS that is a busy server with every
// session alive; the right answer is an error the client can retry, not
// TMUX_SESSION_NOT_FOUND.
//
// Learn the owner from a real capture before substituting a refusing
// socket. Using the public capture path also lets this test run on the
// merge base, which lacks the PID registry.
func TestIssue3634_WebPreflightRefusalIsNotMissing(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	tmp, err := os.MkdirTemp("", "ad3634w")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	dir := filepath.Join(tmp, fmt.Sprintf("tmux-%d", os.Getuid()))
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMUX_TMPDIR", tmp)
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_PANE", "")
	const socket = "i3634w"
	path := filepath.Join(dir, socket)
	live := path
	run := func(args ...string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "tmux", append([]string{"-S", live, "-f", "/dev/null"}, args...)...)
		return cmd.Run()
	}
	var sessions []*tmux.Session
	for _, name := range []string{"work", "other"} {
		if err := run("new-session", "-d", "-x", "100", "-y", "30", "-s", name, "sleep 120"); err != nil {
			t.Fatalf("start private session %s: %v", name, err)
		}
		t.Cleanup(func() { _ = run("kill-session", "-t", "="+name) })
		sessions = append(sessions, &tmux.Session{Name: name, SocketName: socket})
	}
	if got := tmux.PrimePaneCaptures(sessions); got != len(sessions) {
		t.Fatalf("primed %d of %d private sessions", got, len(sessions))
	}
	if err := os.Rename(path, path+".live"); err != nil {
		t.Fatal(err)
	}
	live = path + ".live"

	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: path}); err != nil {
		t.Fatal(err)
	}

	exists, err := tmuxSessionExists("work", socket)
	if err == nil {
		t.Fatalf("tmuxSessionExists = (%v, nil) on a socket that refused the connect: "+
			"the web reports the session missing for a busy server (#3634)", exists)
	}
	if errors.Is(err, ErrTmuxSessionNotFound) {
		t.Fatalf("refused preflight mapped to ErrTmuxSessionNotFound: %v", err)
	}

	// Control: with no socket file at all, the session is missing.
	exists, err = tmuxSessionExists("work", "i3634w-none")
	if exists || err != nil {
		t.Fatalf("tmuxSessionExists with no socket file = (%v, %v), want (false, nil)", exists, err)
	}
}
