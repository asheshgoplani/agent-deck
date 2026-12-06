package web

import (
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Issue #3273: the web snapshot reloads sessions from storage about once a
// second while any client is connected. Every reload builds new Instances, so
// the tmux layer's own "no new activity, skip the capture" state is gone and
// each live session was probed again (capture-pane and friends) on every
// reload: ~1.25 processes per live session per second.
//
// quietStatusMemo keeps, per session, the verdict of the last real check of a
// session whose hook reported waiting or idle, or of a non-Claude session with
// no hook record (a shell). A later reload reuses it only while nothing that
// could change the verdict has moved: the same hook record (or still none),
// the same stored status and visit time, and no new pane activity, title or
// foreground command. A reused
// verdict is re-checked at least every quietStatusMaxAge.

const (
	// quietStatusMinAge is the initial forced-recheck interval for a quiet
	// session (10 s, matching the TUI's idle recheck). While hook record,
	// pane activity, title and command remain unchanged, the interval backs
	// off exponentially (10 s -> 20 s -> 40 s -> 60 s) up to quietStatusMaxAge
	// and resets to quietStatusMinAge on any change (issue #3419).
	quietStatusMinAge = 10 * time.Second
	// quietStatusMaxAge caps the backed-off forced-recheck interval.
	quietStatusMaxAge = 60 * time.Second
	// quietPaneAge: a pane whose last activity is this recent is not memoized.
	// Pane activity has one-second resolution, so output in the same second as
	// the check would not move it.
	quietPaneAge = 2 * time.Second
)

// quietStatusKey is everything a reused verdict depends on.
type quietStatusKey struct {
	tmuxName       string
	storedStatus   session.Status
	acknowledgedAt time.Time
	hasHook        bool
	// hook is the whole record, so any field UpdateHookStatus reads (Codex
	// generations, sequences, pi run identity) invalidates the verdict.
	hook         session.HookStatus
	paneActivity int64
	paneTitle    string
	paneCommand  string
}

type quietStatusEntry struct {
	key             quietStatusKey
	status          session.Status
	acknowledged    bool
	tmux            *tmux.Session // for the cached substate and quiet probe state
	checkedAt       time.Time
	recheckInterval time.Duration
}

type quietStatusMemo struct {
	mu      sync.Mutex
	minAge  time.Duration // optional override from [web] quiet_recheck_s
	entries map[string]quietStatusEntry
}

func (m *quietStatusMemo) setMinAge(d time.Duration) {
	m.mu.Lock()
	m.minAge = d
	m.mu.Unlock()
}

func (m *quietStatusMemo) boundsLocked() (minAge, maxAge time.Duration) {
	minAge = m.minAge
	if minAge <= 0 {
		minAge = quietStatusMinAge
	}
	maxAge = quietStatusMaxAge
	if minAge > maxAge {
		maxAge = minAge
	}
	return minAge, maxAge
}

// quietStatusKeyFor returns the key for inst before its status check, and
// false when inst is not a candidate: a hook record that is not waiting/idle,
// a Claude session with no hook record (refreshStatuses forces those to a full
// check), a session missing from the tmux listing, a dead pane, or recent pane
// activity. A session of another tool with no hook record (a shell, a tool
// without hooks) is a candidate: its verdict comes from the pane alone, and
// the pane's activity, title and command are in the key.
func quietStatusKeyFor(inst *session.Instance, hs *session.HookStatus, now time.Time) (quietStatusKey, bool) {
	if hs == nil {
		if inst.GetToolThreadSafe() == "claude" {
			return quietStatusKey{}, false
		}
	} else if hs.Status != "waiting" && hs.Status != "idle" {
		return quietStatusKey{}, false
	}
	ts := inst.GetTmuxSession()
	if ts == nil || !ts.ExistsCached() {
		return quietStatusKey{}, false
	}
	info, ok := tmux.GetCachedPaneInfo(ts.TmuxName())
	if !ok || info.Dead {
		return quietStatusKey{}, false
	}
	activity := ts.GetCachedWindowActivity()
	if activity <= 0 || now.Sub(time.Unix(activity, 0)) < quietPaneAge {
		return quietStatusKey{}, false
	}
	key := quietStatusKey{
		tmuxName:       ts.TmuxName(),
		storedStatus:   inst.GetStatusThreadSafe(),
		acknowledgedAt: inst.AcknowledgedAt(),
		paneActivity:   activity,
		paneTitle:      info.Title,
		paneCommand:    info.CurrentCommand,
	}
	if hs != nil {
		key.hasHook = true
		key.hook = *hs
	}
	return key, true
}

// reuse applies the remembered verdict to inst when key still matches and the
// verdict is younger than its current backoff recheck interval. It reports
// whether it did.
func (m *quietStatusMemo) reuse(inst *session.Instance, key quietStatusKey, now time.Time) bool {
	m.mu.Lock()
	e, ok := m.entries[inst.ID]
	minAge, _ := m.boundsLocked()
	m.mu.Unlock()
	if !ok || e.key != key {
		return false
	}
	interval := e.recheckInterval
	if interval <= 0 {
		interval = minAge
	}
	if now.Sub(e.checkedAt) >= interval {
		return false
	}
	ts := inst.GetTmuxSession()
	// The caller's worker owns inst for this pass (see refreshStatuses).
	inst.Status = e.status
	if e.acknowledged {
		ts.Acknowledge()
	} else {
		ts.ResetAcknowledged()
	}
	ts.InheritCachedSubstate(e.tmux)
	return true
}

// prepareUnchangedRecheck inherits the prior quiet probe state onto inst when
// this is a scheduled forced recheck whose key (hook record, pane activity,
// title, command, stored status, visit time) has not changed. Because
// window_activity has not moved, inheriting the prior activity tracker lets
// GetStatus and BackgroundWorkSince avoid redundant capture-pane calls.
// Returns true when the prior key matched unchanged.
func (m *quietStatusMemo) prepareUnchangedRecheck(inst *session.Instance, key quietStatusKey) bool {
	m.mu.Lock()
	e, ok := m.entries[inst.ID]
	m.mu.Unlock()
	if !ok || e.key != key || e.tmux == nil {
		return false
	}
	if ts := inst.GetTmuxSession(); ts != nil {
		ts.InheritQuietProbeState(e.tmux)
	}
	return true
}

// record remembers inst's verdict after a real check, when it is one a quiet
// session can keep (waiting or idle); otherwise it forgets the session.
// When a forced recheck runs with an unchanged key and produces the same
// verdict, the recheck interval doubles up to quietStatusMaxAge; any key or
// verdict change resets it back to the base interval.
func (m *quietStatusMemo) record(inst *session.Instance, key quietStatusKey, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	status := inst.GetStatusThreadSafe()
	// Background work (a watcher) lives on the Instance, not in tmux; a reused
	// verdict would drop it, so such sessions keep the full check every reload.
	if status != session.StatusWaiting && status != session.StatusIdle || inst.BackgroundWork().InFlight() {
		delete(m.entries, inst.ID)
		return
	}
	if m.entries == nil {
		m.entries = map[string]quietStatusEntry{}
	}
	ts := inst.GetTmuxSession()
	ack := ts.IsAcknowledged()
	minAge, maxAge := m.boundsLocked()
	interval := minAge
	if prev, ok := m.entries[inst.ID]; ok && prev.key == key && prev.status == status && prev.acknowledged == ack {
		prevInterval := prev.recheckInterval
		if prevInterval <= 0 {
			prevInterval = minAge
		}
		if now.Sub(prev.checkedAt) >= prevInterval {
			interval = prevInterval * 2
			if interval > maxAge {
				interval = maxAge
			}
		} else {
			interval = prevInterval
		}
	}
	m.entries[inst.ID] = quietStatusEntry{
		key:             key,
		status:          status,
		acknowledged:    ack,
		tmux:            ts,
		checkedAt:       now,
		recheckInterval: interval,
	}
}

// forget drops a session's verdict.
func (m *quietStatusMemo) forget(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.entries, id)
}

// keepOnly drops verdicts for sessions not in ids (deleted or archived).
func (m *quietStatusMemo) keepOnly(ids map[string]bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id := range m.entries {
		if !ids[id] {
			delete(m.entries, id)
		}
	}
}
