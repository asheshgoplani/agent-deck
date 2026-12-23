package session

import (
	"testing"
	"time"
)

// Regression tests for the five cases of the round-4 review of #3584. Each
// one checks the other side of the maintainer's probe for its case: the fix
// must not wake the parent where it did not before.

// Case 1: a busy instance keeps the attention it had. A menu the parent was
// told about stays told while a timed-out refresh holds the lock, and the
// poll that reads it again once the lock is free does not wake again.
func TestUntieredBootEdge_BusyInstanceKeepsToldMenu(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-10*time.Second))
	statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
	poll := func() { b.d.recordTerminalTurns("default", b.byID, statuses, nil) }
	poll()
	b.wantQuiet(t)
	b.pane = SubstateInteractiveMenu
	poll()
	b.wantWakes(t, 1, "the menu")

	b.child.mu.Lock()
	finished := make(chan struct{})
	go func() {
		poll()
		close(finished)
	}()
	select {
	case <-finished:
		b.child.mu.Unlock()
	case <-time.After(750 * time.Millisecond):
		b.child.mu.Unlock()
		<-finished
		t.Fatal("a busy instance stalled the poll")
	}
	poll()
	b.wantWakes(t, 1, "the told menu, read again after the lock was free")
}
