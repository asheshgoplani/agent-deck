package ui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func TestReview3639RepointedRemoteNeedsFreshOriginEvidence(t *testing.T) {
	origin := session.RemoteSessionInfo{ID: "origin-r", Title: "remote base", Status: "idle", Archived: true}
	fork := session.RemoteSessionInfo{ID: "fork-r", Title: "fork", Status: "idle", ForkedFrom: "origin-r"}
	oldRunner := newFakeSyncRunner([]session.RemoteSessionInfo{fork}, nil, nil)
	h := newSyncHome(t, oldRunner)
	h.remoteFocusPrimed = map[string]bool{"dev": true}
	h.changeStatusFilter(FilterModeArchived)
	_, cmd := h.Update(pollDev(h))
	issue3639RunLookups(t, h, cmd)
	if got := h.remoteForkOriginLine("dev", &fork); !strings.Contains(got, forkOriginDeletedLabel) {
		t.Fatalf("old remote did not confirm the missing origin: %q", got)
	}

	newConfig := session.RemoteConfig{Host: "other@invalid"}
	h.seedRemotePolls(map[string]session.RemoteConfig{"dev": newConfig})
	h.remoteFocusPrimed["dev"] = true
	newRunner := review3639MovingOriginRunner{newFakeSyncRunner([]session.RemoteSessionInfo{fork}, []session.RemoteSessionInfo{origin}, nil)}
	h.newRemoteFetchRunner = func(string, session.RemoteConfig) remoteFetchRunner { return newRunner }
	h.Update(h.fetchOneRemote(2, "dev", newConfig, []string{"dev"}))
	if got := h.remoteForkOriginLine("dev", &fork); strings.Contains(got, forkOriginDeletedLabel) {
		t.Fatalf("the new remote has the origin, but the old remote's deletion evidence was reused: %q", got)
	}
}

func TestReview3639PickerKeyDoesNotWaitOnPeer(t *testing.T) {
	h, origin, _, other := issue3639Home(t)
	t.Cleanup(h.cancel)
	other.SetStatusThreadSafe(session.StatusIdle)
	h.refreshSessionRenderSnapshot(nil)
	issue3639Select(t, h, origin.ID)
	unlock := other.HoldLockForTest()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	}()
	select {
	case <-done:
		unlock()
		if !h.sessionPickerDialog.IsVisible() {
			t.Fatal("x returned without opening the picker")
		}
	case <-time.After(time.Second):
		unlock()
		<-done
		t.Fatal("x did not open the picker within one second while a peer lock was held")
	}
}

func TestReview3639PickerDoesNotOfferNewlyStoppedTarget(t *testing.T) {
	h, origin, fork, other := issue3639Home(t)
	t.Cleanup(h.cancel)
	fork.SetStatusThreadSafe(session.StatusIdle)
	other.SetStatusThreadSafe(session.StatusIdle)
	h.refreshSessionRenderSnapshot(nil)
	other.SetStatusThreadSafe(session.StatusStopped)
	issue3639Select(t, h, origin.ID)
	h.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	if !h.sessionPickerDialog.IsVisible() {
		t.Fatal("picker did not open for the still-active target")
	}
	for _, target := range h.sessionPickerDialog.sessions {
		if target == other {
			t.Fatal("picker offered a stopped target using its earlier idle snapshot")
		}
	}
}

func TestReview3639LocalAndRemoteSearchLabelsKeepIdentity(t *testing.T) {
	h, origin, _, _ := issue3639Home(t)
	t.Cleanup(h.cancel)
	h.refreshSessionRenderSnapshot(nil)
	h.search.SetSize(120, 40)
	h.search.SetItems([]*session.Instance{origin})
	h.search.SetRemoteItems(map[string][]session.RemoteSessionInfo{
		"dev": {{ID: origin.ID, Title: "remote original", Tool: "claude", Status: "idle"}},
	})
	h.search.Show()
	origin.SetTitleThreadSafe("local renamed")
	h.refreshSessionRenderSnapshot(nil)
	view := h.View()
	for _, title := range []string{"local renamed", "remote original"} {
		if !strings.Contains(view, title) {
			t.Fatalf("search did not draw %q for its own row: %s", title, view)
		}
	}
	if strings.Contains(view, "experiment base") {
		t.Fatalf("search kept an earlier label after snapshot refresh: %s", view)
	}
}
