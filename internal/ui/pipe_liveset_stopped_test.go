package ui

import (
	"context"
	"slices"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// A stopped row whose tmux session is gone burns the connect budget on every attach,
// but one whose session the cache has not listed yet may still be alive.
func TestReconcileLivePipes_StoppedRows(t *testing.T) {
	cases := []struct {
		name       string
		socket     string
		seedCache  bool
		wantAttach bool
	}{
		{name: "confirmed missing", seedCache: true, wantAttach: false},
		{name: "cold default cache", wantAttach: true},
		{name: "cold isolated socket cache", socket: "stopped-row-iso", wantAttach: true},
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
			if tc.seedCache {
				tmux.SeedSessionCacheForTest(t, runningName)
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
			h.reconcileLivePipes()

			if got := slices.Contains(asked, stoppedName); got != tc.wantAttach {
				t.Fatalf("attach considered for stopped row %q = %v, want %v (asked %v)", stoppedName, got, tc.wantAttach, asked)
			}
			if !slices.Contains(asked, runningName) {
				t.Fatalf("reconciler skipped running row %q, asked %v", runningName, asked)
			}
		})
	}
}
