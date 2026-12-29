package tmux

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A busy sample is an input to the seen mark even when the mark is already
// clear: a seen mark decided before it (an observed idle row, a shared ack)
// must not land on the busy pane and leave it running and seen.
func TestBusySampleRejectsSeenMarkDecidedBefore(t *testing.T) {
	s := NewSession("ack-rev-busy", t.TempDir())
	s.ResetAcknowledged() // the mark is already clear
	gen := s.AckGeneration()

	status, err := s.getStatusFallback(func() (string, error) {
		return "⠋ Working… (3s · esc to interrupt)\n", nil
	})
	if err != nil || status != "active" {
		t.Fatalf("precondition: busy frame read as %q, %v", status, err)
	}
	if s.ReconcileAcknowledgedIf(gen, true, false) || s.IsAcknowledged() {
		t.Fatal("a seen mark decided before the busy sample landed over it: running and seen")
	}
}

// The startup-timeout hold replaces the pane like a respawn: a seen mark
// decided for the old pane must not land on the new one.
func TestStartupExpiryRejectsSeenMarkDecidedBefore(t *testing.T) {
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "tmux"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write fake tmux: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	s := NewSession("ack-rev-expiry", t.TempDir())
	s.startupAt = time.Now().Add(-startupStateWindow - time.Second)
	gen := s.AckGeneration()
	if !s.expireStartupHandover() {
		t.Fatal("precondition: expired startup was not claimed")
	}
	if s.ReconcileAcknowledgedIf(gen, true, true) {
		t.Fatal("a seen mark decided before the startup-timeout hold replaced the pane landed on the new pane")
	}
}

// A hook record bumps the revision without the tmux lock. One that lands
// while a mark write is between its revision check and the write must not
// be folded into the revision the write returns: the caller would then
// publish a status decided before the hook (a stale idle row).
func TestHookBumpDuringMarkWriteMovesPastReturnedRevision(t *testing.T) {
	s := NewSession("ack-rev-hook-race", t.TempDir())
	gen := s.AckGeneration()
	bumped := make(chan struct{})
	testHookAckRevChecked = func() {
		testHookAckRevChecked = nil
		go func() { s.BumpAckGeneration(); close(bumped) }()
		select { // the bump lands here unless the write holds it off
		case <-bumped:
		case <-time.After(200 * time.Millisecond):
		}
	}
	t.Cleanup(func() { testHookAckRevChecked = nil })

	_, ok, rev := s.ReconcileAcknowledgedRev(gen, true, true)
	select {
	case <-bumped:
	case <-time.After(5 * time.Second):
		t.Fatal("the hook bump never landed")
	}
	if ok && s.AckGeneration() == rev {
		t.Fatal("a hook bump between the revision check and the mark write was folded into the returned revision")
	}
}
