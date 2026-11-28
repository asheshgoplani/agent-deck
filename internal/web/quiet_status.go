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
	// quietStatusMaxAge bounds how long a verdict is reused without a real
	// check. The same 10 s as the TUI's idle recheck (Instance.lastIdleCheck).
	quietStatusMaxAge = 10 * time.Second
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
	hookStatus     string
	hookEvent      string
	hookSessionID  string
	hookAt         time.Time
	paneActivity   int64
	paneTitle      string
	paneCommand    string
}

type quietStatusEntry struct {
	key          quietStatusKey
	status       session.Status
	acknowledged bool
	tmux         *tmux.Session // for the cached substate
	checkedAt    time.Time
}

type quietStatusMemo struct {
	mu      sync.Mutex
	entries map[string]quietStatusEntry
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
		key.hookStatus, key.hookEvent, key.hookSessionID, key.hookAt = hs.Status, hs.Event, hs.SessionID, hs.UpdatedAt
	}
	return key, true
}

// reuse applies the remembered verdict to inst when key still matches and the
// verdict is younger than quietStatusMaxAge. It reports whether it did.
func (m *quietStatusMemo) reuse(inst *session.Instance, key quietStatusKey, now time.Time) bool {
	m.mu.Lock()
	e, ok := m.entries[inst.ID]
	m.mu.Unlock()
	if !ok || e.key != key || now.Sub(e.checkedAt) >= quietStatusMaxAge {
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

// record remembers inst's verdict after a real check, when it is one a quiet
// session can keep (waiting or idle); otherwise it forgets the session.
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
	m.entries[inst.ID] = quietStatusEntry{
		key: key, status: status, acknowledged: ts.IsAcknowledged(), tmux: ts, checkedAt: now,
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
