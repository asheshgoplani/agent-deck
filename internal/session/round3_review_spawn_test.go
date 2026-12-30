package session

import (
	"testing"
	"time"
)

func TestRound3ReviewWrappedRestartRechecksFirstMenu(t *testing.T) {
	now := time.Now()
	boot := newUntokenedBoot(t, now.Add(-10*time.Second))
	statuses := map[string]string{boot.child.ID: "waiting"}
	boot.d.recordTerminalTurns("default", boot.byID, statuses, nil)
	boot.wantQuiet(t)

	// Restart keeps the persisted status waiting and replaces the spawn record.
	// The replacement draws a startup menu without a terminal hook or transcript.
	clearUntokenedRecords(boot.child.ID)
	spawned := now.Add(-2 * time.Second)
	boot.untokenedSpawn(t, spawned)
	boot.hookEvent("SessionStart", spawned.Add(time.Second))
	boot.pane = SubstateInteractiveMenu
	for range 3 {
		boot.d.recordTerminalTurns("default", boot.byID, statuses, nil)
	}
	if got := boot.inboxRecords(t); len(got) != 1 || !got[0].IsUrgent() || *boot.sends != 1 {
		t.Errorf("the replacement process's first startup menu must wake: records=%+v wakes=%d", got, *boot.sends)
		delete(boot.d.turnBaseline("default"), boot.child.ID)
		boot.d.recordTerminalTurns("default", boot.byID, statuses, nil)
		boot.wantWake(t)
	}
}
