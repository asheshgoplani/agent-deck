package ui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Fifth rework of #3639. The first three tests are the review's probes,
// kept as they were written.

// heldSearchLabel is the label a search row draws for an item the render
// snapshot does not hold: captured on the update loop, cleaned.
func heldSearchLabel(item *session.Instance) overlayLabel {
	var l overlayLabels
	l.hold([]*session.Instance{item})
	return l.label(item)
}

// issue3639RunLookups runs the commands an update returned and applies the
// exact origin lookups among their messages. Other messages are dropped; a
// command that does not answer in time (a timer) is left behind.
func issue3639RunLookups(t *testing.T, h *Home, cmd tea.Cmd) {
	t.Helper()
	applied := 0
	var run func(tea.Cmd)
	run = func(cmd tea.Cmd) {
		if cmd == nil {
			return
		}
		out := make(chan tea.Msg, 1)
		go func() { out <- cmd() }()
		var msg tea.Msg
		select {
		case msg = <-out:
		case <-time.After(2 * time.Second):
			return
		}
		switch m := msg.(type) {
		case tea.BatchMsg:
			for _, c := range m {
				run(c)
			}
		case remoteOriginLookupMsg:
			h.Update(m)
			applied++
		}
	}
	run(cmd)
	if applied == 0 {
		t.Fatal("the update started no origin lookup")
	}
}

func TestReview3639OverlayTitleReadsDuringRename(t *testing.T) {
	for _, overlay := range []string{"search", "picker"} {
		t.Run(overlay, func(t *testing.T) {
			h, origin, _, other := issue3639Home(t)
			h.refreshSessionRenderSnapshot(nil)
			if overlay == "search" {
				h.search.SetSize(100, 30)
				h.search.SetItems([]*session.Instance{origin, other})
				h.search.Show()
			} else {
				h.sessionPickerDialog.SetSize(100, 30)
				h.sessionPickerDialog.Show(origin, []*session.Instance{origin, other})
			}

			ready, done := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(done)
				<-ready
				for range 500 {
					origin.SetTitleThreadSafe("updated title")
					other.SetTitleThreadSafe("a second title")
					origin.SetTitleThreadSafe("origin")
					other.SetTitleThreadSafe("other")
				}
			}()
			close(ready)
			for range 100 {
				_ = h.View()
			}
			<-done
		})
	}
}

func TestReview3639ActiveFocusMissIsNotDeleted(t *testing.T) {
	origin := session.RemoteSessionInfo{ID: "origin-r", Title: "remote base", Tool: "claude", Status: "idle"}
	fork := session.RemoteSessionInfo{ID: "fork-r", Title: "remote base (fork)", Tool: "claude", Status: "idle", ForkedFrom: "origin-r"}
	runner := newFakeSyncRunner([]session.RemoteSessionInfo{origin, fork}, nil, nil)
	h := newSyncHome(t, runner)
	h.remoteFocusPrimed = map[string]bool{"dev": true}
	h.changeStatusFilter(FilterModeArchived)
	h.Update(pollDev(h))
	if got := h.remoteForkOriginLine("dev", &fork); got != forkGlyph+" fork of remote base" {
		t.Fatalf("initial active + archived listing: %q", got)
	}

	// The origin is archived on the remote. An active-only selection focus
	// removes the held active row before the next fleet listing arrives.
	h.changeStatusFilter(FilterModeArchived)
	origin.Archived = true
	*runner.active = []session.RemoteSessionInfo{fork}
	*runner.archived = []session.RemoteSessionInfo{origin}
	msg, ok := h.focusRemoteRow("dev", origin.ID)
	if !ok || len(msg.focusGone) != 1 || msg.focusGone[0] != origin.ID {
		t.Fatalf("expected the active focus to miss %q, got %v (%t)", origin.ID, msg.focusGone, ok)
	}
	h.Update(msg)
	if got := h.remoteForkOriginLine("dev", &fork); strings.Contains(got, forkOriginDeletedLabel) {
		t.Fatalf("active-only focus calls an archived origin deleted: %q", got)
	}
}

type review3639MovingOriginRunner struct {
	fakeSyncRunner
}

