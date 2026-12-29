//go:build !windows

package tmux

import (
	"testing"
	"time"
)

// fakeStartID answers for one pid with a start time the test controls.
func fakeStartID(t *testing.T, id *string) {
	t.Helper()
	old := processStartID
	processStartID = func(int) (string, bool) { return *id, false }
	t.Cleanup(func() { processStartID = old })
}

// A dead server's pid can be reused by another tmux server. It must then
// neither hold the dead server's socket (every start would be refused for
// good) nor be named in recovery advice (#3634).
func TestIssue3634_ReusedServerPIDIsNotTheServer(t *testing.T) {
	hideKernelSocketTable(t)
	pid := privateTmuxServerPID(t)
	socket, path := refusingSocketOnly(t)
	start := "first"
	fakeStartID(t, &start)
	RecordServerPID(socket, pid)
	t.Cleanup(func() { forgetServerPIDForTest(path) })
	if !socketFileHeld(path) || !serverKnownRunning(socket) {
		t.Fatal("the recorded server itself must hold its socket")
	}
	start = "second"
	if _, _, ok := VerifiedServerPID(socket); ok {
		t.Error("verified PID despite reuse by another tmux")
	}
	if socketFileHeld(path) || serverKnownRunning(socket) {
		t.Error("another tmux with a reused pid still holds the dead server's socket")
	}
}

// Without a readable start time the pid counts only for as long as a listing.
func TestIssue3634_UnreadableStartTimeExpires(t *testing.T) {
	hideKernelSocketTable(t)
	pid := privateTmuxServerPID(t)
	socket, path := refusingSocketOnly(t)
	start := ""
	fakeStartID(t, &start)
	RecordServerPID(socket, pid)
	t.Cleanup(func() { forgetServerPIDForTest(path) })
	if _, _, ok := VerifiedServerPID(socket); ok {
		t.Error("verified PID without an observed start time")
	}
	if !socketFileHeld(path) {
		t.Error("a pid just recorded must count, even without a start time")
	}
	key := serverPIDKey(path)
	serverPIDsMu.Lock()
	r := serverPIDs[key]
	r.at = time.Now().Add(-socketSessionCacheTTL)
	serverPIDs[key] = r
	serverPIDsMu.Unlock()
	if socketFileHeld(path) {
		t.Error("an unverifiable pid blocks starts without end")
	}
}

// A start time that was known but cannot be read now (ps timed out on a busy
// host) keeps the busy verdict.
func TestIssue3634_KnownStartTimeUnreadableNow(t *testing.T) {
	hideKernelSocketTable(t)
	pid := privateTmuxServerPID(t)
	socket, path := refusingSocketOnly(t)
	start := "first"
	fakeStartID(t, &start)
	RecordServerPID(socket, pid)
	t.Cleanup(func() { forgetServerPIDForTest(path) })
	start = ""
	if !socketFileHeld(path) {
		t.Error("a known server whose start time cannot be read right now was dropped")
	}
}

func TestReadProcessStartID(t *testing.T) {
	pid := privateTmuxServerPID(t)
	a, gone := readProcessStartID(pid)
	b, _ := readProcessStartID(pid)
	if a == "" || a != b || gone {
		t.Errorf("start time of a running process: %q, %q, gone=%v", a, b, gone)
	}
	if id, gone := readProcessStartID(goneProcessPID(t)); id != "" || !gone {
		t.Errorf("exited process: %q, gone=%v", id, gone)
	}
}
