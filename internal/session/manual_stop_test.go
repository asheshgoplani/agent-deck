package session

import (
	"testing"
)

func TestManualStop_RoundTripAndCrossProcessVisibility(t *testing.T) {
	inst := &Instance{ID: "manual-stop-roundtrip", Title: "opencode-desk", Tool: "opencode", Status: StatusRunning}
	t.Cleanup(inst.ClearManualStop)

	if inst.IsManuallyStopped() {
		t.Fatal("fresh instance must not be marked manually stopped")
	}

	inst.MarkManuallyStopped()
	if !inst.IsManuallyStopped() {
		t.Fatal("expected IsManuallyStopped=true after MarkManuallyStopped")
	}

	// Separate Instance struct models a fresh CLI process reading the sidecar.
	other := &Instance{ID: inst.ID, Tool: "opencode", Status: StatusStopped}
	if !other.IsManuallyStopped() {
		t.Fatal("expected manual-stop sidecar visible across fresh Instance")
	}

	// commitLaunchToken clears manual-stop even for non-Claude tools where
	// launchTokenPending is false.
	other.commitLaunchToken()
	if inst.IsManuallyStopped() {
		t.Fatal("expected commitLaunchToken to clear manual-stop marker")
	}
}

func TestManualStop_KillAndMarkStoppedSetMarker(t *testing.T) {
	killed := &Instance{ID: "manual-stop-kill", Title: "killed", Tool: "opencode", Status: StatusRunning}
	t.Cleanup(killed.ClearManualStop)
	if err := killed.Kill(); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	if !killed.IsManuallyStopped() {
		t.Fatal("expected Kill to record manual-stop marker")
	}

	marked := &Instance{ID: "manual-stop-archive", Title: "archived", Tool: "opencode", Status: StatusError}
	t.Cleanup(marked.ClearManualStop)
	marked.MarkStopped()
	if !marked.IsManuallyStopped() {
		t.Fatal("expected MarkStopped to record manual-stop marker")
	}
}

func TestManualStop_RejectsInvalidIDs(t *testing.T) {
	for _, id := range []string{"", "   ", ".", "..", "a/b", `a\b`} {
		inst := &Instance{ID: id}
		inst.MarkManuallyStopped()
		if inst.IsManuallyStopped() {
			t.Fatalf("invalid id %q must never report manually stopped", id)
		}
		inst.ClearManualStop()
	}
	var nilInst *Instance
	nilInst.MarkManuallyStopped()
	if nilInst.IsManuallyStopped() {
		t.Fatal("nil instance must not report manually stopped")
	}
}
