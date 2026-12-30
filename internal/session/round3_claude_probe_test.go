package session

import (
	"testing"
	"time"
)

// Round-2 nit 1: the blocking Notification's status write was overwritten by
// SessionStart before any pass read it, and its history line lands only after
// the boot was confirmed. The next poll at the same status must wake.
func TestR3Probe_LateHistoryLineAfterConfirmedBootWakes(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-10*time.Second))
	statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
	b.d.recordTerminalTurns("default", b.byID, statuses, nil)
	b.wantQuiet(t)
	appendHookHistoryLine(t, b.child.ID, "Notification", now.Add(-time.Second))
	b.d.recordTerminalTurns("default", b.byID, statuses, nil)
	b.wantWake(t)
}

// A menu that closes and a second menu that opens later (no turn between)
// must each reach the parent once the first record was read.
func TestR3Probe_SecondMenuWakesAgain(t *testing.T) {
	for _, aged := range []bool{false, true} {
		t.Run(map[bool]string{false: "within90s", true: "after90s"}[aged], func(t *testing.T) {
			now := time.Now()
			b := newUntokenedBoot(t, now.Add(-10*time.Second))
			statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
			poll := func() { b.d.recordTerminalTurns("default", b.byID, statuses, nil) }
			poll()
			b.wantQuiet(t)
			b.pane = SubstateInteractiveMenu
			poll()
			b.wantWake(t)
			if got := b.drain(t); len(got) != 1 {
				t.Fatalf("drain: %d", len(got))
			}
			b.pane = SubstateIdleAtEmptyPrompt
			poll()
			if aged {
				b.d.notifier.mu.Lock()
				rec := b.d.notifier.state.Records[b.child.ID]
				rec.At -= 120
				b.d.notifier.state.Records[b.child.ID] = rec
				b.d.notifier.mu.Unlock()
			}
			b.pane = SubstateInteractiveMenu
			poll()
			if got := b.inboxRecords(t); len(got) != 1 || !got[0].IsUrgent() || *b.sends != 2 {
				t.Fatalf("second menu must wake again: records=%d wakes=%d", len(got), *b.sends)
			}
		})
	}
}

// A menu appears with the TUI owning statuses (no cached substate): the pane
// is captured by bootAttention and the menu wakes.
func TestR3Probe_MenuWithNoCachedSubstateWakes(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-10*time.Second))
	statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
	b.d.recordTerminalTurns("default", b.byID, statuses, nil)
	b.wantQuiet(t)
	saved := turnCachedSubstate
	turnCachedSubstate = func(*Instance) Substate { return SubstateNone }
	t.Cleanup(func() { turnCachedSubstate = saved })
	b.pane = SubstateInteractiveMenu
	b.d.recordTerminalTurns("default", b.byID, statuses, nil)
	b.wantWake(t)
}

// A permission hook whose captured event the poll passes in (hookStatuses)
// after a confirmed boot, with the hook file already overwritten by a later
// SessionStart and no history line yet: must wake.
func TestR3Probe_PollCapturedHookAfterConfirmedBootWakes(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-10*time.Second))
	statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
	b.d.recordTerminalTurns("default", b.byID, statuses, nil)
	b.wantQuiet(t)
	captured := map[string]*HookStatus{b.child.ID: {Status: "waiting", Event: "PermissionRequest", UpdatedAt: now.Truncate(time.Second), ReceivedAt: now}}
	b.d.recordTerminalTurns("default", b.byID, statuses, captured)
	b.wantWake(t)
}

// Tokened fresh start (#2954): the parent drains the boot's info line before
// a menu opens at the same status. The menu must still wake the parent.
func TestR3Probe_TokenedMenuAfterDrainedInfoLineWakes(t *testing.T) {
	f := newTurnTestFixture(t)
	st := stubRestartPIDs(t)
	st.substate = string(SubstateIdleAtEmptyPrompt)
	cached := SubstateIdleAtEmptyPrompt
	prevCached := turnCachedSubstate
	t.Cleanup(func() { turnCachedSubstate = prevCached })
	turnCachedSubstate = func(*Instance) Substate { return cached }
	f.freshStart(time.Now().Add(-2 * time.Second))
	st.hook = sessionStartNow()
	hookHistory(t, f.child.ID, "SessionStart")
	f.d.recordTerminalTurns("default", f.byID, f.status("waiting"), nil)
	drained := f.drain(t)
	t.Logf("drained at boot: %d", len(drained))
	cached = SubstateInteractiveMenu
	f.d.recordTerminalTurns("default", f.byID, f.status("waiting"), nil)
	got := f.pending(t)
	if len(got) != 1 || got[0] != "urgent: " || *f.sends != 1 {
		t.Fatalf("menu after a drained info line must wake: records %q, wakes %d", got, *f.sends)
	}
}
