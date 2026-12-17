package tmux

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Issue #3634, review blocker 3: a refused connect is not a missing server.
//
// On macOS a connect to a busy tmux server's socket is refused
// (ECONNREFUSED) while the server is alive with every session. tmux's client
// prints "no server running on <path>" for that refusal, the same words it
// prints for the socket file an exited server leaves behind. What differs
// is that a live server still has a socket bound at the path. While one
// does, a refused has-session or listing is indeterminate: it must not read
// as "session gone", must not be recorded as a no-server proof, and must not
// become an empty listing that proves every row on the socket absent.

// These tests need no tmux server at all: a socket file that is bound but
// never listens refuses every connect, as macOS answers a busy server. They
// use only APIs that also exist before the fix, so they build (and fail) on
// the base.

// refusingSocketOnly points TMUX_TMPDIR at a fresh private directory and
// leaves a socket file that refuses every connect at the path tmux resolves
// for the returned socket name.
func refusingSocketOnly(t *testing.T) (socket, path string) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	tmp, err := os.MkdirTemp("", "ad3634r")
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
	socket = "i3634r"
	path = filepath.Join(dir, socket)
	refusingSocketFile(t, path)
	if refusingSocketOwnerPID > 0 {
		// The kernel table is hidden (macOS): the socket's owner is known
		// only from the pid its server reported earlier.
		RecordServerPID(socket, refusingSocketOwnerPID)
		t.Cleanup(func() { forgetServerPIDForTest(path) })
	}
	ResetSocketSessionCacheForTest()
	resetSocketMismatchCacheForTest()
	t.Cleanup(ResetSocketSessionCacheForTest)
	t.Cleanup(resetSocketMismatchCacheForTest)
	return socket, path
}

// TestIssue3634_RefusedHasSessionIsIndeterminate: every liveness probe of a
// session on a refusing socket must keep the session (assume alive, or
// report an error), never answer "gone".
func TestIssue3634_RefusedHasSessionIsIndeterminate(t *testing.T) {
	socket, path := refusingSocketOnly(t)
	s := &Session{Name: "agentdeck_refused_0123abcd", SocketName: socket}

	if !s.Exists() {
		t.Fatalf("Exists() = false for a session whose socket %s refused the connect: "+
			"a busy server reads as a dead session (#3634)", path)
	}
	if exists, listedAbsent := s.ExistsListed(func() map[string]struct{} { return nil }); !exists || listedAbsent {
		t.Fatalf("ExistsListed() = (%v, %v) on a refusing socket, want (true, false) (#3634)", exists, listedAbsent)
	}
	if !tmuxSessionExistsOnSocket(socket, s.TmuxName()) {
		t.Fatal("the pipe manager's has-session read a refused connect as a missing session (#3634)")
	}
	if ok, err := ProbeSessionOnSocket(socket, s.TmuxName()); err == nil {
		t.Fatalf("ProbeSessionOnSocket = (%v, nil) on a refusing socket: an uncached probe reported "+
			"proven absence for a refusal, want an indeterminate error (#3634)", ok)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("the probes removed the refusing socket file: %v", err)
	}
}

// TestIssue3634_RefusedListingIsNotNoServerProof: a refused list-sessions
// is neither an empty server nor a no-server proof while the socket file
// stands.
func TestIssue3634_RefusedListingIsNotNoServerProof(t *testing.T) {
	socket, _ := refusingSocketOnly(t)

	names, err := ListSessionNamesOnSocket(socket)
	if err == nil {
		t.Fatalf("ListSessionNamesOnSocket = (%v, nil) on a refusing socket: a refused listing "+
			"became an authoritative empty listing, which proves every row absent (#3634)", names)
	}
	if socketProvenServerless(socket) {
		t.Fatal("a refused listing was recorded as a no-server proof while the socket file " +
			"still exists: status probes would show live sessions as stopped (#3634)")
	}
	if hasSessionProvenGone(socket) {
		t.Fatal("hasSessionProvenGone after a refused listing: the next has-session is skipped and read as gone (#3634)")
	}
	s := &Session{Name: "agentdeck_refusedlist_0123abcd", SocketName: socket}
	if !s.Exists() {
		t.Fatal("Exists() = false after a refused listing (#3634)")
	}
}

// TestIssue3634_MissingSocketStillProvesNoServer is the control: with no
// socket file at all (ENOENT) there is no server to miss, and the probes
// keep reading the session as gone without asking tmux again.
func TestIssue3634_MissingSocketStillProvesNoServer(t *testing.T) {
	socket, _ := serverlessSocket(t, false)
	ResetSocketSessionCacheForTest()
	t.Cleanup(ResetSocketSessionCacheForTest)
	s := &Session{Name: "agentdeck_missing_0123abcd", SocketName: socket}

	if ok, err := ProbeSessionOnSocket(socket, s.TmuxName()); ok || err != nil {
		t.Fatalf("ProbeSessionOnSocket with no socket file = (%v, %v), want (false, nil)", ok, err)
	}
	if !socketProvenServerless(socket) {
		t.Fatal("a missing socket file (ENOENT) did not record a no-server proof")
	}
	if s.Exists() {
		t.Fatal("Exists() = true with no socket file")
	}
}

// TestIssue3634_StaleSocketFileStillReadsGone is the other control: tmux
// leaves its socket file behind when the server exits, and nothing holds
// it then. Its refusal still proves the server gone, so sessions of an
// exited server keep reading stopped (and get restarted on attach).
func TestIssue3634_StaleSocketFileStillReadsGone(t *testing.T) {
	socket, _ := serverlessSocket(t, true)
	ResetSocketSessionCacheForTest()
	t.Cleanup(ResetSocketSessionCacheForTest)
	s := &Session{Name: "agentdeck_stale_0123abcd", SocketName: socket}

	if ok, err := ProbeSessionOnSocket(socket, s.TmuxName()); ok || err != nil {
		t.Fatalf("ProbeSessionOnSocket on a stale socket file = (%v, %v), want (false, nil)", ok, err)
	}
	if names, err := ListSessionNamesOnSocket(socket); err != nil || len(names) != 0 {
		t.Fatalf("ListSessionNamesOnSocket on a stale socket file = (%v, %v), want an empty listing", names, err)
	}
	if s.Exists() {
		t.Fatal("Exists() = true for a session of an exited server (stale socket file)")
	}
}
