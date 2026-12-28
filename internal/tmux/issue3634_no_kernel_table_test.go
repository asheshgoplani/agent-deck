package tmux

import (
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

// Issue #3634, confirm-review blocker 1: on macOS there is no kernel socket
// table, and a busy server refuses every connect for as long as it stays
// busy. The connect fallback alone then reads its socket as "not held", and
// the refusal becomes a no-server proof: the session reads absent, the
// status pass marks it stopped and attach restarts it. Without the table a
// refusal may only read "not held" when no live tmux server is known for
// that socket.

// refusingSocketOwnerPID, when set, is recorded by refusingSocketOnly as the
// server pid of the refusing socket it creates.
var refusingSocketOwnerPID int

// forgetServerPIDForTest drops the pid recorded for the socket at path.
func forgetServerPIDForTest(path string) {
	serverPIDsMu.Lock()
	delete(serverPIDs, serverPIDKey(path))
	serverPIDsMu.Unlock()
}

// hideKernelSocketTable makes the kernel socket table unavailable, as it is
// on macOS, for the rest of the test.
func hideKernelSocketTable(t *testing.T) {
	t.Helper()
	old := procNetUnixPath
	procNetUnixPath = filepath.Join(t.TempDir(), "no-kernel-socket-table")
	resetSocketHeldCacheForTest()
	t.Cleanup(func() {
		procNetUnixPath = old
		resetSocketHeldCacheForTest()
	})
}

func privateTmuxServerPID(t *testing.T) int {
	t.Helper()
	return testutil.PrivateTmuxServerPID(t)
}

// runningNonTmuxPID starts a child that is not tmux and returns its pid: a
// recorded server pid that the system reused for another program.
func runningNonTmuxPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sleep", "120")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start sleep: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd.Process.Pid
}

// goneProcessPID returns the pid of a process that has exited.
func goneProcessPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Skipf("cannot run true: %v", err)
	}
	return cmd.ProcessState.Pid()
}

// TestIssue3634_NoKernelTable_RefusalTests runs the blocker-3 refusal tests
// with the kernel table hidden (macOS), where a busy server's socket refuses
// every connect and its owner is known only from the pid its server
// reported before.
func TestIssue3634_NoKernelTable_RefusalTests(t *testing.T) {
	refusingSocketOwnerPID = privateTmuxServerPID(t)
	t.Cleanup(func() { refusingSocketOwnerPID = 0 })
	hideKernelSocketTable(t)

	t.Run("RefusedHasSessionIsIndeterminate", func(t *testing.T) {
		resetSocketHeldCacheForTest()
		TestIssue3634_RefusedHasSessionIsIndeterminate(t)
	})
	t.Run("RefusedListingIsNotNoServerProof", func(t *testing.T) {
		resetSocketHeldCacheForTest()
		TestIssue3634_RefusedListingIsNotNoServerProof(t)
	})
	t.Run("ExistsState", func(t *testing.T) {
		resetSocketHeldCacheForTest()
		socket, path := refusingSocketOnly(t)
		s := &Session{Name: "agentdeck_refused_0123abcd", SocketName: socket}
		if st := s.ExistsState(); st != LivenessIndeterminate {
			t.Fatalf("ExistsState = %v on %s, a refusing socket whose tmux server is still running; want indeterminate", st, path)
		}
	})
	t.Run("ReviewRefusalWhenSocketOwnershipCannotBeDetermined", func(t *testing.T) {
		resetSocketHeldCacheForTest()
		TestReviewRefusalWhenSocketOwnershipCannotBeDetermined(t)
	})
}

