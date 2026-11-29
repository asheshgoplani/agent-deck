package session

import (
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// SubstateRefreshInterval is how often a recorder re-confirms an unchanged
// substate (moves its observed_at), so a reader of the cached status feed
// (`list --cached --json`, #3220) can tell a substate that is still true from
// one no process has looked at lately. A change is written on the pass that
// sees it.
const SubstateRefreshInterval = 30 * time.Second

// SubstateRecorder persists the substates a status pass already computed
// (statedb session_substates) without any extra pane capture. It writes a
// session when its substate or detail changed or when its last write is
// older than SubstateRefreshInterval, all in one transaction per pass. The
// TUI (persistPolledStatuses) and the notify daemon (no-TUI branch of
// syncProfile) each own one. Safe for concurrent use.
type SubstateRecorder struct {
	mu   sync.Mutex
	last map[string]recordedSubstate
}

type recordedSubstate struct {
	substate, detail string
	at               time.Time
}

// ObserveSubstate is an instance's substate as the last status pass left it,
// read from the cached classification: no pane capture, no filesystem.
func ObserveSubstate(inst *Instance, now time.Time) statedb.SubstateObservation {
	sub := string(inst.CachedSubstate())
	return statedb.SubstateObservation{ID: inst.ID, Substate: sub, Detail: inst.SubstateDetail(), At: now}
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
			continue
		}
		due = append(due, o)
	}
	if len(due) == 0 {
		return nil
	}
	if err := db.WriteSubstates(due); err != nil {
		return err
	}
	for _, o := range due {
		r.last[o.ID] = recordedSubstate{substate: o.Substate, detail: o.Detail, at: o.At}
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
