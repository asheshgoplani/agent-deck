package ui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// A stopped row whose tmux session is gone burns the connect budget on every attach,
// but one whose session the cache has not listed yet may still be alive.
func TestReconcileLivePipes_StoppedRows(t *testing.T) {
	cases := []struct {
		name       string
		socket     string
		seed       func(t *testing.T, runningName string)
		wantAttach bool
		// rounds > 1 repeats the reconcile so a background socket probe can land between passes.
		rounds int
	}{
		{name: "confirmed missing", seed: func(t *testing.T, runningName string) {
			tmux.SeedSessionCacheForTest(t, runningName)
		}, wantAttach: false},
		{name: "cold default cache", wantAttach: true},
		{name: "default cache listed from another socket only", seed: seedSessionCacheFromOtherSocket, wantAttach: true},
		{name: "cold isolated socket cache", socket: "stopped-row-iso", wantAttach: true},
		{name: "probe errors on a cold isolated entry", socket: "stopped-row-iso-err", seed: func(t *testing.T, _ string) {
			if _, err := tmux.ListSessionNamesOnSocket("stopped-row-iso-err"); err == nil {
				t.Fatal("listing a socket with no socket file succeeded; this case needs a failing probe")
			}
		}, wantAttach: true, rounds: 10},
		{name: "isolated socket listed without the session", socket: fmt.Sprintf("stopped-row-iso-live-%d", os.Getpid()), seed: func(t *testing.T, _ string) {
			startTmuxSession(t, fmt.Sprintf("stopped-row-iso-live-%d", os.Getpid()), "other-session")
		}, wantAttach: false, rounds: 40},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stopped := session.NewInstance("stopped-row", t.TempDir())
			stopped.Status = session.StatusStopped
			if tc.socket != "" {
				stopped.TmuxSocketName = tc.socket
				stopped.GetTmuxSession().SocketName = tc.socket
				tmux.ResetSocketSessionCacheForTest()
				t.Cleanup(tmux.ResetSocketSessionCacheForTest)
			}
			running := session.NewInstance("running-row", t.TempDir())
			running.Status = session.StatusRunning
			stoppedName := stopped.GetTmuxSession().Name
			runningName := running.GetTmuxSession().Name
			if tc.seed != nil {
				tc.seed(t, runningName)
			}

			var asked []string
			pm := tmux.NewPipeManager(context.Background(), nil)
			pm.SetWantPipe(func(n string) bool {
				asked = append(asked, n)
				return false
			})
			prev := tmux.GetPipeManager()
			tmux.SetPipeManager(pm)
			t.Cleanup(func() {
				tmux.SetPipeManager(prev)
				pm.Close()
			})

			h := &Home{
				liveSet:            newPipeLiveSet(livePipeLRUCapacity),
				instances:          []*session.Instance{stopped, running},
				focusedSessionName: stoppedName,
			}
			h.liveSet.touch(runningName)

			rounds := max(tc.rounds, 1)
			for round := 1; round <= rounds; round++ {
				if round > 1 {
					time.Sleep(50 * time.Millisecond)
				}
				asked = nil
				h.reconcileLivePipes()
				if !slices.Contains(asked, runningName) {
					t.Fatalf("round %d: reconciler skipped running row %q, asked %v", round, runningName, asked)
				}
				got := slices.Contains(asked, stoppedName)
				if got != tc.wantAttach && (tc.wantAttach || round == rounds) {
					t.Fatalf("round %d: attach considered for stopped row %q = %v, want %v (asked %v)", round, stoppedName, got, tc.wantAttach, asked)
				}
				if got == tc.wantAttach && !tc.wantAttach {
					break
				}
			}
		})
	}
}

// seedSessionCacheFromOtherSocket fills the shared session cache through a control pipe
// on a private socket only, so the listing says nothing about the default socket.
func seedSessionCacheFromOtherSocket(t *testing.T, _ string) {
	socket := fmt.Sprintf("stopped-row-other-%d", os.Getpid())
	startTmuxSession(t, socket, "other-session")
	tmux.SeedSessionCacheForTest(t)
	tmux.SeedWindowCacheForTest(t, nil)

	pm := tmux.NewPipeManager(context.Background(), nil)
	t.Cleanup(pm.Close)
	prev := tmux.GetPipeManager()
	tmux.SetPipeManager(pm)
	defer tmux.SetPipeManager(prev)

	deadline := time.Now().Add(5 * time.Second)
	for len(tmux.GetCachedWindows("other-session")) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("session cache never listed other-session through the pipe on %q", socket)
		}
		if err := pm.Connect("other-session", socket); err != nil {
			t.Fatalf("connect control pipe on %q: %v", socket, err)
		}
		tmux.RefreshSessionCache()
		time.Sleep(20 * time.Millisecond)
	}
}

func startTmuxSession(t *testing.T, socket, name string) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-server").Run() })
	if out, err := exec.Command("tmux", "-L", socket, "new-session", "-d", "-s", name, "sleep 300").CombinedOutput(); err != nil {
		t.Fatalf("start tmux session %q on %q: %v: %s", name, socket, err, out)
	}
}

// A session this instance does not list (a headless web server before its first
// change, another instance's session) or has just dropped gets no live pipe. It
// must not count as wanted either: the pipe manager would reopen the pipe the
// reconciler closes, for as long as a person stays attached (#3783).
func TestDesiredLivePipes_DroppedSessionIsNotWanted(t *testing.T) {
	ls := newPipeLiveSet(3)
	none := map[string]string{}
	both := map[string]string{"attached": "", "focused": ""}

	if got := desiredLivePipes(ls, "focused", []string{"attached"}, none); len(got) != 0 {
		t.Fatalf("desired = %v, want none", got)
	}
	if ls.want("attached") || ls.want("focused") {
		t.Fatal("a dropped session is still wanted")
	}

	// Listed now: desired and wanted again, without a new focus or attach.
	if got := desiredLivePipes(ls, "", []string{"attached"}, both); len(got) != 2 {
		t.Fatalf("desired = %v, want both", got)
	}
	if !ls.want("attached") || !ls.want("focused") {
		t.Fatal("a listed session must be wanted")
	}
}