// TestReviewRefusalWhenSocketOwnershipCannotBeDetermined is the confirm
// review's probe (a): a persistently refusing, still-bound socket with the
// kernel table hidden. Run alone (go test -run) it records the pid of a
// running tmux server for that socket, as agent-deck does from the server's
// own answers.
func TestReviewRefusalWhenSocketOwnershipCannotBeDetermined(t *testing.T) {
	if refusingSocketOwnerPID == 0 {
		refusingSocketOwnerPID = privateTmuxServerPID(t)
		t.Cleanup(func() { refusingSocketOwnerPID = 0 })
	}
	socket, path := refusingSocketOnly(t)
	old := procNetUnixPath
	procNetUnixPath = filepath.Join(t.TempDir(), "no-kernel-socket-table")
	resetSocketHeldCacheForTest()
	t.Cleanup(func() {
		procNetUnixPath = old
		resetSocketHeldCacheForTest()
	})
	names, err := ListSessionNamesOnSocket(socket)
	absent := socketProvenServerless(socket)
	t.Logf("socket=%s listing=%v err=%v cached-serverless=%v", path, names, err, absent)
	if err == nil || absent {
		t.Fatal("a persistently refusing, still-bound socket becomes proof of absence when ownership cannot be checked")
	}
}

// TestSocketFileHeld_NoKernelTable: without the kernel table, a socket that
// refuses every connect reads held while the tmux server pid recorded for
// it is still a running tmux process, and not held when no pid is
// recorded, the pid is gone, or the pid now belongs to another program.
func TestSocketFileHeld_NoKernelTable(t *testing.T) {
	hideKernelSocketTable(t)
	tmuxPID := privateTmuxServerPID(t)
	otherPID := runningNonTmuxPID(t)
	gonePID := goneProcessPID(t)

	dir := t.TempDir()
	refusing := filepath.Join(dir, "refusing")
	refusingSocketFile(t, refusing)
	t.Cleanup(func() { forgetServerPIDForTest(refusing) })

	for _, tc := range []struct {
		name string
		pid  int // 0: none recorded
		want bool
	}{
		{"live tmux server recorded", tmuxPID, true},
		{"no pid recorded", 0, false},
		{"recorded pid gone", gonePID, false},
		{"recorded pid reused by another program", otherPID, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forgetServerPIDForTest(refusing)
			if tc.pid > 0 {
				recordServerPIDForPathForTest(refusing, tc.pid)
			}
			resetSocketHeldCacheForTest()
			if got := socketFileHeld(refusing); got != tc.want {
				t.Errorf("socketFileHeld(refusing) with %s = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

// recordServerPIDForPathForTest records pid for the socket at path itself.
func recordServerPIDForPathForTest(path string, pid int) {
	key := serverPIDKey(path)
	serverPIDsMu.Lock()
	serverPIDs[key] = recordedServerPID{pid: pid, at: time.Now()}
	serverPIDsMu.Unlock()
}

// TestProcessIsTmux: only a running tmux process passes.
func TestProcessIsTmux(t *testing.T) {
	if pid := privateTmuxServerPID(t); !ProcessIsTmux(pid) {
		t.Errorf("ProcessIsTmux(%d) = false for a running tmux server", pid)
	}
	if pid := runningNonTmuxPID(t); ProcessIsTmux(pid) {
		t.Errorf("ProcessIsTmux(%d) = true for a running sleep", pid)
	}
	if pid := goneProcessPID(t); ProcessIsTmux(pid) {
		t.Errorf("ProcessIsTmux(%d) = true for an exited process", pid)
	}
	if ProcessIsTmux(0) || ProcessIsTmux(-1) {
		t.Error("ProcessIsTmux accepted a non-positive pid")
	}
}

// A bound, non-listening fixture is observable directly on Linux. On
// systems without the socket table, supply the other evidence a busy
// server can provide. Leave no-PID tests free to model an unknown owner.
func recordRefusingOwnerIfNeeded(t *testing.T, path string) {
	t.Helper()
	if _, known := socketBoundInProcNet(path); known || refusingSocketOwnerPID > 0 {
		return
	}
	recordServerPIDForPathForTest(path, privateTmuxServerPID(t))
	t.Cleanup(func() { forgetServerPIDForTest(path) })
}
