package ui

import (
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3220: the TUI's status write also records the substate of every
// session it polls, so `list --cached --json` can report it without a pane
// capture. Sessions another process owns are left to their owner.
func TestPersistPolledStatusesRecordsSubstate(t *testing.T) {
	db, h := statusWriteFixture(t, "waiting", "")
	inst := &session.Instance{ID: "worker", Tool: "shell", Status: session.StatusWaiting}

	h.persistPolledStatuses(db, []*session.Instance{inst})

	rows, err := db.ReadSessionStatusFeed()
	if err != nil {
		t.Fatalf("ReadSessionStatusFeed: %v", err)
	}
	if len(rows) != 1 || !rows[0].SubstateObserved || rows[0].SubstateObservedAt.IsZero() {
		t.Fatalf("rows = %+v, want the polled session's substate recorded", rows)
	}
}

func TestPersistPolledStatusesSkipsSubstateOfUnownedSession(t *testing.T) {
	db, h := statusWriteFixture(t, "waiting", "")
	h.claimPolling = true
	h.ownedSessions = map[string]bool{"someone-else": true}
	inst := &session.Instance{ID: "worker", Tool: "shell", Status: session.StatusWaiting}

	h.persistPolledStatuses(db, []*session.Instance{inst})

	rows, err := db.ReadSessionStatusFeed()
	if err != nil {
		t.Fatalf("ReadSessionStatusFeed: %v", err)
	}
	if len(rows) != 1 || rows[0].SubstateObserved {
		t.Fatalf("rows = %+v, want no substate for an unowned session", rows)
	}
}
