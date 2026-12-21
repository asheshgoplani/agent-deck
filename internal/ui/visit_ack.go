package ui

import (
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// acknowledgeVisit records that the user looked at inst: the in-memory seen
// mark and visit time, and the acknowledged row in state.db so other
// processes (another TUI, a web server) see it. Every surface that shows a
// session to its owner (attach, embedded focus, notification switch, a web
// visit) writes the mark through here, so they cannot drift apart.
func acknowledgeVisit(inst *session.Instance) {
	acknowledgeVisitAt(inst, time.Now())
}

// acknowledgeVisitAt is acknowledgeVisit for a visit observed at at. A web
// visit (#3472) passes the time the route read the status, a little before
// this write, so a turn that ends in between stays unseen.
func acknowledgeVisitAt(inst *session.Instance, at time.Time) {
	_ = acknowledgeVisitIn(statedb.GetGlobal(), inst, at)
}

// acknowledgeVisitIn is acknowledgeVisitAt writing through db, which may be
// nil (memory only). It returns the write's error.
func acknowledgeVisitIn(db *statedb.StateDB, inst *session.Instance, at time.Time) error {
	inst.AcknowledgeVisitAt(at)
	if db == nil {
		return nil
	}
	marked, err := db.SetAcknowledgedAt(inst.ID, at)
	if err != nil {
		return err
	}
	if !marked {
		storeShownWaitingAndAck(db, inst, at)
	}
	return nil
}

// storeShownWaitingAndAck handles a visit whose ack matched no row because
// state.db still holds running or starting while this process shows the
// session waiting: the incremental status poll updates memory and the
// screen seconds before the sweep persists the status. As the headless
// visit does, it stores the waiting the user saw, conditional on the row
// still holding what was read (a writer that changed it in between wins),
// and retries the ack.
func storeShownWaitingAndAck(db *statedb.StateDB, inst *session.Instance, at time.Time) {
	if inst.GetStatusThreadSafe() != session.StatusWaiting {
		return
	}
	rows, err := db.ReadAllStatuses()
	if err != nil {
		return
	}
	row, ok := rows[inst.ID]
	if !ok {
		return
	}
	if stored := session.Status(row.Status); stored != session.StatusRunning && stored != session.StatusStarting {
		return
	}
	if applied, err := db.WriteStatusIfCurrent(inst.ID, row.Status, string(session.StatusWaiting), row.Tool); err != nil || !applied {
		return
	}
	_, _ = db.SetAcknowledgedAt(inst.ID, at)
}

// acknowledgeWaitingVisit is acknowledgeVisit under the attach rule: only a
// waiting (yellow) session turns seen. A running session stays running and an
// idle or stopped one has nothing to acknowledge. It reports whether it acked.
func acknowledgeWaitingVisit(inst *session.Instance) bool {
	return acknowledgeWaitingVisitAt(inst, time.Now())
}

// acknowledgeWaitingVisitAt is acknowledgeWaitingVisit for a visit observed
// at at.
func acknowledgeWaitingVisitAt(inst *session.Instance, at time.Time) bool {
	if inst.GetStatusThreadSafe() != session.StatusWaiting {
		return false
	}
	acknowledgeVisitAt(inst, at)
	return true
}

// AcknowledgeWaitingVisitIn is the attach rule for a process that has not
// registered statedb's global, such as a CLI command (`session attach`, which
// a remote attach runs over SSH, and the terminal fallback of `switch`): only
// a waiting session turns seen, written through db. inst's status must be
// live, not the cached one a CLI load gives (refresh it first). It reports
// whether the session was waiting, and the write's error.
func AcknowledgeWaitingVisitIn(db *statedb.StateDB, inst *session.Instance, at time.Time) (bool, error) {
	if inst.GetStatusThreadSafe() != session.StatusWaiting {
		return false, nil
	}
	return true, acknowledgeVisitIn(db, inst, at)
}
