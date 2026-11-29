package ui

import (
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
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
	if len(rows) != 1 || !rows[0].SubstateObserved || rows[0].Substate != "" || rows[0].SubstateObservedAt.IsZero() {
		t.Fatalf("rows = %+v, want the polled pane-less session recorded with no substate", rows)
	}
}

// A polled session whose pane this process never classified has nothing to
// report: no row, rather than a fresh-looking "none".
func TestPersistPolledStatusesSkipsUnclassifiedPane(t *testing.T) {
	db, h := statusWriteFixture(t, "waiting", "")
	inst := &session.Instance{ID: "worker", Tool: "claude", Status: session.StatusWaiting}
	inst.SetTmuxSessionForTest(tmux.NewSession("worker-pane", t.TempDir()))

	h.persistPolledStatuses(db, []*session.Instance{inst})

	rows, err := db.ReadSessionStatusFeed()
	if err != nil {
		t.Fatalf("ReadSessionStatusFeed: %v", err)
	}
	if len(rows) != 1 || rows[0].SubstateObserved {
		t.Fatalf("rows = %+v, want no substate for a pane never classified", rows)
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

// Second review, F3: a non-empty substate goes through to the row.
func TestPersistPolledStatusesRecordsNonEmptySubstate(t *testing.T) {
	db, h := statusWriteFixture(t, "error", "")
	inst := &session.Instance{ID: "worker", Tool: "claude", Status: session.StatusError}
	inst.SetTmuxSessionForTest(tmux.NewSession("worker-pane", t.TempDir()))
	inst.SetTerminatedPaneSubstateForTest(session.SubstateProcessExited)

	h.persistPolledStatuses(db, []*session.Instance{inst})

	rows, err := db.ReadSessionStatusFeed()
	if err != nil {
		t.Fatalf("ReadSessionStatusFeed: %v", err)
	}
	if len(rows) != 1 || rows[0].Substate != string(session.SubstateProcessExited) {
		t.Fatalf("rows = %+v, want process-exited recorded", rows)
	}
}
