package tmux

import (
	"os"
	"path/filepath"
	"testing"
)

// r3 probe A: kernel table hidden (macOS), refusing socket, recorded server
// pid is ALIVE, but its command name cannot be read (ps timed out / failed).
// That is indeterminate; does it read "not held" (=> absent => stopped/restart)?
func TestIssue3634_NameUnreadableLivePID_ReadsHeld(t *testing.T) {
	refusingSocketOwnerPID = privateTmuxServerPID(t)
	t.Cleanup(func() { refusingSocketOwnerPID = 0 })
	hideKernelSocketTable(t)
	old := processCommandName
	processCommandName = func(int) (string, bool) { return "", false }
	t.Cleanup(func() { processCommandName = old })

	socket, path := refusingSocketOnly(t)
	held := socketFileHeld(path)
	resetSocketHeldCacheForTest()
	s := &Session{Name: "agentdeck_refused_0123abcd", SocketName: socket}
	st := s.ExistsState()
	resetSocketHeldCacheForTest()
	names, err := ListSessionNamesOnSocket(socket)
	t.Logf("held=%v ExistsState=%v listing=%v err=%v serverless=%v", held, st, names, err, socketProvenServerless(socket))
	if !held || st != LivenessIndeterminate || err == nil {
		t.Fatal("live recorded pid with unreadable name read as no server (fails unsafe)")
	}
}

// r3 probe B: TMUX_TMPDIR reaches the socket dir through a symlink (macOS:
// /var -> /private/var). tmux prints the realpath; the pid is recorded under
// the unresolved path.
func TestIssue3634_SymlinkedTmpdirPIDKey(t *testing.T) {
	refusingSocketOwnerPID = privateTmuxServerPID(t)
	t.Cleanup(func() { refusingSocketOwnerPID = 0 })
	hideKernelSocketTable(t)
	socket, path := refusingSocketOnly(t)
	real := os.Getenv("TMUX_TMPDIR")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	forgetServerPIDForTest(path)
	t.Setenv("TMUX_TMPDIR", link)
	RecordServerPID(socket, refusingSocketOwnerPID)
	t.Cleanup(func() { forgetServerPIDForTest(SocketPathFor(socket)) })
	ResetSocketSessionCacheForTest()
	resetSocketHeldCacheForTest()
	s := &Session{Name: "agentdeck_refused_0123abcd", SocketName: socket}
	st := s.ExistsState()
	t.Logf("recorded under %s; real %s; ExistsState=%v", SocketPathFor(socket), path, st)
	if st != LivenessIndeterminate {
		t.Fatal("symlinked TMUX_TMPDIR: recorded pid not found for tmux's realpath; refusal read as no server")
	}
}

// TestProcessTmuxState_Unknown: a live pid whose name cannot be read is
// unknown, not "not tmux"; ProcessIsTmux (used for signal advice) stays false.
func TestProcessTmuxState_Unknown(t *testing.T) {
	pid := privateTmuxServerPID(t)
	old := processCommandName
	processCommandName = func(int) (string, bool) { return "", false }
	t.Cleanup(func() { processCommandName = old })
	if got := processTmuxState(pid); got != processStateUnknown {
		t.Errorf("unreadable name: state = %v, want unknown", got)
	}
	if ProcessIsTmux(pid) {
		t.Error("ProcessIsTmux must be false when the name is unknown")
	}
	if got := processTmuxState(goneProcessPID(t)); got != processStateNotTmux {
		t.Errorf("gone pid: state = %v, want not tmux", got)
	}
}

func TestProcessIsTmux_RequiresServerName(t *testing.T) {
	old := processCommandName
	t.Cleanup(func() { processCommandName = old })
	for _, name := range []string{"tmux-helper", "tmux: client", "tmuxinator"} {
		processCommandName = func(int) (string, bool) { return name, true }
		if ProcessIsTmux(os.Getpid()) {
			t.Errorf("%q must not receive signal advice", name)
		}
	}
}
