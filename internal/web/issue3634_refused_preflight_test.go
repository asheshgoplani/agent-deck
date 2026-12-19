package web

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/testutil"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Issue #3634, review blocker 3: the web terminal's has-session preflight
// must not report "session missing" when tmux's connect was refused while
// the socket file still stands. On macOS that is a busy server with every
// session alive; the right answer is an error the client can retry, not
// TMUX_SESSION_NOT_FOUND.
//
// A bound socket refuses every connect. Record a private server's PID
// to model the earlier capture needed on hosts without /proc/net/unix.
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
	const socket = "i3634w"
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: filepath.Join(dir, socket)}); err != nil {
		t.Fatal(err)
	}
	tmux.RecordServerPID(socket, testutil.PrivateTmuxServerPID(t))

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
