// The sort key (default Alt+S) and the remote rows it must reorder.
//
// The key cycles manual → longest waiting → newest started → name → status on
// the same cached mode the loader uses, so pressing it must (a) advance the
// mode, (b) leave the stored manual order untouched, and (c) reorder fetched
// remote rows under the same key even when a manual overlay exists for that
// bucket.
package ui

import (
	"strings"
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
	home.sortModeOverride = ""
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
	home.cursor = manualFirst
	selected := home.captureSelectedItemIdentity()
	for _, wantMode := range want {
		pressSortKey(home)
		if home.captureSelectedItemIdentity() != selected {
			t.Fatal("sort key moved selection")
		}
		if got := session.CurrentGroupSortMode(); got != wantMode {
			t.Fatalf("after press: mode = %q, want %q", got, wantMode)
		}
	}
	if home.sortModeOverride != "" {
		t.Errorf("cycle left override %q", home.sortModeOverride)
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

	// Set the mode the way the key does: the machine's own choice overrides the
	// config default, and a previous test's saved ui_state may have restored
	// one already.
	home.sortModeOverride = session.GroupSortStarted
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

// The filter bar names the active sort mode (and only then), so a user who
// cycles it can see which order they are looking at.
func TestFilterBarShowsActiveSortMode(t *testing.T) {
	home, _ := buildTwoGroupHome(t)
	home.width, home.height = 140, 40
	home.sortModeOverride = ""
	session.SetGroupSortMode(session.GroupSortCreation)
	t.Cleanup(func() { session.SetGroupSortMode(session.GroupSortCreation) })

	// Manual is the default and adds nothing to the bar: the line stays exactly
	// as it was for users who never press the key (and the visualcheck goldens
	// stay valid).
	bar := stripAnsi(home.renderFilterBar())
	if strings.Contains(bar, "longest waiting") || strings.Contains(bar, "alt+s") {
		t.Fatalf("manual mode must not add a sort segment: %q", bar)
	}

	session.SetGroupSortMode(session.GroupSortAttention)
	if bar := stripAnsi(home.renderFilterBar()); !strings.Contains(bar, "longest waiting") {
		t.Fatalf("attention mode not shown in the filter bar: %q", bar)
	}

	home.width = 70 // narrow: the long label is shortened, the mode stays named
	if bar := stripAnsi(home.renderFilterBar()); !strings.Contains(bar, "waiting") {
		t.Fatalf("narrow attention label missing: %q", bar)
	}

	// An unbound key ([hotkeys].sort_order = "") must not be advertised beside
	// the mode: pressing what the bar shows would do nothing.
	home.width = 140
	home.hotkeys = map[string]string{hotkeySortOrder: ""}
	bar = stripAnsi(home.renderFilterBar())
	if strings.Contains(bar, "alt+s") {
		t.Fatalf("unbound sort key still advertised: %q", bar)
	}
	if !strings.Contains(bar, "longest waiting") {
		t.Fatalf("mode should still be named when the key is unbound: %q", bar)
	}
}

// The key's choice must survive a restart, and a config default that the user
// never overrode must NOT be frozen into ui_state (otherwise editing
// group_sort in config.toml later would have no effect).
func TestSortModePersistenceOnlyStoresExplicitChoice(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	session.SetGroupSortMode(session.GroupSortCreation)
	t.Cleanup(func() { session.SetGroupSortMode(session.GroupSortCreation) })

	storage, err := session.NewStorageWithProfile("_sort_restart")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { storage.Close() })

	rows := []*session.Instance{
		{ID: "s1", Title: "one", GroupPath: "g", Status: session.StatusIdle},
	}
	setup := func() *Home {
		h := NewHome()
		h.storage = storage
		h.groupTree = session.NewGroupTree(rows)
		h.instances = rows
		h.rebuildFlatItems()
		return h
	}

	// No key press: the configured mode is in force but must not be saved as an
	// override.
	unchosen := setup()
	unchosen.sortModeOverride = ""
	if err := unchosen.saveUIStateErr(); err != nil {
		t.Fatal(err)
	}
	restored := setup()
	restored.loadUIState()
	if restored.sortModeOverride != "" {
		t.Fatalf("an unset choice was persisted as %q", restored.sortModeOverride)
	}

	// One press: the chosen mode is saved and restored as an override.
	chosen := setup()
	chosen.sortModeOverride = ""
	pressSortKey(chosen) // creation -> attention
	if got := session.CurrentGroupSortMode(); got != session.GroupSortAttention {
		t.Fatalf("key did not advance the mode: %q", got)
	}
	if err := chosen.saveUIStateErr(); err != nil {
		t.Fatal(err)
	}
	after := setup()
	after.loadUIState()
	after.rebuildFlatItems()
	if after.sortModeOverride != session.GroupSortAttention {
		t.Fatalf("restored override = %q, want attention", after.sortModeOverride)
	}
}

func shiftUp(home *Home) {
	home.handleMainKey(tea.KeyMsg{Type: tea.KeyShiftUp})
}

// K/J swap slice positions and renumber Order (local) or write the manual
// overlay (remote). Neither means anything while a sort mode orders the list,
// and doing it silently rewrites a manual order the user cannot see until they
// switch back. Refuse it and say why.
func TestReorderRefusedWhileSortedLocalRow(t *testing.T) {
	home, _ := buildTwoGroupHome(t)
	home.sortModeOverride = ""
	session.SetGroupSortMode(session.GroupSortCreation)
	t.Cleanup(func() { session.SetGroupSortMode(session.GroupSortCreation) })

	alpha := home.groupTree.Groups["alpha"]
	before := make([]int, len(alpha.Sessions))
	for i, inst := range alpha.Sessions {
		before[i] = inst.Order
	}

	session.SetGroupSortMode(session.GroupSortAlphabetical)
	home.sortModeOverride = session.GroupSortAlphabetical
	home.rebuildFlatItems()
	home.cursor = sessionRowIndex(home)["a2"]
	shiftUp(home)

	for i, inst := range alpha.Sessions {
		if inst.Order != before[i] {
			t.Fatalf("Order rewritten while sorted: %s Order %d -> %d", inst.Title, before[i], inst.Order)
		}
	}
	if home.err == nil || !strings.Contains(home.err.Error(), "manual sort") {
		t.Fatalf("no refusal message shown: %v", home.err)
	}

	// In manual mode the same key still reorders.
	session.SetGroupSortMode(session.GroupSortCreation)
	home.sortModeOverride = ""
	home.rebuildFlatItems()
	home.cursor = sessionRowIndex(home)["a2"]
	shiftUp(home)
	if alpha.Sessions[0].Title != "a2" {
		t.Fatalf("manual reorder stopped working: first row is %q", alpha.Sessions[0].Title)
	}
}

func TestReorderRefusedWhileSortedRemoteRow(t *testing.T) {
	h := armHomeForRemoteReorder(t)
	session.SetGroupSortMode(session.GroupSortCreation)
	t.Cleanup(func() { session.SetGroupSortMode(session.GroupSortCreation) })

	session.SetGroupSortMode(session.GroupSortAlphabetical)
	h.sortModeOverride = session.GroupSortAlphabetical
	h.rebuildFlatItems()

	putCursorOnRemoteSession(t, h, "s-gamma")
	shiftUp(h)

	if got := h.remoteSessionOrder.forRemote("dev")["work"]; len(got) != 0 {
		t.Fatalf("manual remote overlay written while sorted: %v", got)
	}
	if h.err == nil || !strings.Contains(h.err.Error(), "manual sort") {
		t.Fatalf("no refusal message shown: %v", h.err)
	}
}

// The embedded flat sidebar replaces Flatten's sorted result with its own
// builder, so it must ask for the display order too — otherwise the mode has
// no effect there.
func TestFlatSidebarFollowsSortMode(t *testing.T) {
	home := NewHome()
	home.embeddedLayout = true
	home.width, home.height = 140, 40
	home.initialLoading = false
	rows := []*session.Instance{
		{ID: "z", Title: "Zulu", GroupPath: "g", Order: 0, Status: session.StatusIdle},
		{ID: "a", Title: "Alpha", GroupPath: "g", Order: 1, Status: session.StatusIdle},
	}
	home.groupTree = session.NewGroupTree(rows)
	home.sidebarMode = sidebarFlat
	home.sortModeOverride = session.GroupSortAlphabetical
	session.SetGroupSortMode(session.GroupSortAlphabetical)
	t.Cleanup(func() {
		session.SetGroupSortMode(session.GroupSortCreation)
		home.sidebarMode = sidebarGrouped
	})
	home.rebuildFlatItems()

	var ids []string
	for _, it := range home.flatItems {
		if it.Type == session.ItemTypeSession && it.Session != nil {
			ids = append(ids, it.Session.ID)
		}
	}
	if len(ids) != 2 || ids[0] != "a" || ids[1] != "z" {
		t.Fatalf("flat sidebar order = %v, want [a z] (alphabetical)", ids)
	}
}

// Demote picks the row drawn above the session; while a mode owns the order,
// that row is not the stored predecessor, so the key is refused.
func TestDemoteRefusedWhileSorted(t *testing.T) {
	home, _ := buildTwoGroupHome(t)
	home.sortModeOverride = ""
	session.SetGroupSortMode(session.GroupSortCreation)
	t.Cleanup(func() { session.SetGroupSortMode(session.GroupSortCreation) })

	session.SetGroupSortMode(session.GroupSortAlphabetical)
	home.sortModeOverride = session.GroupSortAlphabetical
	home.rebuildFlatItems()
	home.cursor = sessionRowIndex(home)["a2"]
	home.handleMainKey(tea.KeyMsg{Type: tea.KeyShiftRight})

	if home.groupTree.Groups["alpha"].Sessions[1].ParentSessionID != "" {
		t.Fatalf("a2 was parented while sorted")
	}
	if home.err == nil || !strings.Contains(home.err.Error(), "manual sort") {
		t.Fatalf("no refusal message shown: %v", home.err)
	}
}

// A settings save reloads config.toml (reapplying group_sort) without a
// rebuild; K must read the effective, overridden mode, not the stale cache.
func TestReorderUsesOverrideBeforeConfigReload(t *testing.T) {
	home, _ := buildTwoGroupHome(t)
	session.SetGroupSortMode(session.GroupSortCreation) // config's mode
	home.sortModeOverride = session.GroupSortAlphabetical
	t.Cleanup(func() {
		session.SetGroupSortMode(session.GroupSortCreation)
		home.sortModeOverride = ""
	})

	alpha := home.groupTree.Groups["alpha"]
	before := alpha.Sessions[1].Order
	home.cursor = sessionRowIndex(home)["a2"]
	shiftUp(home) // no rebuild before it: the override must win

	if alpha.Sessions[1].Order != before {
		t.Fatalf("Order rewritten by K under a stale config mode")
	}
	if home.err == nil || !strings.Contains(home.err.Error(), "manual sort") {
		t.Fatalf("no refusal message shown: %v", home.err)
	}
}

func TestSortedRebuildKeepsSelectedSession(t *testing.T) {
	oldMode, oldInterval := session.CurrentGroupSortMode(), session.SortRefreshInterval
	t.Cleanup(func() {
		session.SetGroupSortMode(oldMode)
		session.SortRefreshInterval = oldInterval
	})
	session.SortRefreshInterval = 0
	for _, mode := range []string{session.GroupSortAttention, session.GroupSortActionable} {
		for _, event := range []string{"rebuild", "tick"} {
			t.Run(mode+"/"+event, func(t *testing.T) {
				h, _ := buildTwoGroupHome(t)
				h.groupViewMode = session.GroupViewNormal
				h.sortModeOverride = mode
				for _, s := range h.instances {
					s.SetStatusThreadSafe(session.StatusRunning)
				}
				h.rebuildFlatItems()
				h.cursor = sessionRowIndex(h)["a1"]
				selected := h.captureSelectedItemIdentity()
				h.instances[2].SetStatusThreadSafe(session.StatusWaiting)
				if event == "tick" {
					h.Update(tickMsg(time.Now()))
				} else {
					h.rebuildFlatItems()
				}
				idx := sessionRowIndex(h)
				if idx["a3"] >= idx["a1"] {
					t.Fatalf("waiting session did not move up: %v", idx)
				}
				if got := h.captureSelectedItemIdentity(); got != selected {
					t.Fatalf("cursor moved from %+v to %+v", selected, got)
				}
			})
		}
	}
}

func TestRemoteRowsHoldOrderAcrossPolls(t *testing.T) {
	old := session.CurrentGroupSortMode()
	t.Cleanup(func() { session.SetGroupSortMode(old) })
	session.SetGroupSortMode(session.GroupSortAttention)
	rows := []session.RemoteSessionInfo{
		{ID: "first", Group: "g", Status: "waiting"},
		{ID: "second", Group: "g", Status: "running"},
	}
	build := func(host string) string {
		return remoteRowIDs(buildRemoteRows(host, rows, nil, nil, nil, nil, nil, nil))[0]
	}
	if got := build("alpha"); got != "first" {
		t.Fatalf("first poll: %s", got)
	}
	rows[1].Status = "error"
	rows[0], rows[1] = rows[1], rows[0]
	if got := build("alpha"); got != "first" {
		t.Errorf("second poll moved %s to the top within hold", got)
	}
	if got := build("beta"); got != "second" {
		t.Errorf("unrelated host inherited held order: %s", got)
	}
}
