package ui

import (
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// #3639, seventh review, item 2: a remote origin that is seen again must not
// keep reading "(deleted)" on the strength of older absence evidence.

// The review's probe, kept as it was written: absence confirmed, then a
// complete listing shows the origin, then the origin moves from archived to
// active between the poll's two scope requests. The miss must show the short
// id pending an exact lookup, not "(deleted)".
func TestReview3639RestoredOriginNeedsFreshEvidence(t *testing.T) {
	origin := session.RemoteSessionInfo{ID: "origin-r", Title: "remote base", Status: "idle", Archived: true}
	fork := session.RemoteSessionInfo{ID: "fork-r", Title: "fork", Status: "idle", ForkedFrom: "origin-r"}
	runner := newFakeSyncRunner([]session.RemoteSessionInfo{fork}, nil, nil)
	h := newSyncHome(t, runner)
	t.Cleanup(h.cancel)
	h.remoteFocusPrimed = map[string]bool{"dev": true}
	h.changeStatusFilter(FilterModeArchived)
	_, cmd := h.Update(pollDev(h))
	issue3639RunLookups(t, h, cmd)
	if got := h.remoteForkOriginLine("dev", &fork); got != forkGlyph+" fork of "+forkOriginDeletedLabel {
		t.Fatalf("initial absence was not confirmed: %q", got)
	}

	*runner.archived = []session.RemoteSessionInfo{origin}
	h.Update(pollDev(h))
	if got := h.remoteForkOriginLine("dev", &fork); got != forkGlyph+" fork of remote base" {
		t.Fatalf("listing did not see the restored origin: %q", got)
	}

	h.newRemoteFetchRunner = func(string, session.RemoteConfig) remoteFetchRunner {
		return review3639MovingOriginRunner{runner}
	}
	h.Update(pollDev(h))
	if got := h.remoteForkOriginLine("dev", &fork); got != forkGlyph+" fork of origin-r" {
		t.Errorf("a scope transition after a confirmed restoration should show the short ID, got %q", got)
	}
}

// collectOriginLookups runs cmd and returns the exact origin lookup replies
// among its messages without applying them.
func collectOriginLookups(t *testing.T, cmd tea.Cmd) []remoteOriginLookupMsg {
	t.Helper()
	var out []remoteOriginLookupMsg
	var run func(tea.Cmd)
	run = func(cmd tea.Cmd) {
		if cmd == nil {
			return
		}
		ch := make(chan tea.Msg, 1)
		go func() { ch <- cmd() }()
		var msg tea.Msg
		select {
		case msg = <-ch:
		case <-time.After(2 * time.Second):
			return
		}
		switch m := msg.(type) {
		case tea.BatchMsg:
			for _, c := range m {
				run(c)
			}
		case remoteOriginLookupMsg:
			out = append(out, m)
		}
	}
	run(cmd)
	return out
}

// An exact lookup that answered "gone" before the origin reappeared, but
// whose reply lands after a listing saw the origin, is older evidence: it
// must not record the origin as gone, so a later scope-transition miss still
// shows the short id.
func TestIssue3639_StaleNegativeLookupLosesToNewerSighting(t *testing.T) {
	origin := session.RemoteSessionInfo{ID: "origin-r", Title: "remote base", Status: "idle", Archived: true}
	fork := session.RemoteSessionInfo{ID: "fork-r", Title: "fork", Status: "idle", ForkedFrom: "origin-r"}
	runner := newFakeSyncRunner([]session.RemoteSessionInfo{fork}, nil, nil)
	h := newSyncHome(t, runner)
	t.Cleanup(h.cancel)
	h.remoteFocusPrimed = map[string]bool{"dev": true}
	h.changeStatusFilter(FilterModeArchived)

	// A complete listing lacks the origin: an exact lookup starts, and the
	// remote answers that the origin is gone. The reply is held back.
	_, cmd := h.Update(pollDev(h))
	replies := collectOriginLookups(t, cmd)
	if len(replies) != 1 || replies[0].present["origin-r"] {
		t.Fatalf("expected one negative lookup reply, got %+v", replies)
	}

	// The origin is restored and a newer listing sees it.
	*runner.archived = []session.RemoteSessionInfo{origin}
	h.Update(pollDev(h))
	if got := h.remoteForkOriginLine("dev", &fork); got != forkGlyph+" fork of remote base" {
		t.Fatalf("listing did not see the restored origin: %q", got)
	}

	// The older negative reply lands now.
	h.Update(replies[0])
	h.remoteSessionsMu.RLock()
	gone := h.remoteOriginGone["dev"]["origin-r"]
	inFlight := h.remoteOriginLookups["dev"]["origin-r"]
	h.remoteSessionsMu.RUnlock()
	if gone {
		t.Error("an older negative lookup reply overrode a newer sighting of the origin")
	}
	if inFlight {
		t.Error("the stale reply left its lookup marked in flight")
	}

	// The origin moves between the next poll's scope requests.
	h.newRemoteFetchRunner = func(string, session.RemoteConfig) remoteFetchRunner {
		return review3639MovingOriginRunner{runner}
	}
	h.Update(pollDev(h))
	if got := h.remoteForkOriginLine("dev", &fork); got != forkGlyph+" fork of origin-r" {
		t.Errorf("a scope-transition miss after the stale reply should show the short ID, got %q", got)
	}
}
