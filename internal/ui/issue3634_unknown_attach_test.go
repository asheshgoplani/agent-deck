package ui

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// leftoverTmuxSocketForUI is the socket file of a server that died, in a
// process that never talked to it and has no kernel socket table.
func leftoverTmuxSocketForUI(t *testing.T) string {
	t.Helper()
	// A line break makes the kernel socket listing inconclusive on Linux too.
	tmp, err := os.MkdirTemp("", "ad\n3634l")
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
	const socket = "i3634l"
	l, err := net.Listen("unix", filepath.Join(dir, socket))
	if err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = l.Close()

	tmux.ResetSocketSessionCacheForTest()
	t.Cleanup(tmux.ResetSocketSessionCacheForTest)
	return socket
}

func unknownAttachHome(t *testing.T, embedded bool) (*Home, *session.Instance) {
	t.Helper()
	inst := session.NewInstanceWithTool("unknown-attach", t.TempDir(), "claude")
	ts := tmux.NewSession("unknown-attach", inst.ProjectPath)
	ts.SocketName = leftoverTmuxSocketForUI(t)
	inst.SetTmuxSessionForTest(ts)
	home := newTestHomeWithItems(100, 30, []session.Item{{Type: session.ItemTypeSession, Session: inst}})
	home.embeddedLayout = embedded
	home.instances = []*session.Instance{inst}
	home.instanceByID = map[string]*session.Instance{inst.ID: inst}
	home.cursor = 0
	return home, inst
}

// Enter must not restart a session that may be alive on a busy server. It
// says so, with the key that works (#3634).
func TestIssue3634_UnknownServerEnterAsksForRestartKey(t *testing.T) {
	for _, embedded := range []bool{false, true} {
		t.Run(fmt.Sprintf("embedded=%v", embedded), func(t *testing.T) {
			home, inst := unknownAttachHome(t, embedded)
			_ = home.attachSelectedItem()
			if _, restarting := home.resumingSessions[inst.ID]; restarting {
				t.Error("Enter restarted a session whose server may only be busy")
			}
			want := "tmux isn't answering right now, it may just be busy. Try again; if it stays that way, press R to restart the session."
			if home.err == nil || home.err.Error() != want {
				t.Errorf("message = %v, want %q", home.err, want)
			}
		})
	}
	t.Run("rebound key", func(t *testing.T) {
		home, _ := unknownAttachHome(t, false)
		home.setHotkeys(resolveHotkeys(map[string]string{hotkeyRestart: "ctrl+y"}))
		_ = home.attachSelectedItem()
		if home.err == nil || !strings.Contains(home.err.Error(), home.actionKey(hotkeyRestart)) || strings.Contains(home.err.Error(), "press R ") {
			t.Errorf("message does not name the user's own restart key: %v", home.err)
		}
	})
}

// The way out works the first time.
func TestIssue3634_UnknownServerRestartKeyRestarts(t *testing.T) {
	home, inst := unknownAttachHome(t, false)
	_, cmd := home.handleMainKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'R'}})
	if started, ok := home.resumingSessions[inst.ID]; cmd == nil || !ok || time.Since(started) > time.Minute {
		t.Errorf("R did not restart the session (err %v)", home.err)
	}
}
