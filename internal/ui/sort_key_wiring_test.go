// The sort key (default Alt+S) and the remote rows it must reorder.
//
// The key cycles manual → longest waiting → newest started → name → status on
// the same cached mode the loader uses, so pressing it must (a) advance the
// mode, (b) leave the stored manual order untouched, and (c) reorder fetched
// remote rows under the same key even when a manual overlay exists for that
// bucket.
package ui

import (
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func pressSortKey(home *Home) {
	home.handleMainKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}, Alt: true})
}

func TestSortKeyCyclesModesAndRestoresManualOrder(t *testing.T) {
	home, idx := buildTwoGroupHome(t)
	session.SetGroupSortMode(session.GroupSortCreation)
	t.Cleanup(func() { session.SetGroupSortMode(session.GroupSortCreation) })
	home.rebuildFlatItems()

	manualFirst, manualLast := idx["a1"], idx["a3"]
	if manualLast < manualFirst {
		t.Fatalf("creation order not in Order sequence: a1=%d a3=%d", manualFirst, manualLast)
	}

	want := []string{
		session.GroupSortAttention,
		session.GroupSortStarted,
		session.GroupSortAlphabetical,
		session.GroupSortActionable,
		session.GroupSortCreation,
	}
	for _, wantMode := range want {
		pressSortKey(home)
		if got := session.CurrentGroupSortMode(); got != wantMode {
			t.Fatalf("after press: mode = %q, want %q", got, wantMode)
		}
	}
	// Back on manual: the list must be exactly what it was before the cycling,
	// because group.Sessions and Order were never touched.
	if idxAgain := sessionRowIndex(home); idxAgain["a1"] != manualFirst || idxAgain["a3"] != manualLast {
		t.Fatalf("manual order not restored: before a1=%d a3=%d, after a1=%d a3=%d",
			manualFirst, manualLast, idxAgain["a1"], idxAgain["a3"])
	}
}

func TestSortKeyNewestStartedFirst(t *testing.T) {
	home, _ := buildTwoGroupHome(t)
	session.SetGroupSortMode(session.GroupSortCreation)
	t.Cleanup(func() { session.SetGroupSortMode(session.GroupSortCreation) })

	// a1 is the oldest, a3 the newest (NewInstanceWithTool stamps CreatedAt in
	// creation order but to the same instant in fast tests, so set them
	// explicitly to make the expected order unambiguous).
	now := time.Now()
	home.groupTree.Groups["alpha"].Sessions[0].CreatedAt = now.Add(-72 * time.Hour)
	home.groupTree.Groups["alpha"].Sessions[1].CreatedAt = now.Add(-5 * time.Hour)
	home.groupTree.Groups["alpha"].Sessions[2].CreatedAt = now.Add(-1 * time.Minute)

	session.SetGroupSortMode(session.GroupSortStarted)
	home.rebuildFlatItems()

	idx := sessionRowIndex(home)
	if !(idx["a3"] < idx["a2"] && idx["a2"] < idx["a1"]) {
		t.Fatalf("started mode should be newest first: a3=%d a2=%d a1=%d", idx["a3"], idx["a2"], idx["a1"])
	}
}

func sessionRowIndex(home *Home) map[string]int {
	idx := map[string]int{}
	for i, it := range home.flatItems {
		if it.Type == session.ItemTypeSession && it.Session != nil {
			idx[it.Session.Title] = i
		}
	}
	return idx
}

func remoteRowIDs(items []session.Item) []string {
	var ids []string
	for _, it := range items {
		if it.Type == session.ItemTypeRemoteSession && it.RemoteSession != nil {
			ids = append(ids, it.RemoteSession.ID)
		}
	}
	return ids
}

func TestBuildRemoteRowsSortModeOrdersRows(t *testing.T) {
	session.SetGroupSortMode(session.GroupSortCreation)
	t.Cleanup(func() { session.SetGroupSortMode(session.GroupSortCreation) })

	now := time.Now()
	ts := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339Nano) }
	rows := []session.RemoteSessionInfo{
		{ID: "idle-2h", Title: "idle two", Group: "g", Status: "idle", LastActivityAt: ts(-2 * time.Hour)},
		{ID: "wait-4h", Title: "waiting four", Group: "g", Status: "waiting", WaitingSince: ts(-4 * time.Hour)},
		{ID: "idle-4h", Title: "idle four", Group: "g", Status: "idle", LastActivityAt: ts(-4 * time.Hour)},
	}
	// A manual overlay that would put them in a different order: a sort mode
	// must replace it, creation mode must honor it.
	overlay := map[string][]string{"g": {"idle-2h", "idle-4h", "wait-4h"}}
	build := func() []string {
		return remoteRowIDs(buildRemoteRows("host", rows, nil, overlay, nil, nil, nil, nil))
	}

	if got := build(); len(got) != 3 || got[0] != "idle-2h" {
		t.Fatalf("creation mode must keep the manual overlay: got %v", got)
	}

	session.SetGroupSortMode(session.GroupSortAttention)
	if got := build(); len(got) != 3 || got[0] != "wait-4h" || got[1] != "idle-4h" || got[2] != "idle-2h" {
		t.Fatalf("attention mode must ignore the overlay and sort longest first: got %v", got)
	}

	session.SetGroupSortMode(session.GroupSortAlphabetical)
	if got := build(); len(got) != 3 || got[0] != "idle-4h" || got[1] != "idle-2h" || got[2] != "wait-4h" {
		// Titles: "idle four" < "idle two" < "waiting four".
		t.Fatalf("alphabetical mode order: got %v", got)
	}
}
