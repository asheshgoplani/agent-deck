package ui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/testutil"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Issue #3634, review blocker 3: Enter on a session whose tmux server
// refused the existence probe (on macOS: a busy server, every session on it
// alive) must not "restart" the session. A restart replaces a running agent
// with a new one; the refusal says nothing about the session, so the attach
// shows a message to try again instead. Only a definite absence restarts.
//
// A bound socket refuses every connect. Record a private server's PID
// to model the earlier capture needed on hosts without /proc/net/unix.

func refusingTmuxSocketForUI(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	tmp, err := os.MkdirTemp("", "ad3634u")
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
	const socket = "i3634u"
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: filepath.Join(dir, socket)}); err != nil {
		t.Fatal(err)
	}
	tmux.RecordServerPID(socket, testutil.PrivateTmuxServerPID(t))
	tmux.ResetSocketSessionCacheForTest()
	t.Cleanup(tmux.ResetSocketSessionCacheForTest)
	return socket
}

func TestIssue3634_AttachAfterRefusedProbeDoesNotRestart(t *testing.T) {
	socket := refusingTmuxSocketForUI(t)
	for _, embedded := range []bool{false, true} {
		name := "classic"
		if embedded {
			name = "embedded"
		}
		t.Run(name, func(t *testing.T) {
			inst := session.NewInstanceWithTool("refused-attach", t.TempDir(), "claude")
			ts := tmux.NewSession("refused-attach", inst.ProjectPath)
			ts.SocketName = socket
			inst.SetTmuxSessionForTest(ts)
			home := newTestHomeWithItems(100, 30, []session.Item{{Type: session.ItemTypeSession, Session: inst}})
			home.embeddedLayout = embedded
			home.instances = []*session.Instance{inst}
			home.instanceByID = map[string]*session.Instance{inst.ID: inst}
			home.cursor = 0

			_ = home.attachSelectedItem()
			if _, restarting := home.resumingSessions[inst.ID]; restarting {
				t.Fatal("attach restarted a session whose tmux server refused the existence probe: " +
					"a busy server's live session would be replaced (#3634)")
			}
			if home.err == nil || !strings.Contains(strings.ToLower(home.err.Error()), "try again") {
				t.Fatalf("attach after a refused probe set err = %v, want a message to try again (#3634)", home.err)
			}
		})
	}
}
