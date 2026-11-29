package session

import (
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// SubstateRefreshInterval is the most often a recorder re-writes an unchanged
// substate whose pane was classified again (moving its observed_at), so a
// reader of the cached status feed (`list --cached --json`, #3220) can tell a
// recently classified substate from one no pass has re-read lately. A change
// is written on the pass that sees it.
const SubstateRefreshInterval = 30 * time.Second

// SubstateRecorder persists the substates a status pass already computed
// (statedb session_substates) without any extra pane capture. It writes a
// session when its substate or detail changed, or when its observation is at
// least SubstateRefreshInterval newer than the last one written, all in one
// transaction per pass. The TUI (persistPolledStatuses) and the notify
// daemon (no-TUI branch of syncProfile) each own one. Safe for concurrent use.
type SubstateRecorder struct {
	mu   sync.Mutex
	last map[string]recordedSubstate
}

type recordedSubstate struct {
	substate, detail string
	at               time.Time
}

// ObserveSubstate is an instance's substate as the status passes left it,
// read from the cached classification: no pane capture, no filesystem. At is
// when that value was established: for a pane verdict, the time tmux last
// classified the pane (a pass that took the hook fast path does not move
// it), so the feed's age is honest; for an instance-level verdict (auth hold,
// terminated pane) or a session with no tmux session, now. ok is false for a
// pane never classified in this process: there is nothing to report yet.
func ObserveSubstate(inst *Instance, now time.Time) (statedb.SubstateObservation, bool) {
	// The pane time is read before the substate: a classification landing
	// between the two reads then pairs a newer value with an older time,
	// never an old value with a fresh-looking one.
	var paneAt time.Time
	tmuxSess := inst.GetTmuxSession()
	if tmuxSess != nil {
		paneAt = tmuxSess.CachedSubstateAt()
	}
	sub := string(inst.CachedSubstate())
	at := now
	if tmuxSess != nil && !inst.AuthHeldCached() && inst.getTerminatedPaneSubstate() == SubstateNone {
		at = paneAt
		if at.IsZero() {
			return statedb.SubstateObservation{}, false
		}
	}
	return statedb.SubstateObservation{ID: inst.ID, Substate: sub, Detail: inst.SubstateDetail(), At: at}, true
}

// Record writes the observations that are due. A failed write is retried on
// the next pass: nothing is marked recorded unless the transaction committed.
func (r *SubstateRecorder) Record(db *statedb.StateDB, obs []statedb.SubstateObservation) error {
	if db == nil || len(obs) == 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last == nil {
		r.last = make(map[string]recordedSubstate, len(obs))
	}
	due := make([]statedb.SubstateObservation, 0, len(obs))
	for _, o := range obs {
		prev, ok := r.last[o.ID]
		if ok && prev.substate == o.Substate && prev.detail == o.Detail && o.At.Sub(prev.at) < SubstateRefreshInterval {
			// Unchanged and not re-classified for long enough to be worth a write.
			continue
		}
		due = append(due, o)
	}
	if len(due) == 0 {
		return nil
	}
	applied, err := db.WriteSubstates(due)
	if err != nil {
		return err
	}
	for _, o := range due {
		// Only what the database kept: an observation the older-than guard
		// dropped must not suppress the next one as a duplicate.
		if applied[o.ID] {
			r.last[o.ID] = recordedSubstate{substate: o.Substate, detail: o.Detail, at: o.At}
		} else {
			delete(r.last, o.ID)
		}
	}
	return nil
}

// Retain forgets sessions not in keep, so a session that leaves and later
// comes back is written on its first pass again.
func (r *SubstateRecorder) Retain(keep map[string]struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id := range r.last {
		if _, ok := keep[id]; !ok {
			delete(r.last, id)
		}
	}
}
