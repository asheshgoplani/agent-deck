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
	inst.AcknowledgeVisitAt(at)
	if db := statedb.GetGlobal(); db != nil {
		if marked, err := db.SetAcknowledgedAt(inst.ID, at); err == nil && !marked {
			storeShownWaitingAndAck(db, inst, at)
		}
	}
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
