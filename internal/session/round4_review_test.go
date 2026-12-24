package session

import (
	"testing"
	"time"
)

func TestRound3ReviewDelayedHistoryWithUnknownPaneStillWakes(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-10*time.Second))
	statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
	poll := func() { b.d.recordTerminalTurns("default", b.byID, statuses, nil) }
	poll()
	b.wantQuiet(t)

	// A permission request is retained in history, but async SessionStart
	// overwrote its status file before the daemon saw the request.
	appendHookHistoryLine(t, b.child.ID, "PermissionRequest", time.Now())
	time.Sleep(5250 * time.Millisecond)
	b.pane = SubstateNone
	poll()
	poll()
	b.wantWakes(t, 1, "an unreadable or unrecognized pane cannot establish that the request was answered")
}

func TestRound3ReviewNearbyBlockingHooksAreDistinct(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-10*time.Second))
	statuses := map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
	poll := func() { b.d.recordTerminalTurns("default", b.byID, statuses, nil) }
	poll()
	b.wantQuiet(t)

	b.pane = SubstateInteractiveMenu
	first := now.Add(-2 * time.Second)
	b.hookEvent("PermissionRequest", first)
	poll()
	b.wantWakes(t, 1, "the permission request")
	b.hookEvent("Notification", first.Add(500*time.Millisecond))
	poll()
	b.wantWakes(t, 2, "a distinct blocking event within 1.5 seconds")
}
