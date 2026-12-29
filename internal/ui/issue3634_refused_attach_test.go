package ui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"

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
	// Use a real private server for the earlier successful capture. Redirect
	// only the capture client so the refusing socket keeps its original inode.
	bin, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(tmp, "capture.sock")
	run := func(args ...string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return exec.CommandContext(ctx, bin, append([]string{"-S", live, "-f", "/dev/null"}, args...)...).Run()
	}
	var panes []*tmux.Session
	for _, name := range []string{"work", "other"} {
		if err := run("new-session", "-d", "-s", name, "sleep 120"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = run("kill-session", "-t", "="+name) })
		panes = append(panes, &tmux.Session{Name: name, SocketName: socket})
	}
	t.Setenv("AD_CAPTURE_TMUX", bin)
	t.Setenv("AD_CAPTURE_SOCKET", live)
	client := filepath.Join(tmp, "capture-client")
	const script = `#!/bin/sh
[ "$1" = "-u" ] && shift
[ "$1" = "-L" ] && [ "$2" = "i3634u" ] || exit 2
shift 2
exec "$AD_CAPTURE_TMUX" -u -S "$AD_CAPTURE_SOCKET" "$@"
`
	if err := os.WriteFile(client, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	tmux.SetSocketBinaries(map[string]string{socket: client})
	t.Cleanup(func() { tmux.SetSocketBinaries(nil) })
	got := tmux.PrimePaneCaptures(panes)
	tmux.SetSocketBinaries(nil)
	if got != len(panes) {
		t.Fatalf("primed %d of %d panes", got, len(panes))
	}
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
