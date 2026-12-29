package main

import (
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// A pane respawn between the visit decision and its write rejects the visit;
// the command must not persist it to be replayed onto the replacement pane.
func TestSessionAck_RejectsVisitDuringPaneRespawn(t *testing.T) {
	home, id := seedWaitingClaudeSession(t, noVisit, 30*time.Second)
	storage, instances, _, err := loadSessionData(cliTestProfile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = storage.Close() })
	inst, message, _ := ResolveSession(id, instances)
	if inst == nil {
		t.Fatal(message)
	}
	pane := inst.GetTmuxSession()
	calls := 0
	session.SetMarkSeenHookForTest(func() {
		calls++
		if err := pane.RespawnPane("sleep 300"); err != nil {
			t.Fatalf("respawn pane: %v", err)
		}
	})
	t.Cleanup(func() { session.SetMarkSeenHookForTest(nil) })
	marked, err := acknowledgeSessionVisit(storage, inst, time.Now())
	if err != nil || marked || calls != 1 {
		t.Fatalf("marked=%v err=%v hook calls=%d; want rejected visit", marked, err, calls)
	}
	rows, err := openSubprocessDB(t, home).ReadAllStatuses()
	if err != nil || rows[id].Acknowledged {
		t.Fatalf("state.db acknowledged=%v err=%v; rejected visit must not be stored", rows[id].Acknowledged, err)
	}
}
