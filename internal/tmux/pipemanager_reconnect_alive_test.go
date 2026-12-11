package tmux

import (
	"context"
	"syscall"
	"testing"
	"time"
)

// TestPipeManager_ReconnectAfterPipeDeathLeavesAlivePipe covers issue #3419
// (follow-up): after a control pipe died, watchPipe logged pipe_reconnected,
// but no pipe was alive afterwards. watchPipe held the session's reconnecting
// token and then called Connect, which saw that same token, took it for another
// goroutine's connect and returned nil without starting a pipe. The pane cache
// then fell back to a subprocess on every refresh.
func TestPipeManager_ReconnectAfterPipeDeathLeavesAlivePipe(t *testing.T) {
	skipIfNoTmuxBinary(t)
	name := createTestSessionStrict(t, "reconnect-alive")

	pm := NewPipeManager(context.Background(), nil)
	defer pm.Close()
	pm.SetWantPipe(func(n string) bool { return n == name })

	if err := pm.Connect(name, ""); err != nil {
		t.Fatalf("connect: %v", err)
	}
	if !waitFor(2*time.Second, func() bool { return pm.IsConnected(name) }) {
		t.Fatal("pipe never came up")
	}
	first := pm.GetPipe(name)
	if first == nil || first.cmd == nil || first.cmd.Process == nil {
		t.Fatal("no control client process to kill")
	}

	// The control client dies from outside, as when another agent-deck
	// process reaps it or tmux drops it.
	if err := first.cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatalf("kill control client: %v", err)
	}
	select {
	case <-first.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("killed pipe never reported done")
	}

	// watchPipe waits 2 s before its first reconnect attempt; the rest is
	// headroom for a loaded CI runner.
	ok := waitFor(15*time.Second, func() bool {
		p := pm.GetPipe(name)
		return p != nil && p != first && p.IsAlive()
	})
	if !ok {
		t.Fatalf("no alive pipe for %s after the reconnect window; connected=%v pipes=%v",
			name, pm.IsConnected(name), pm.ConnectedSessions())
	}

	// The pane cache refresh must use the pipe again instead of failing with
	// "no alive pipes available".
	if _, err := pm.RefreshAllPaneAndActivityBySocket(); err != nil {
		t.Fatalf("pane refresh after reconnect: %v", err)
	}
}
