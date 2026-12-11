package session

import (
	"sync"
	"testing"
)

// TestPeerClaudeSessionIDs_NoRaceWithLockedWrite pins that the #3520 peer
// scan reads each peer's ClaudeSessionID under that peer's mu. The TUI runs
// the scan from a copy/send-output command goroutine while the status worker
// rebinds a peer's session id under mu (updateClaudeSession); an unlocked
// read races that write. Run with -race.
func TestPeerClaudeSessionIDs_NoRaceWithLockedWrite(t *testing.T) {
	self := &Instance{ID: "self", Tool: "claude", ClaudeSessionID: "self-sid"}
	peer := &Instance{ID: "peer", Tool: "claude", ClaudeSessionID: "peer-sid-0"}
	peers := []*Instance{self, peer}

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		ids := []string{"peer-sid-1", "peer-sid-2"}
		for k := 0; k < 200; k++ {
			peer.mu.Lock()
			peer.ClaudeSessionID = ids[k%2]
			peer.mu.Unlock()
		}
	}()
	go func() {
		defer wg.Done()
		for k := 0; k < 200; k++ {
			self.mu.Lock()
			self.ClaudeSessionID = "self-sid"
			self.mu.Unlock()
		}
	}()
	go func() {
		defer wg.Done()
		for k := 0; k < 200; k++ {
			ids := peerClaudeSessionIDs(self, peers)
			if _, ok := ids["self-sid"]; ok {
				t.Errorf("peer ids include self's own session id: %v", ids)
				return
			}
		}
	}()
	wg.Wait()

	got := peerClaudeSessionIDs(self, peers)
	if len(got) != 1 {
		t.Fatalf("peer ids = %v, want exactly the peer's id", got)
	}
}

// TestGetLastResponseBestEffortAmong_NoRaceOnOwnSessionID pins the rest of
// the copy/send-output path: the instance's own ClaudeSessionID is read
// (getClaudeLastResponse) while the status worker rebinds it under mu. Run
// with -race.
func TestGetLastResponseBestEffortAmong_NoRaceOnOwnSessionID(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)

	self := &Instance{ID: "self", Tool: "claude", ProjectPath: t.TempDir(), ClaudeSessionID: "self-sid-0"}
	peer := &Instance{ID: "peer", Tool: "claude", ClaudeSessionID: "peer-sid"}
	peers := []*Instance{self, peer}

	// The writer keeps rebinding until the reader is done, so the two
	// overlap however the goroutines are scheduled.
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		ids := []string{"self-sid-1", "self-sid-2"}
		for k := 0; ; k++ {
			select {
			case <-done:
				return
			default:
			}
			self.mu.Lock()
			self.ClaudeSessionID = ids[k%2]
			self.mu.Unlock()
		}
	}()
	go func() {
		defer wg.Done()
		defer close(done)
		for k := 0; k < 100; k++ {
			_, _ = self.GetLastResponseBestEffortAmong(peers)
		}
	}()
	wg.Wait()
}
