//go:build !windows

package tmux

import (
	"testing"
	"time"
)

// A plain list-sessions that named sessions proves a server runs on that
// socket, so a following start keeps -N and a refusal reads as busy (#3634).
func TestIssue3634_PlainListingIsServerEvidence(t *testing.T) {
	hideKernelSocketTable(t)
	socket, path := refusingSocketOnly(t)
	setSocketBinariesForTest(t, map[string]string{socket: writeTmuxStub(t, "echo work")})
	names, err := ListSessionNamesOnSocket(socket)
	if _, ok := names["work"]; !ok || err != nil {
		t.Fatalf("listing = %v, %v", names, err)
	}
	if !serverKnownRunning(socket) || !socketFileHeld(path) {
		t.Error("a listing that named a session left no evidence of its server")
	}
}

// A session killed while the listing was under way must not come back as
// evidence: the listing counts from when it was started.
func TestIssue3634_PlainListingDoesNotReviveKilledSession(t *testing.T) {
	hideKernelSocketTable(t)
	socket, _ := refusingSocketOnly(t)
	setSocketBinariesForTest(t, map[string]string{socket: writeTmuxStub(t, "echo work\nsleep 1")})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = ListSessionNamesOnSocket(socket)
	}()
	time.Sleep(300 * time.Millisecond)
	forgetKilledSession(socket, "work")
	<-done
	if serverKnownRunning(socket) {
		t.Error("a session killed during the listing still proves a server")
	}
}
