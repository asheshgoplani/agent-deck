package menudata

// The web UI's session list is this snapshot, and its order comes from
// GroupTree.Flatten — which applies the active group sort mode. These tests pin
// that the mode reaches the wire, so a web client and the TUI show the same
// order for the same state (review finding on the sort feature: the setting is
// documented to order the web UI, so it needs a test on this surface).

import (
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func snapshotSessionTitles(t *testing.T, instances []*session.Instance) []string {
	t.Helper()
	snap := BuildMenuSnapshot("default", instances, nil, time.Now())
	var titles []string
	for _, item := range snap.Items {
		if item.Type == MenuItemTypeSession && item.Session != nil {
			titles = append(titles, item.Session.Title)
		}
	}
	return titles
}

func assertTitleOrder(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestBuildMenuSnapshotFollowsGroupSortMode(t *testing.T) {
	previous := session.CurrentGroupSortMode()
	t.Cleanup(func() { session.SetGroupSortMode(previous) })

	now := time.Now()
	waiting := session.NewInstanceWithTool("waiting-row", "/tmp/w", "claude")
	waiting.ID, waiting.GroupPath, waiting.Order = "w", "g", 1
	waiting.Status = session.StatusWaiting
	waiting.ApplyObservedLastActivity(now.Add(-4 * time.Hour))

	idleOld := session.NewInstanceWithTool("idle-old-row", "/tmp/io", "claude")
	idleOld.ID, idleOld.GroupPath, idleOld.Order = "io", "g", 2
	idleOld.Status = session.StatusIdle
	idleOld.ApplyObservedLastActivity(now.Add(-6 * time.Hour))

	idleNew := session.NewInstanceWithTool("idle-new-row", "/tmp/in", "claude")
	idleNew.ID, idleNew.GroupPath, idleNew.Order = "in", "g", 3
	idleNew.Status = session.StatusIdle
	idleNew.ApplyObservedLastActivity(now.Add(-1 * time.Hour))

	alpha := session.NewInstanceWithTool("alpha-row", "/tmp/a", "claude")
	alpha.ID, alpha.GroupPath, alpha.Order = "a", "g", 4
	alpha.Status = session.StatusIdle
	alpha.ApplyObservedLastActivity(now.Add(-2 * time.Hour))

	instances := []*session.Instance{waiting, idleOld, idleNew, alpha}

	// Creation (default): the stored Order, untouched.
	session.SetGroupSortMode(session.GroupSortCreation)
	assertTitleOrder(t, snapshotSessionTitles(t, instances),
		"waiting-row", "idle-old-row", "idle-new-row", "alpha-row")

	// Longest waiting: waiting tier first, then idle oldest first.
	session.SetGroupSortMode(session.GroupSortAttention)
	assertTitleOrder(t, snapshotSessionTitles(t, instances),
		"waiting-row", "idle-old-row", "alpha-row", "idle-new-row")

	// Name: case-insensitive title order.
	session.SetGroupSortMode(session.GroupSortAlphabetical)
	assertTitleOrder(t, snapshotSessionTitles(t, instances),
		"alpha-row", "idle-new-row", "idle-old-row", "waiting-row")

	// Back to creation: the tree's stored order was never mutated.
	session.SetGroupSortMode(session.GroupSortCreation)
	assertTitleOrder(t, snapshotSessionTitles(t, instances),
		"waiting-row", "idle-old-row", "idle-new-row", "alpha-row")
}

func TestMenuSnapshotHoldsAttentionOrderAcrossReloads(t *testing.T) {
	// Warm the config cache before overriding the sort mode for this test.
	if _, err := session.LoadUserConfig(); err != nil {
		t.Fatal(err)
	}
	previous, interval := session.CurrentGroupSortMode(), session.SortRefreshInterval
	t.Cleanup(func() {
		session.SetGroupSortMode(previous)
		session.SortRefreshInterval = interval
	})
	session.SetGroupSortMode(session.GroupSortAttention)
	// The display order survives tree rebuilds and repeated test runs (-count).
	// Share IDs across these reloads, but not with the previous run's final order.
	firstID, secondID := session.GenerateID(), session.GenerateID()
	snapshot := func(status session.Status) []string {
		return snapshotSessionTitles(t, []*session.Instance{
			{ID: firstID, Title: "first", GroupPath: "reload", Status: session.StatusWaiting},
			{ID: secondID, Title: "second", GroupPath: "reload", Status: status},
		})
	}
	assertTitleOrder(t, snapshot(session.StatusRunning), "first", "second")
	assertTitleOrder(t, snapshot(session.StatusError), "first", "second")
	session.SortRefreshInterval = 0
	assertTitleOrder(t, snapshot(session.StatusError), "second", "first")
}
