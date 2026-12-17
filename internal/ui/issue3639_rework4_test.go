package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

// Fourth rework of #3639.

// issue3639ReturnsWithin runs draw and fails when it has not returned in
// limit: a draw path that queues behind another session's Instance.mu.
func issue3639ReturnsWithin(t *testing.T, what string, limit time.Duration, draw func() string) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = draw()
	}()
	select {
	case <-done:
	case <-time.After(limit):
		t.Errorf("%s: BLOCKED > %s behind another session's lock (#1753)", what, limit)
		// Let the caller release the lock; the goroutine then returns.
	}
}

// Draw paths never take another session's Instance.mu: UpdateStatus holds it
// as a writer across tmux calls (2-3 s caps), and a reader queued behind it
// stalls View() (#1753, the black screen). With the lock held the way
// UpdateStatus holds it, each renderer must return within 1 s.
func TestIssue3639_DrawPathsDoNotWaitOnOtherSessionsLock(t *testing.T) {
	h, origin, fork, other := issue3639Home(t)
	h.embeddedLayout = false
	h.refreshSessionRenderSnapshot(nil) // steady state: every row is in the snapshot

	probe := func(held *session.Instance, what string, draw func() string) {
		t.Helper()
		release := held.HoldLockForTest()
		issue3639ReturnsWithin(t, what, time.Second, draw)
		release()
	}

	probe(origin, "forkOriginLine (origin mu held)", func() string { return h.forkOriginLine(fork) })
	probe(origin, "forkRowBadge (origin mu held)", func() string { return h.forkRowBadge(fork, false) })
	issue3639Select(t, h, fork.ID)
	probe(origin, "fork preview pane (origin mu held)", func() string { return h.renderPreviewPane(100, 30) })

	group := h.groupTree.Groups["lab"]
	if group == nil {
		t.Fatal("no lab group")
	}
	probe(other, "renderGroupPreview (member mu held)", func() string { return h.renderGroupPreview(group, 100, 30) })
	h.search.SetSize(100, 30)
	h.search.SetItems([]*session.Instance{origin, other})
	h.search.Show()
	probe(other, "search overlay (result mu held)", h.search.View)

	picker := NewSessionPickerDialog()
	picker.SetSize(100, 30)
	picker.Show(origin, []*session.Instance{origin, other})
	probe(other, "session picker (row mu held)", picker.View)
	probe(origin, "session picker (source mu held)", picker.View)

	// The lock-free reads still draw the current, cleaned titles.
	if got, want := h.forkOriginLine(fork), forkGlyph+" fork of experiment base"; got != want {
		t.Fatalf("forkOriginLine = %q, want %q", got, want)
	}
	if got := ansi.Strip(h.renderGroupPreview(group, 100, 30)); !strings.Contains(got, "unrelated") {
		t.Fatalf("group preview lost the member title:\n%s", got)
	}
}

// A rename after the snapshot shows in the origin line once the snapshot
// refreshes, as it does on the rows.
func TestIssue3639_OriginLineFollowsRenameViaSnapshot(t *testing.T) {
	h, origin, fork, _ := issue3639Home(t)
	h.refreshSessionRenderSnapshot(nil)
	origin.SetTitleThreadSafe("renamed base")
	h.refreshSessionRenderSnapshot(nil)
	if got, want := h.forkOriginLine(fork), forkGlyph+" fork of renamed base"; got != want {
		t.Fatalf("forkOriginLine = %q, want %q", got, want)
	}
}

