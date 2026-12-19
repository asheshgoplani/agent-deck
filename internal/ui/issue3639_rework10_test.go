package ui

import (
	"fmt"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// A remote that forges switch edges on every lookup must not grow the
// learned-edge map without bound.
func TestIssue3639_LearnedEdgesAreCappedPerRemote(t *testing.T) {
	h := issue3639RemoteHome(t, []session.RemoteSessionInfo{issue3639RemoteFork})
	for poll := 0; poll < 12; poll++ {
		next := make(map[string]string, 400)
		for i := 0; i < 400; i++ {
			next[fmt.Sprintf("forged-%d-%d", poll, i)] = fmt.Sprintf("succ-%d-%d", poll, i)
		}
		h.applyRemoteOriginLookup(remoteOriginLookupMsg{remote: "lab", next: next})
		if got := len(h.remoteOriginNext["lab"]); got > remoteOriginNextMaxEdges {
			t.Fatalf("poll %d: %d learned edges, cap %d", poll, got, remoteOriginNextMaxEdges)
		}
	}
	if got := len(h.remoteOriginNext["lab"]); got == 0 {
		t.Fatal("no edges kept")
	}
	if _, ok := h.remoteOriginNext["lab"]["forged-11-0"]; !ok {
		t.Fatal("the newest edges must survive eviction")
	}
}
