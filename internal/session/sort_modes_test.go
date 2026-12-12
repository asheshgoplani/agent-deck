package session

// Coverage for the attention and started sort modes (the TUI sort key's two
// new orders), plus the remote-row comparator that keeps fetched rows in the
// same order as local ones.
//
// The properties that matter:
//   - the OLDEST attention time sorts first inside a tier, so a session waiting
//     four hours outranks one waiting two (the reason the mode exists);
//   - an idle session (nothing running) outranks a busy one, and both sit
//     below error/waiting, and above parked (stopped) sessions;
//   - pins still win over the mode;
//   - `started` is newest first;
//   - a remote row with no timestamps sorts after every row whose time is
//     known instead of being treated as ancient;
//   - `creation` leaves the stored Order untouched (the K/J manual order).

import (
	"testing"
	"time"
)

func withSortMode(t *testing.T, mode string) {
	t.Helper()
	previous := CurrentGroupSortMode()
	SetGroupSortMode(mode)
	t.Cleanup(func() { SetGroupSortMode(previous) })
}

func sortedInstanceIDs(insts []*Instance) []string {
	ids := make([]string, len(insts))
	for i, inst := range insts {
		ids[i] = inst.ID
	}
	return ids
}

func assertIDs(t *testing.T, got []string, want ...string) {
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

func TestSortInstancesByActionable_AttentionLongestFirst(t *testing.T) {
	withSortMode(t, GroupSortAttention)
	now := time.Now()

	// Order deliberately inverts the wanted output so a regression to the
	// manual order shows up as a failure rather than a coincidence.
	idle4h := &Instance{ID: "idle-4h", Title: "idle four hours", GroupPath: "g", Order: 1, Status: StatusIdle}
	idle4h.ApplyObservedLastActivity(now.Add(-4 * time.Hour))
	idle2h := &Instance{ID: "idle-2h", Title: "idle two hours", GroupPath: "g", Order: 2, Status: StatusIdle}
	idle2h.ApplyObservedLastActivity(now.Add(-2 * time.Hour))
	running := &Instance{ID: "run", Title: "busy", GroupPath: "g", Order: 3, Status: StatusRunning}
	running.ApplyObservedLastActivity(now.Add(-6 * time.Hour))
	errSess := &Instance{ID: "err", Title: "broken", GroupPath: "g", Order: 4, Status: StatusError}
	errSess.ApplyObservedLastActivity(now.Add(-5 * time.Minute))
	stopped := &Instance{ID: "stop", Title: "parked", GroupPath: "g", Order: 5, Status: StatusStopped}
	stopped.ApplyObservedLastActivity(now.Add(-9 * time.Hour))

	tree := NewGroupTree([]*Instance{idle4h, idle2h, running, errSess, stopped})
	got := flattenSessionIDs(tree)
	// error first (its tier outranks everything), then the idle pair oldest
	// first, then the busy session, then the parked one.
	assertIDs(t, got, "err", "idle-4h", "idle-2h", "run", "stop")
}

// A waiting session is ordered by its last activity, not by the tmux tracker's
// waitingSince stamp. That stamp is reset to "now" by every unacknowledged
// Codex status refresh (ResetAcknowledged), which would put a four-hour wait
// below a two-hour one; last activity is fixed for the whole wait.
func TestSortInstancesByActionable_AttentionWaitingUsesLastActivity(t *testing.T) {
	withSortMode(t, GroupSortAttention)
	now := time.Now()

	old := &Instance{ID: "wait-old", Title: "waiting old", GroupPath: "g", Order: 2, Status: StatusWaiting, CreatedAt: now.Add(-9 * time.Hour)}
	old.ApplyObservedLastActivity(now.Add(-4 * time.Hour))
	recent := &Instance{ID: "wait-new", Title: "waiting new", GroupPath: "g", Order: 1, Status: StatusWaiting, CreatedAt: now.Add(-9 * time.Hour)}
	recent.ApplyObservedLastActivity(now.Add(-2 * time.Hour))

	tree := NewGroupTree([]*Instance{recent, old})
	assertIDs(t, flattenSessionIDs(tree), "wait-old", "wait-new")
}

func TestSortInstancesByActionable_AttentionHonorsPins(t *testing.T) {
	withSortMode(t, GroupSortAttention)
	now := time.Now()

	pinTop := &Instance{ID: "pin", Title: "pinned", GroupPath: "g", Order: 9, Pin: PinTop, Status: StatusStopped}
	pinTop.ApplyObservedLastActivity(now.Add(-30 * time.Hour))
	idle := &Instance{ID: "idle", Title: "idle", GroupPath: "g", Order: 1, Status: StatusIdle}
	idle.ApplyObservedLastActivity(now.Add(-4 * time.Hour))

	tree := NewGroupTree([]*Instance{idle, pinTop})
	assertIDs(t, flattenSessionIDs(tree), "pin", "idle")
}

func TestSortInstancesByActionable_StartedNewestFirst(t *testing.T) {
	withSortMode(t, GroupSortStarted)
	now := time.Now()

	oldest := &Instance{ID: "old", Title: "oldest", GroupPath: "g", Order: 1, CreatedAt: now.Add(-48 * time.Hour)}
	middle := &Instance{ID: "mid", Title: "middle", GroupPath: "g", Order: 2, CreatedAt: now.Add(-5 * time.Hour)}
	newest := &Instance{ID: "new", Title: "newest", GroupPath: "g", Order: 3, CreatedAt: now.Add(-1 * time.Minute)}

	tree := NewGroupTree([]*Instance{oldest, middle, newest})
	assertIDs(t, flattenSessionIDs(tree), "new", "mid", "old")
}

// Flatten must apply the mode live: the tree is built once (in creation
// order) and a mode switch only flips the cached mode, exactly what the TUI
// sort key does.
func TestFlatten_AppliesSortModeLive(t *testing.T) {
	withSortMode(t, GroupSortCreation)
	now := time.Now()

	a := &Instance{ID: "a", Title: "Alpha", GroupPath: "g", Order: 1, Status: StatusIdle}
	a.ApplyObservedLastActivity(now.Add(-10 * time.Minute))
	b := &Instance{ID: "b", Title: "Beta", GroupPath: "g", Order: 2, Status: StatusIdle}
	b.ApplyObservedLastActivity(now.Add(-4 * time.Hour))

	tree := NewGroupTree([]*Instance{a, b})
	flattenIDs := func() []string {
		var ids []string
		for _, item := range tree.Flatten() {
			if item.Type == ItemTypeSession && item.Session != nil {
				ids = append(ids, item.Session.ID)
			}
		}
		return ids
	}

	assertIDs(t, flattenIDs(), "a", "b") // creation order

	SetGroupSortMode(GroupSortAttention)
	assertIDs(t, flattenIDs(), "b", "a") // longest waiting first, no reload

	SetGroupSortMode(GroupSortAlphabetical)
	assertIDs(t, flattenIDs(), "a", "b") // Alpha before Beta

	SetGroupSortMode(GroupSortCreation)
	assertIDs(t, flattenIDs(), "a", "b") // group.Sessions was never mutated
}

func TestSortRemoteSessionInfos_AttentionLongestWaitingFirst(t *testing.T) {
	withSortMode(t, GroupSortAttention)
	now := time.Now()

	infos := []RemoteSessionInfo{
		{ID: "idle-2h", Title: "idle two", Status: "idle", LastActivityAt: now.Add(-2 * time.Hour).Format(time.RFC3339Nano), CreatedAt: now.Add(-10 * time.Hour).Format(time.RFC3339Nano)},
		{ID: "wait-4h", Title: "waiting four", Status: "waiting", WaitingSince: now.Add(-4 * time.Hour).Format(time.RFC3339Nano), CreatedAt: now.Add(-10 * time.Hour).Format(time.RFC3339Nano)},
		{ID: "idle-4h", Title: "idle four", Status: "idle", LastActivityAt: now.Add(-4 * time.Hour).Format(time.RFC3339Nano), CreatedAt: now.Add(-10 * time.Hour).Format(time.RFC3339Nano)},
		{ID: "no-times", Title: "old remote", Status: "idle"},
		{ID: "run", Title: "busy", Status: "running", LastActivityAt: now.Add(-8 * time.Hour).Format(time.RFC3339Nano)},
	}
	SortRemoteSessionInfos(infos)

	got := make([]string, len(infos))
	for i := range infos {
		got[i] = infos[i].ID
	}
	assertIDs(t, got, "wait-4h", "idle-4h", "idle-2h", "no-times", "run")
}

func TestSortRemoteSessionInfos_CreationLeavesOrderAlone(t *testing.T) {
	withSortMode(t, GroupSortCreation)
	infos := []RemoteSessionInfo{
		{ID: "z", Title: "Zulu", Status: "idle"},
		{ID: "a", Title: "Alpha", Status: "error"},
	}
	SortRemoteSessionInfos(infos)
	assertIDs(t, []string{infos[0].ID, infos[1].ID}, "z", "a")
}

func TestNextGroupSortMode_CyclesAndWraps(t *testing.T) {
	want := []string{
		GroupSortCreation, GroupSortAttention, GroupSortStarted,
		GroupSortAlphabetical, GroupSortActionable, GroupSortCreation,
	}
	mode := GroupSortCreation
	withSortMode(t, mode)
	for _, wantMode := range want {
		if got := CurrentGroupSortMode(); got != wantMode {
			t.Fatalf("mode = %q, want %q", got, wantMode)
		}
		mode = NextGroupSortMode(mode)
		SetGroupSortMode(mode)
	}
}

// The remote comparator must use the same tier function as the local one for
// the active mode: actionable ranks running above idle, attention ranks idle
// above running.
func TestSortRemoteSessionInfos_TierFollowsMode(t *testing.T) {
	now := time.Now()
	mk := func() []RemoteSessionInfo {
		return []RemoteSessionInfo{
			{ID: "idle", Title: "idle", Status: "idle", LastActivityAt: now.Add(-1 * time.Hour).Format(time.RFC3339Nano)},
			{ID: "run", Title: "run", Status: "running", LastActivityAt: now.Add(-4 * time.Hour).Format(time.RFC3339Nano)},
		}
	}

	withSortMode(t, GroupSortActionable)
	actionable := mk()
	SortRemoteSessionInfos(actionable)
	if actionable[0].ID != "run" {
		t.Fatalf("actionable mode must put running above idle: got %s first", actionable[0].ID)
	}

	withSortMode(t, GroupSortAttention)
	attention := mk()
	SortRemoteSessionInfos(attention)
	if attention[0].ID != "idle" {
		t.Fatalf("attention mode must put idle above running: got %s first", attention[0].ID)
	}
}

// flattenSessionIDs is the display order: what the TUI draws.
func flattenSessionIDs(tree *GroupTree) []string {
	var ids []string
	for _, item := range tree.Flatten() {
		if item.Type == ItemTypeSession && item.Session != nil {
			ids = append(ids, item.Session.ID)
		}
	}
	return ids
}

// The tree keeps group.Sessions in stored Order even when a sort mode is
// active: K/J swap by slice position and renumber Order from it, so a
// mode-sorted slice would move the wrong row and rewrite a manual order the
// user never saw.
func TestGroupTreeHoldsStoredOrderSoMoveTargetsTheRightRow(t *testing.T) {
	withSortMode(t, GroupSortAttention)
	now := time.Now()

	a := &Instance{ID: "a", Title: "a", GroupPath: "g", Order: 0, Status: StatusIdle}
	a.ApplyObservedLastActivity(now.Add(-10 * time.Minute))
	b := &Instance{ID: "b", Title: "b", GroupPath: "g", Order: 1, Status: StatusIdle}
	b.ApplyObservedLastActivity(now.Add(-4 * time.Hour))
	c := &Instance{ID: "c", Title: "c", GroupPath: "g", Order: 2, Status: StatusIdle}
	c.ApplyObservedLastActivity(now.Add(-2 * time.Hour))

	tree := NewGroupTree([]*Instance{a, b, c})

	// The tree itself is in Order, the display is in attention order.
	assertIDs(t, sortedInstanceIDs(tree.Groups["g"].Sessions), "a", "b", "c")
	assertIDs(t, flattenSessionIDs(tree), "b", "c", "a")

	// Back to manual: nothing was rewritten by the display sort.
	SetGroupSortMode(GroupSortCreation)
	assertIDs(t, flattenSessionIDs(tree), "a", "b", "c")

	// The maintainer's repro: move c up. It must swap c with the row above it
	// in the manual list (b), not with the row above it on screen (a).
	tree.MoveSessionUp(c)
	assertIDs(t, flattenSessionIDs(tree), "a", "c", "b")
	if a.Order != 0 || c.Order != 1 || b.Order != 2 {
		t.Fatalf("Order after the move = a%d c%d b%d, want 0/1/2", a.Order, c.Order, b.Order)
	}
}

// The order is held for SortRefreshInterval: a row whose activity moves does
// not reorder the list on the next repaint, only when the interval turns.
func TestAttentionOrderIsHeldBetweenRefreshes(t *testing.T) {
	previous := SortRefreshInterval
	t.Cleanup(func() { SortRefreshInterval = previous })
	withSortMode(t, GroupSortAttention)

	now := time.Now()
	first := &Instance{ID: "first", Title: "first", GroupPath: "g", Order: 0, Status: StatusIdle}
	first.ApplyObservedLastActivity(now.Add(-4 * time.Hour))
	second := &Instance{ID: "second", Title: "second", GroupPath: "g", Order: 1, Status: StatusIdle}
	second.ApplyObservedLastActivity(now.Add(-2 * time.Hour))

	tree := NewGroupTree([]*Instance{first, second})
	assertIDs(t, flattenSessionIDs(tree), "first", "second") // oldest first

	// A clock change inside the interval must not move anything.
	SortRefreshInterval = time.Hour
	first.ApplyObservedLastActivity(now.Add(-30 * time.Minute)) // now the newest
	assertIDs(t, flattenSessionIDs(tree), "first", "second")

	// Once the interval is up, the new order is picked up.
	SortRefreshInterval = 0
	assertIDs(t, flattenSessionIDs(tree), "second", "first")
}

// A running session is not waiting on anyone and its activity timestamp
// advances on every repaint: it must keep its stored position instead of
// chasing the clock, or the busiest rows are the ones that keep moving.
func TestAttentionKeepsRunningRowsInStoredOrder(t *testing.T) {
	withSortMode(t, GroupSortAttention)
	now := time.Now()

	slow := &Instance{ID: "slow", Title: "slow", GroupPath: "g", Order: 0, Status: StatusRunning}
	slow.ApplyObservedLastActivity(now.Add(-5 * time.Hour)) // long quiet, but running
	fast := &Instance{ID: "fast", Title: "fast", GroupPath: "g", Order: 1, Status: StatusRunning}
	fast.ApplyObservedLastActivity(now.Add(-1 * time.Second))
	waiting := &Instance{ID: "wait", Title: "wait", GroupPath: "g", Order: 2, Status: StatusWaiting}
	waiting.ApplyObservedLastActivity(now.Add(-1 * time.Minute))

	tree := NewGroupTree([]*Instance{slow, fast, waiting})
	// Waiting outranks running; the two running rows keep their stored order
	// (slow was Order 0) even though their clocks differ by hours.
	assertIDs(t, flattenSessionIDs(tree), "wait", "slow", "fast")

	// Activity moving again changes nothing while the row is running.
	slow.ApplyObservedLastActivity(now)
	// Exercise the comparator directly, outside the display hold.
	rows := []*Instance{fast, slow, waiting}
	SortInstancesByActionable(rows)
	assertIDs(t, sortedInstanceIDs(rows), "wait", "slow", "fast")
	assertIDs(t, flattenSessionIDs(tree), "wait", "slow", "fast")
}

// A pinned row is a display band, so K/J must skip it. The case that matters
// is a pin added after the tree was built: the stored slice is still
// [A, B, P] while the list draws [P, A, B], so moving B up must swap it with A
// and never with P (swapping with P would leave the display unchanged).
func TestMoveSessionSkipsOtherPinBands(t *testing.T) {
	withSortMode(t, GroupSortCreation)
	a := &Instance{ID: "a", Title: "a", GroupPath: "g", Order: 0, Status: StatusIdle}
	b := &Instance{ID: "b", Title: "b", GroupPath: "g", Order: 1, Status: StatusIdle}
	p := &Instance{ID: "p", Title: "p", GroupPath: "g", Order: 2, Status: StatusIdle}

	tree := NewGroupTree([]*Instance{a, b, p})
	p.Pin = PinTop // pinned live, after construction: stored order untouched
	assertIDs(t, flattenSessionIDs(tree), "p", "a", "b")

	tree.MoveSessionUp(b)
	assertIDs(t, flattenSessionIDs(tree), "p", "b", "a")
}

// Shift+Right parents a session to the row drawn above it. With a pin between
// the stored and the displayed neighbour, it must pick the displayed one.
func TestDemoteSessionUsesDisplayedPredecessor(t *testing.T) {
	withSortMode(t, GroupSortCreation)
	a := &Instance{ID: "a", Title: "a", GroupPath: "g", Order: 0, Status: StatusIdle}
	b := &Instance{ID: "b", Title: "b", GroupPath: "g", Order: 1, Status: StatusIdle}
	p := &Instance{ID: "p", Title: "p", GroupPath: "g", Order: 2, Status: StatusIdle}

	tree := NewGroupTree([]*Instance{a, b, p})
	p.Pin = PinTop // pinned live: stored [a, b, p], drawn [p, a, b]
	assertIDs(t, flattenSessionIDs(tree), "p", "a", "b")

	tree.DemoteSession(b)
	if b.ParentSessionID != "a" {
		t.Fatalf("b parented to %q, want the row drawn above it (a)", b.ParentSessionID)
	}
}

// A remote row with the zero created_at that old records carry is "unknown",
// not "the oldest wait imaginable".
func TestSortRemoteSessionInfos_ZeroCreatedAtIsUnknown(t *testing.T) {
	withSortMode(t, GroupSortAttention)
	now := time.Now()

	infos := []RemoteSessionInfo{
		{ID: "zero", Title: "zero time", Status: "idle", CreatedAt: "0001-01-01T00:00:00Z"},
		{ID: "known", Title: "known", Status: "idle", LastActivityAt: now.Add(-2 * time.Hour).Format(time.RFC3339Nano)},
	}
	SortRemoteSessionInfos(infos)
	assertIDs(t, []string{infos[0].ID, infos[1].ID}, "known", "zero")
}

// Remote waiting rows use the same clock as local ones: last activity. The
// remote's waiting_since is not preferred (local rows cannot trust the tmux
// waiting stamp, and one clock keeps a row and its local twin consistent).
func TestSortRemoteSessionInfos_WaitingUsesLastActivity(t *testing.T) {
	withSortMode(t, GroupSortAttention)
	now := time.Now()

	infos := []RemoteSessionInfo{
		{ID: "recent-wait", Title: "recent", Status: "waiting",
			WaitingSince:   now.Add(-1 * time.Minute).Format(time.RFC3339Nano),
			LastActivityAt: now.Add(-2 * time.Hour).Format(time.RFC3339Nano)},
		{ID: "old-wait", Title: "old", Status: "waiting",
			WaitingSince:   now.Add(-90 * time.Minute).Format(time.RFC3339Nano),
			LastActivityAt: now.Add(-4 * time.Hour).Format(time.RFC3339Nano)},
	}
	SortRemoteSessionInfos(infos)
	assertIDs(t, []string{infos[0].ID, infos[1].ID}, "old-wait", "recent-wait")
}

// Actionable mode ranks on the attach time, as local rows do: a remote row
// with a recent attach but old activity must not sink below one with an older
// attach and more recent activity. Both timestamps are now on the wire.
func TestSortRemoteSessionInfos_ActionableUsesLastAccess(t *testing.T) {
	withSortMode(t, GroupSortActionable)
	now := time.Now()

	infos := []RemoteSessionInfo{
		{ID: "attached-recently", Title: "attached recently", Status: "waiting",
			LastAccessedAt: now.Add(-1 * time.Minute).Format(time.RFC3339Nano),
			LastActivityAt: now.Add(-4 * time.Hour).Format(time.RFC3339Nano)},
		{ID: "attached-long-ago", Title: "attached long ago", Status: "waiting",
			LastAccessedAt: now.Add(-3 * time.Hour).Format(time.RFC3339Nano),
			LastActivityAt: now.Add(-2 * time.Hour).Format(time.RFC3339Nano)},
	}
	SortRemoteSessionInfos(infos)
	assertIDs(t, []string{infos[0].ID, infos[1].ID}, "attached-recently", "attached-long-ago")
}

func TestAttentionHoldSurvivesNewTree(t *testing.T) {
	withSortMode(t, GroupSortAttention)
	tree := func(status Status) *GroupTree {
		return NewGroupTree([]*Instance{
			{ID: "held-a", GroupPath: "hold-reload", Order: 0, Status: StatusWaiting},
			{ID: "held-b", GroupPath: "hold-reload", Order: 1, Status: status},
		})
	}
	assertIDs(t, flattenSessionIDs(tree(StatusRunning)), "held-a", "held-b")
	assertIDs(t, flattenSessionIDs(tree(StatusError)), "held-a", "held-b")
}

func TestSortModesFixedBands(t *testing.T) {
	for _, mode := range []string{GroupSortAttention, GroupSortStarted} {
		withSortMode(t, mode)
		rows := []*Instance{
			{ID: "last", Pin: PinBottom, Status: StatusError, CreatedAt: time.Now()},
			{ID: "normal"}, {ID: "first", Title: MaestroSessionTitle}, {ID: "top", Pin: PinTop},
		}
		SortInstancesByActionable(rows)
		assertIDs(t, sortedInstanceIDs(rows), "first", "top", "normal", "last")
	}
}

func TestSortRemoteSessionInfos_Started(t *testing.T) {
	withSortMode(t, GroupSortStarted)
	rows := []RemoteSessionInfo{
		{ID: "a"}, {ID: "b", CreatedAt: "2026-02-01T00:00:00Z"}, {ID: "c", CreatedAt: "2026-03-01T00:00:00Z"},
	}
	SortRemoteSessionInfos(rows)
	assertIDs(t, []string{rows[0].ID, rows[1].ID, rows[2].ID}, "c", "b", "a")
}

func TestSortRemoteSessionInfos_AttentionKeepsRunningOrder(t *testing.T) {
	withSortMode(t, GroupSortAttention)
	rows := []RemoteSessionInfo{
		{ID: "z", Title: "Zulu", Status: "running"},
		{ID: "a", Title: "Alpha", Status: "running"},
		{ID: "w", Title: "Wait", Status: "waiting"},
	}
	SortRemoteSessionInfos(rows)
	assertIDs(t, []string{rows[0].ID, rows[1].ID, rows[2].ID}, "w", "z", "a")
}