// The default fleet poll asks for active rows only, so an archived origin is
// simply not loaded: the preview must not call it deleted. It names the
// origin by its short id until a listing that holds archived rows lands, and
// says deleted only when such a complete listing lacks it.
func TestIssue3639_RemoteActiveOnlyPollMissIsNotDeleted(t *testing.T) {
	origin := session.RemoteSessionInfo{ID: "origin-r", Title: "remote base", Tool: "claude", Status: "stopped", Archived: true}
	fork := session.RemoteSessionInfo{ID: "fork-r", Title: "remote base (fork)", Tool: "claude", Status: "idle", ForkedFrom: "origin-r"}
	preview := func(h *Home) string {
		rs := fork
		rs.RemoteName = "dev"
		return ansi.Strip(h.renderRemotePreview(session.Item{Type: session.ItemTypeRemoteSession, RemoteName: "dev", RemoteSession: &rs}, 100, 30))
	}

	runner := newFakeSyncRunner([]session.RemoteSessionInfo{fork}, []session.RemoteSessionInfo{origin}, nil)
	h := newSyncHome(t, runner)
	h.remoteFocusPrimed = map[string]bool{"dev": true}
	h.Update(pollDev(h))
	got := preview(h)
	if strings.Contains(got, forkOriginDeletedLabel) {
		t.Fatalf("active-only poll calls a merely unlisted (archived) origin deleted:\n%s", got)
	}
	if !strings.Contains(got, forkGlyph+" fork of origin-r") {
		t.Fatalf("active-only poll: want the origin named by its short id:\n%s", got)
	}

	h.changeStatusFilter(FilterModeArchived)
	h.Update(pollDev(h))
	if got := preview(h); !strings.Contains(got, forkGlyph+" fork of remote base") {
		t.Fatalf("archived poll: want the archived origin's title:\n%s", got)
	}

	// A complete listing (active and archived) without the origin: deleted.
	gone := newFakeSyncRunner([]session.RemoteSessionInfo{fork}, nil, nil)
	h = newSyncHome(t, gone)
	h.remoteFocusPrimed = map[string]bool{"dev": true}
	h.changeStatusFilter(FilterModeArchived)
	_, lookup := h.Update(pollDev(h))
	// Fifth rework: the listing alone does not say deleted; its exact
	// lookup across both scopes does.
	if got := preview(h); strings.Contains(got, forkOriginDeletedLabel) {
		t.Fatalf("a two-scope listing alone must not say deleted:\n%s", got)
	}
	issue3639RunLookups(t, h, lookup)
	if got := preview(h); !strings.Contains(got, forkGlyph+" fork of "+forkOriginDeletedLabel) {
		t.Fatalf("complete listing without the origin: want %s:\n%s", forkOriginDeletedLabel, got)
	}
	// Back to active-only polls: the listing is no longer complete.
	h.changeStatusFilter(FilterModeArchived)
	h.Update(pollDev(h))
	if got := preview(h); strings.Contains(got, forkOriginDeletedLabel) {
		t.Fatalf("active-only poll after leaving the archived view still claims deleted:\n%s", got)
	}
}

// The local lookup keys on the exact stored id: a source whose id carries a
// trailing space is found, and a different row with the trimmed id is not
// taken for it.
func TestIssue3639_LocalOriginLookupKeepsExactID(t *testing.T) {
	h, origin, fork, other := issue3639Home(t)
	h.instancesMu.Lock()
	delete(h.instanceByID, origin.ID)
	origin.ID = "legacy-origin "
	h.instanceByID[origin.ID] = origin
	delete(h.instanceByID, other.ID)
	other.ID = "legacy-origin"
	h.instanceByID[other.ID] = other
	h.instancesMu.Unlock()
	fork.ForkedFrom = "legacy-origin "
	if got := h.forkOrigin(fork); got != origin {
		id := "<nil>"
		if got != nil {
			id = got.ID
		}
		t.Fatalf("forkOrigin = %q, want the source with the exact stored id %q", id, origin.ID)
	}
	if got, want := h.forkOriginLine(fork), forkGlyph+" fork of experiment base"; got != want {
		t.Fatalf("forkOriginLine = %q, want %q", got, want)
	}
}

// The fork cue costs the classic list frame no allocations: the same list
// renders with the same allocation count with and without fork links
// (main's count; the review measured +8% per frame).
func TestIssue3639_ClassicListForkCueAddsNoAllocs(t *testing.T) {
	if testutil.RaceEnabled {
		// -race drops sync.Pool items at random (fmt's printers), so
		// allocation counts are not stable there.
		t.Skip("allocation counts are not stable under -race")
	}
	for _, set := range []string{"ascii", "unicode"} {
		h := issue3639AllocListHome(t, issue3639BenchTitleSets[set])
		h.refreshSessionRenderSnapshot(nil)
		_ = h.renderSessionList(58, 38)
		withForks := testing.AllocsPerRun(50, func() { _ = h.renderSessionList(58, 38) })

		h.instancesMu.RLock()
		for _, inst := range h.instances {
			inst.ForkedFrom = ""
		}
		h.instancesMu.RUnlock()
		_ = h.renderSessionList(58, 38)
		without := testing.AllocsPerRun(50, func() { _ = h.renderSessionList(58, 38) })
		if withForks > without {
			t.Errorf("%s: classic list allocs with fork cues = %.0f, without = %.0f; want no extra", set, withForks, without)
		}
	}
}

func issue3639AllocListHome(t *testing.T, titles []string) *Home {
	t.Helper()
	return issue3639BuildListHome(titles, false)
}
