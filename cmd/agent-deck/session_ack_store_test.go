package main

import (
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

func TestSessionAck_StoreReportsFailureAndConcurrentChange(t *testing.T) {
	home, id := seedWaitingClaudeSession(t, noVisit, 30*time.Second)
	db := openSubprocessDB(t, home)
	inst := &session.Instance{ID: id, Tool: "claude"}

	// A later running write wins over the earlier status the caller loaded.
	setStoredStatus(t, home, id, session.StatusRunning)
	marked, err := storeAttachVisit(db, inst, session.StatusWaiting, time.Now())
	if err != nil || marked {
		t.Fatalf("concurrent running state: marked=%v err=%v; want false, nil", marked, err)
	}
	rows, err := db.ReadAllStatuses()
	if err != nil || rows[id].Acknowledged {
		t.Fatalf("concurrent running state: rows=%v err=%v; must remain unacknowledged", rows, err)
	}

	if marked, err = storeAttachVisit(nil, inst, session.StatusWaiting, time.Now()); err == nil || marked {
		t.Fatalf("missing database: marked=%v err=%v; want false and error", marked, err)
	}

	closed, err := statedb.Open(db.Path())
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	if marked, err = storeAttachVisit(closed, inst, session.StatusWaiting, time.Now()); err == nil || marked {
		t.Fatalf("closed database: marked=%v err=%v; want false and error", marked, err)
	}
}
