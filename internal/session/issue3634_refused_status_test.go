package session

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/testutil"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Issue #3634, review blocker 3: on macOS a busy tmux server refuses
// connects to its socket while every session on it is alive. A status pass
// that meets that refusal knows nothing about the session, so it must keep
// the row's last status: flipping it to stopped or error shows live work as
// dead, and the attach path then "restarts" a session that is still running.
//
// A bound socket refuses every connect. Record a private server's PID
// to model the earlier capture needed on hosts without /proc/net/unix.

// refusingTmuxSocket points TMUX_TMPDIR at a fresh private directory and
// leaves a socket file there that refuses every connect, at the path tmux
// resolves for the returned socket name.
func refusingTmuxSocket(t *testing.T) (socket, path string) {
	t.Helper()
	skipIfNoTmuxBinary(t)
	tmp, err := os.MkdirTemp("", "ad3634s")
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
	socket = "i3634s"
	path = filepath.Join(dir, socket)
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: path}); err != nil {
		t.Fatal(err)
	}
	tmux.RecordServerPID(socket, testutil.PrivateTmuxServerPID(t))
	tmux.ResetSocketSessionCacheForTest()
	t.Cleanup(tmux.ResetSocketSessionCacheForTest)
	return socket, path
}

func TestIssue3634_RefusedProbeKeepsRunningStatus(t *testing.T) {
	socket, path := refusingTmuxSocket(t)
	for _, pass := range []struct {
		name string
		pass *StatusUpdatePass
	}{{"no pass", nil}, {"status pass", &StatusUpdatePass{}}} {
		t.Run(pass.name, func(t *testing.T) {
			inst := NewInstanceWithTool("refused-"+pass.name, t.TempDir(), "claude")
			inst.tmuxSession.SocketName = socket
			inst.mu.Lock()
			inst.Status = StatusRunning
			inst.lastStartTime = time.Now().Add(-time.Minute) // past the start grace
			inst.LastStartedAt = inst.lastStartTime
			inst.mu.Unlock()

			if err := pass.pass.UpdateStatus(inst); err != nil {
				t.Fatal(err)
			}
			if got := inst.GetStatusThreadSafe(); got != StatusRunning {
				t.Fatalf("status = %q after a has-session refused by %s, want %q kept: "+
					"a refused connect to a busy server is not a dead session (#3634)", got, path, StatusRunning)
			}
		})
	}
}