func (r review3639MovingOriginRunner) SyncSessions(ctx context.Context, scope string) (session.RemoteSyncResult, error) {
	res, err := r.fakeSyncRunner.SyncSessions(ctx, scope)
	if scope == session.RemoteSyncScopeActive {
		origin := (*r.archived)[0]
		origin.Archived = false
		*r.active = append(*r.active, origin)
		*r.archived = nil
	}
	return res, err
}

func TestReview3639ScopeTransitionMissIsNotDeleted(t *testing.T) {
	origin := session.RemoteSessionInfo{ID: "origin-r", Title: "remote base", Tool: "claude", Status: "idle", Archived: true}
	fork := session.RemoteSessionInfo{ID: "fork-r", Title: "remote base (fork)", Tool: "claude", Status: "idle", ForkedFrom: "origin-r"}
	runner := newFakeSyncRunner([]session.RemoteSessionInfo{fork}, []session.RemoteSessionInfo{origin}, nil)
	h := newSyncHome(t, runner)
	h.remoteFocusPrimed = map[string]bool{"dev": true}
	h.newRemoteFetchRunner = func(string, session.RemoteConfig) remoteFetchRunner {
		return review3639MovingOriginRunner{runner}
	}
	h.changeStatusFilter(FilterModeArchived)
	h.Update(pollDev(h))
	if got := h.remoteForkOriginLine("dev", &fork); strings.Contains(got, forkOriginDeletedLabel) {
		t.Fatalf("a two-scope poll calls an origin that moved from archived to active deleted: %q", got)
	}
}

// The scope-transition miss starts an exact lookup across both scopes. It
// finds the origin (now active), so the fork still does not say deleted, and
// the next listing names it.
func TestIssue3639_ScopeTransitionLookupFindsOrigin(t *testing.T) {
	origin := session.RemoteSessionInfo{ID: "origin-r", Title: "remote base", Tool: "claude", Status: "idle", Archived: true}
	fork := session.RemoteSessionInfo{ID: "fork-r", Title: "remote base (fork)", Tool: "claude", Status: "idle", ForkedFrom: "origin-r"}
	runner := newFakeSyncRunner([]session.RemoteSessionInfo{fork}, []session.RemoteSessionInfo{origin}, nil)
	h := newSyncHome(t, runner)
	h.remoteFocusPrimed = map[string]bool{"dev": true}
	h.newRemoteFetchRunner = func(string, session.RemoteConfig) remoteFetchRunner {
		return review3639MovingOriginRunner{runner}
	}
	h.changeStatusFilter(FilterModeArchived)
	_, cmd := h.Update(pollDev(h))
	issue3639RunLookups(t, h, cmd)
	if got := h.remoteForkOriginLine("dev", &fork); got != forkGlyph+" fork of origin-r" {
		t.Fatalf("after a lookup that found the origin: %q, want its short id", got)
	}
	if !strings.Contains(strings.Join(runner.Calls(), " "), "focus:all:origin-r") {
		t.Fatalf("lookup did not ask both scopes for the exact id: %v", runner.Calls())
	}
	h.newRemoteFetchRunner = func(string, session.RemoteConfig) remoteFetchRunner { return runner }
	h.Update(pollDev(h))
	if got := h.remoteForkOriginLine("dev", &fork); got != forkGlyph+" fork of remote base" {
		t.Fatalf("next listing: %q", got)
	}
}

