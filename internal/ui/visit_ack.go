package ui

import (
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// acknowledgeVisit records that the user looked at inst: the in-memory seen
// mark and visit time, and the acknowledged row in state.db so other
// processes (another TUI, a web server) see it. Every surface that shows a
// session to its owner (attach, embedded focus, notification switch, a web
// visit) writes the mark through here, so they cannot drift apart.
func acknowledgeVisit(inst *session.Instance) {
	inst.AcknowledgeVisit()
	if db := statedb.GetGlobal(); db != nil {
		_ = db.SetAcknowledged(inst.ID, true)
	}
}

// acknowledgeWaitingVisit is acknowledgeVisit under the attach rule: only a
// waiting (yellow) session turns seen. A running session stays running and an
// idle or stopped one has nothing to acknowledge. It reports whether it acked.
func acknowledgeWaitingVisit(inst *session.Instance) bool {
	if inst.GetStatusThreadSafe() != session.StatusWaiting {
		return false
	}
	acknowledgeVisit(inst)
	return true
}
