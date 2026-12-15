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
