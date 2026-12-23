//go:build !windows

package tmux

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Main's poll generation (#3707) drops a listing whose display data was
// overtaken by a local start or kill. The listing still answered, so the
// sessions that were not killed keep proving the server (#3634).
func TestIssue3634_ObsoleteListingKeepsSurvivorEvidence(t *testing.T) {
	const gone, live = "agentdeck_a", "agentdeck_b" // both in defaultPollSnapshotFixture
	kill := func(socket string, names ...string) {
		for _, name := range names {
			forgetKilledSession(socket, name)
		}
		noteSessionStateChanged(socket)
	}
	for _, tc := range []struct {
		name string
		list func(t *testing.T, socket string, during func())
	}{
		{"snapshot", func(t *testing.T, socket string, during func()) {
			// The kill comes from another goroutine, as in the product: its
			// note waits for the snapshot lock after the generation moved.
			run, done := pollSnapshotRun, make(chan struct{})
			pollSnapshotRun = func(ctx context.Context, sock string, args []string) ([]byte, error) {
				out, err := run(ctx, sock, args)
				before := pollStateEpoch.Load()
				go func() { defer close(done); during() }()
				for end := time.Now().Add(10 * time.Second); pollStateEpoch.Load() == before; time.Sleep(time.Millisecond) {
					if time.Now().After(end) {
						t.Error("the kill did not move the poll generation")
						break
					}
				}
				return out, err
			}
			defer func() { pollSnapshotRun = run }()
			if err := takePollSnapshot(time.Now(), false); !errors.Is(err, errPollSnapshotRejected) {
				t.Errorf("takePollSnapshot = %v, want the display data rejected", err)
			}
			<-done
		}},
		{"prefetched-windows", func(t *testing.T, socket string, during func()) {
			resetInventoryForTest()
			t.Cleanup(resetInventoryForTest)
			refusing := BinaryFor(socket)
			exe := writeTmuxStub(t, inventoryShim(
				`list-windows) printf '%s\n' "${p}`+gone+`|1" "${p}`+live+`|1"; return 0;;`,
			))
			SetSocketBinaries(map[string]string{socket: exe})
			prefetchInventory(socket, []inventoryPart{inventoryWindows})
			SetSocketBinaries(map[string]string{socket: refusing})
			during()
			RefreshSessionCache()
		}},
		{"pipe-panes", func(t *testing.T, socket string, during func()) {
			res := SocketPaneRefreshResult{
				observedAt: time.Now(), AcquiredEpoch: pollStateEpoch.Load(), AcquiredEpochSet: true,
				Sessions: map[string]int64{gone: 1, live: 1},
				Panes:    map[string]PaneInfo{live: {}},
			}
			during()
			if mergeAndPublishSocketPaneCaches(map[string]SocketPaneRefreshResult{socket: res}, true, true) {
				t.Error("an obsolete pane listing was published")
			}
		}},
	} {
		for _, survives := range []bool{true, false} {
			name := tc.name + "/last-session"
			if survives {
				name = tc.name + "/survivor"
			}
			t.Run(name, func(t *testing.T) {
				installFakePollSnapshot(t, defaultPollSnapshotFixture(), 0, nil)
				s, _, checkStart := coldRefusal(t)
				socket := s.SocketName
				invalidateSessionAndPaneCaches()
				tc.list(t, socket, func() {
					if survives {
						kill(socket, gone)
					} else {
						kill(socket, gone, live)
					}
				})
				if _, valid := sessionExistsFromCache(gone); valid {
					t.Error("the obsolete listing reached the display cache")
				}
				if got := serverKnownRunning(socket); got != survives {
					t.Fatalf("serverKnownRunning = %v, want %v", got, survives)
				}
				if survives {
					checkStart()
				}
			})
		}
	}
}

// The duplicate sweep kills sessions outside Session.Kill. A name it killed
// must not keep proving a server that later exits.
func TestIssue3634_SweptDuplicateIsNotServerEvidence(t *testing.T) {
	s, _, _ := coldRefusal(t)
	socket := s.SocketName
	const dup, keep = SessionPrefix + "dup", SessionPrefix + "keep"
	exe := writeTmuxStub(t, `case "$*" in
*list-sessions*) printf '%s\n' `+dup+` `+keep+`;;
*show-environment*CLAUDE_SESSION_ID*) echo CLAUDE_SESSION_ID=x;;
*show-environment*) echo AGENTDECK_PROFILE=p;;
esac
exit 0`)
	setSocketBinariesForTest(t, map[string]string{socket: exe})
	recordServerListing(socket, map[string]struct{}{dup: {}, keep: {}}, time.Now(), sessionCacheTTL)
	KillSessionsWithEnvValue("CLAUDE_SESSION_ID", "x", keep)
	if !serverKnownRunning(socket) {
		t.Fatal("the kept session no longer proves the server")
	}
	forgetKilledSession(socket, keep)
	if serverKnownRunning(socket) {
		t.Error("a swept duplicate still counts as a running server")
	}
}
