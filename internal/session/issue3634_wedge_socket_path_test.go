package session

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// TestReviewWedgeAdviceUsesActualSocketPath is the confirm review's probe
// (b): tmux does not trim TMUX_TMPDIR, so with trailing whitespace in it the
// wedge warning must check the socket tmux really uses, find it present and
// advise no signal (#3634).
func TestReviewWedgeAdviceUsesActualSocketPath(t *testing.T) {
	tmp, err := os.MkdirTemp("", "review-wedge")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	base := filepath.Join(tmp, "socket dir ")
	if err := os.Mkdir(base, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMUX_TMPDIR", base)
	t.Setenv("TMUX", "")
	const name = "review-wedge"
	const socket = "review-wedge"
	call := func(args ...string) ([]byte, error) {
		return exec.Command("tmux", append([]string{"-L", socket}, args...)...).CombinedOutput()
	}
	if out, err := call("-f", "/dev/null", "new-session", "-d", "-s", name, "sleep 30"); err != nil {
		t.Fatalf("private session setup: %v: %s", err, out)
	}
	t.Cleanup(func() { _, _ = call("kill-session", "-t", "="+name) })
	out, err := call("display-message", "-p", "-t", "="+name, "#{socket_path}")
	if err != nil {
		t.Fatalf("actual socket path: %v: %s", err, out)
	}
	actual := strings.TrimSpace(string(out))
	if _, err := os.Lstat(actual); err != nil {
		t.Fatalf("actual socket must still exist: %v", err)
	}
	s := &tmux.Session{Name: name, SocketName: socket}
	if s.ServerPID() <= 0 {
		t.Fatal("could not read the private server's PID")
	}
	remedy := wedgeRemedyOnSocket(t, socket)
	t.Logf("actual socket: %q, checked path: %q", actual, tmux.SocketPathFor(socket))
	if strings.Contains(remedy, "kill -USR1") || strings.Contains(remedy, "is missing") {
		t.Fatalf("warning claimed the live socket was missing or advised a signal: %s", remedy)
	}
}
