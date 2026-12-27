//go:build !windows

package tmux

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

const freshProcessEnv = "AGENTDECK_TEST_3634_FRESH_SOCKET"

// TestIssue3634_FreshProcess runs in a child of the test below: a process
// that never had an answer from the server, on a host without the kernel
// socket table.
func TestIssue3634_FreshProcess(t *testing.T) {
	if os.Getenv(freshProcessEnv) == "" {
		t.Skip("child of TestIssue3634_FreshProcessCannotTellBusyFromDead")
	}
	// TestMain isolates TMUX_TMPDIR on each re-exec. Build the fixture here.
	socket, _ := refusingSocketOnly(t)
	hideKernelSocketTable(t)
	s := &Session{Name: "agentdeck_fresh_0123abcd", SocketName: socket}
	t.Logf("exists=%v attach=%v", s.ExistsState(), s.AttachState())
}

// No pid and no listing are registered by hand here, so nothing hides what a
// just started agent-deck really knows (#3634).
func TestIssue3634_FreshProcessCannotTellBusyFromDead(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestIssue3634_FreshProcess$", "-test.v")
	cmd.Env = append(os.Environ(), freshProcessEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fresh process: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "exists=absent attach=unknown") {
		t.Errorf("a refusal nobody can explain: only an attach may see it as unknown, everything else judges as before; got:\n%s", out)
	}
}

// Unknown is the last resort: every piece of evidence settles it.
func TestIssue3634_AttachStateIsSettledByEvidence(t *testing.T) {
	refused := func(t *testing.T) (*Session, string) {
		socket, path := refusingSocketOnly(t)
		return &Session{Name: "agentdeck_x_0123abcd", SocketName: socket}, path
	}
	t.Run("kernel table", func(t *testing.T) {
		socket, _ := serverlessSocket(t, true)
		s := &Session{Name: "agentdeck_x_0123abcd", SocketName: socket}
		if got := s.AttachState(); got != LivenessAbsent {
			t.Errorf("dead server, kernel table readable: %v", got)
		}
	})
	t.Run("no socket file", func(t *testing.T) { // as after a reboot
		hideKernelSocketTable(t)
		socket, _ := serverlessSocket(t, false)
		s := &Session{Name: "agentdeck_x_0123abcd", SocketName: socket}
		if got := s.AttachState(); got != LivenessAbsent {
			t.Errorf("no socket file: %v", got)
		}
	})
	t.Run("recorded server runs", func(t *testing.T) {
		hideKernelSocketTable(t)
		pid := privateTmuxServerPID(t)
		s, path := refused(t)
		RecordServerPID(s.SocketName, pid)
		t.Cleanup(func() { forgetServerPIDForTest(path) })
		if got := s.AttachState(); got != LivenessIndeterminate {
			t.Errorf("known server refuses: %v", got)
		}
	})
	t.Run("recorded server is gone", func(t *testing.T) {
		hideKernelSocketTable(t)
		s, path := refused(t)
		start := "first"
		fakeStartID(t, &start)
		RecordServerPID(s.SocketName, privateTmuxServerPID(t))
		t.Cleanup(func() { forgetServerPIDForTest(path) })
		start = "second"
		if got := s.AttachState(); got != LivenessAbsent {
			t.Errorf("the server that owned this socket is gone: %v", got)
		}
	})
}

// Nobody is locked out: an explicit start over a dead server's leftover
// socket works the first time, as on main.
func TestIssue3634_StartOverLeftoverSocketFreshProcess(t *testing.T) {
	hideKernelSocketTable(t)
	socket, _ := serverlessSocket(t, true)
	s := NewSession("issue3634-leftover", t.TempDir())
	s.SocketName = socket
	if got := s.AttachState(); got != LivenessUnknown {
		t.Errorf("setup: attach state = %v, want unknown", got)
	}
	if err := s.Start(""); err != nil {
		t.Fatalf("start over a dead server's socket: %v", err)
	}
	if got := s.AttachState(); got != LivenessPresent {
		t.Errorf("after the start: %v", got)
	}
}

func TestIssue3634_ReplacedSocketRequiresNewOwner(t *testing.T) {
	for _, missing := range []bool{false, true} {
		label := "replaced"
		if missing {
			label = "unobserved"
		}
		t.Run(label, func(t *testing.T) {
			hideKernelSocketTable(t)
			pid := privateTmuxServerPID(t)
			socket, path := refusingSocketOnly(t)
			start := "first"
			fakeStartID(t, &start)
			move := func() {
				if err := os.Rename(path, path+".old"); err != nil {
					t.Fatal(err)
				}
			}
			if missing {
				move()
			}
			RecordServerPID(socket, pid)
			t.Cleanup(func() { forgetServerPIDForTest(path) })
			if !missing {
				move()
			}
			start = "second"
			refusingSocketFile(t, path)
			s := &Session{Name: "agentdeck_busy_0123abcd", SocketName: socket}
			if got := s.AttachState(); got != LivenessUnknown {
				t.Errorf("changed owner attach=%v, want unknown", got)
			}
			if !serverKnownRunning(socket) {
				t.Error("unguarded start over an unverified replacement")
			}
		})
	}
}