// A deleted origin: a complete listing lacks it and the exact lookup finds it
// gone. A later active-only focus pass that drops rows makes the listing
// incomplete again, and the fork stops saying deleted.
func TestIssue3639_DeletedNeedsCompleteListingAndLookup(t *testing.T) {
	fork := session.RemoteSessionInfo{ID: "fork-r", Title: "remote base (fork)", Tool: "claude", Status: "idle", ForkedFrom: "origin-r"}
	other := session.RemoteSessionInfo{ID: "other-r", Title: "other", Tool: "claude", Status: "idle"}
	runner := newFakeSyncRunner([]session.RemoteSessionInfo{fork, other}, nil, nil)
	h := newSyncHome(t, runner)
	h.remoteFocusPrimed = map[string]bool{"dev": true}
	h.changeStatusFilter(FilterModeArchived)
	_, cmd := h.Update(pollDev(h))
	if got := h.remoteForkOriginLine("dev", &fork); strings.Contains(got, forkOriginDeletedLabel) {
		t.Fatalf("before the lookup answered: %q", got)
	}
	issue3639RunLookups(t, h, cmd)
	if got, want := h.remoteForkOriginLine("dev", &fork), forkGlyph+" fork of "+forkOriginDeletedLabel; got != want {
		t.Fatalf("complete listing + lookup: %q, want %q", got, want)
	}

	*runner.active = []session.RemoteSessionInfo{fork}
	msg, ok := h.focusRemoteRow("dev", other.ID)
	if !ok || len(msg.focusGone) != 1 {
		t.Fatalf("expected the focus to miss %q: %v (%t)", other.ID, msg.focusGone, ok)
	}
	h.Update(msg)
	if got := h.remoteForkOriginLine("dev", &fork); strings.Contains(got, forkOriginDeletedLabel) {
		t.Fatalf("after an active-only focus dropped rows: %q", got)
	}
}

// A failed lookup records nothing: the origin keeps its short id.
func TestIssue3639_FailedOriginLookupIsNotDeleted(t *testing.T) {
	h := issue3639RemoteHome(t, []session.RemoteSessionInfo{issue3639RemoteFork})
	h.remoteListComplete = map[string]bool{"lab": true}
	h.remoteOriginLookups = map[string]map[string]bool{"lab": {"origin-r": true}}
	h.Update(remoteOriginLookupMsg{remote: "lab", ids: []string{"origin-r"}, err: context.DeadlineExceeded})
	if got := h.remoteForkOriginLine("lab", &issue3639RemoteFork); strings.Contains(got, forkOriginDeletedLabel) {
		t.Fatalf("failed lookup: %q", got)
	}
	if h.remoteOriginLookups["lab"]["origin-r"] {
		t.Fatal("a failed lookup stays in flight and is never asked again")
	}
}

// The overlays draw from the render snapshot, so with another session's
// Instance.mu held (a status sweep) they return at once, for a session in
// the snapshot and for one added after it (drawn by its ID while its lock
// is busy).
func TestIssue3639_OverlaysDoNotWaitOnLocks(t *testing.T) {
	h, origin, _, other := issue3639Home(t)
	h.refreshSessionRenderSnapshot(nil)
	late := session.NewInstanceWithGroupAndTool("late arrival", "/tmp/late", "lab", "claude")
	late.ID = "late-3639"
	items := []*session.Instance{origin, other, late}

	release := late.HoldLockForTest()
	h.search.SetSize(100, 30)
	h.search.SetItems(items)
	h.search.Show()
	h.sessionPickerDialog.SetSize(100, 30)
	h.sessionPickerDialog.Show(origin, items)
	releaseOther := other.HoldLockForTest()
	releaseOrigin := origin.HoldLockForTest()
	issue3639ReturnsWithin(t, "search overlay", time.Second, h.search.View)
	issue3639ReturnsWithin(t, "session picker", time.Second, h.sessionPickerDialog.View)
	issue3639ReturnsWithin(t, "home view", time.Second, h.View)
	view := ansi.Strip(h.search.View())
	releaseOrigin()
	releaseOther()
	release()
	for _, want := range []string{"unrelated", "late-3639"} {
		if !strings.Contains(view, want) {
			t.Fatalf("search lost %q:\n%s", want, view)
		}
	}

	// Filled while the late session's lock is free, it draws its title.
	h.search.SetItems(items)
	if view := ansi.Strip(h.search.View()); !strings.Contains(view, "late arrival") {
		t.Fatalf("search lost the late session's title:\n%s", view)
	}
	// A rename reaches the overlays with the next snapshot refresh.
	other.SetTitleThreadSafe("renamed\u202e other")
	h.refreshSessionRenderSnapshot(nil)
	if view := ansi.Strip(h.sessionPickerDialog.View()); !strings.Contains(view, "renamed other") {
		t.Fatalf("picker missed the rename or the cleaning:\n%s", view)
	}
}
