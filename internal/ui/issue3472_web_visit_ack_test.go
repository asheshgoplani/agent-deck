package ui

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// #3472: visiting a session in the web UI acknowledges it the same way
// opening it in the TUI does: the same in-memory mark, the same state.db
// write, and only for a session that is waiting when it is shown.

// issue3472Home returns a Home with one session in status on real storage,
// with statedb's global set to that storage the way NewHome sets it.
func issue3472Home(t *testing.T, status session.Status) (*Home, *session.Instance, *statedb.StateDB) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AGENTDECK_SKIP_UPDATE_CHECK", "1")
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	storage, err := session.NewStorageWithProfile("_issue3472")
	require.NoError(t, err)
	t.Cleanup(func() { _ = storage.Close() })
	db := storage.GetDB()
	prev := statedb.GetGlobal()
	statedb.SetGlobal(db)
	t.Cleanup(func() { statedb.SetGlobal(prev) })

	h := NewHome()
	if h.storageWatcher != nil {
		_ = h.storageWatcher.Close()
		h.storageWatcher = nil
	}
	h.storage = storage
	h.width, h.height = 120, 40

	inst := session.NewInstanceWithTool("visit-ack", t.TempDir(), "shell")
	inst.Status = status
	h.instances = []*session.Instance{inst}
	h.instanceByID = map[string]*session.Instance{inst.ID: inst}
	h.groupTree = session.NewGroupTree(h.instances)
	require.NoError(t, storage.SaveWithGroups(h.instances, h.groupTree))
	return h, inst, db
}

// webAcknowledge calls the web route's half of the visit (the
// web.sessionAcknowledger method set) on h's WebMutator, failing when the
// mutator has none.
func webAcknowledge(t *testing.T, h *Home, id string, shownAt time.Time) (bool, error) {
	t.Helper()
	acker, ok := any(NewWebMutator(h)).(interface {
		AcknowledgeSession(string, time.Time) (bool, error)
	})
	require.True(t, ok, "WebMutator has no AcknowledgeSession: the web cannot acknowledge a visit")
	return acker.AcknowledgeSession(id, shownAt)
}

func storedAck(t *testing.T, db *statedb.StateDB, id string) bool {
	t.Helper()
	rows, err := db.ReadAllStatuses()
	require.NoError(t, err)
	row, ok := rows[id]
	require.True(t, ok, "session row missing from state.db")
	return row.Acknowledged
}

// TestIssue3472_WebVisitAcksLikeTUIAttach runs the TUI attach and the web
// visit over the same states and requires the same outcome from both.
func TestIssue3472_WebVisitAcksLikeTUIAttach(t *testing.T) {
	visits := map[string]func(t *testing.T, h *Home, inst *session.Instance){
		"tui attach": func(t *testing.T, h *Home, inst *session.Instance) {
			_ = h.attachSession(inst)
		},
		"web visit": func(t *testing.T, h *Home, inst *session.Instance) {
			_, err := webAcknowledge(t, h, inst.ID, time.Now())
			require.NoError(t, err)
		},
	}
	cases := []struct {
		status  session.Status
		wantAck bool
	}{
		{session.StatusWaiting, true},
		{session.StatusRunning, false},
		{session.StatusIdle, false},
	}
	for name, visit := range visits {
		for _, tc := range cases {
			t.Run(name+"/"+string(tc.status), func(t *testing.T) {
				h, inst, db := issue3472Home(t, tc.status)
				visit(t, h, inst)
				require.Equal(t, tc.wantAck, inst.GetTmuxSession().IsAcknowledged(), "in-memory seen mark")
				require.Equal(t, tc.wantAck, storedAck(t, db, inst.ID), "state.db acknowledged")
				if tc.wantAck {
					require.False(t, inst.AcknowledgedAt().IsZero(), "visit time recorded")
				}
			})
		}
	}
}

// TestIssue3472_WebVisitReportsWhetherItAcked: the web route answers from
// the mutator's result, so it must say whether the visit changed anything.
func TestIssue3472_WebVisitReportsWhetherItAcked(t *testing.T) {
	h, inst, _ := issue3472Home(t, session.StatusWaiting)
	acked, err := webAcknowledge(t, h, inst.ID, time.Now())
	require.NoError(t, err)
	require.True(t, acked)

	h2, inst2, _ := issue3472Home(t, session.StatusRunning)
	acked, err = webAcknowledge(t, h2, inst2.ID, time.Now())
	require.NoError(t, err)
	require.False(t, acked)
}

func TestIssue3472_WebVisitUnknownSession(t *testing.T) {
	h, _, _ := issue3472Home(t, session.StatusWaiting)
	_, err := webAcknowledge(t, h, "no-such-session", time.Now())
	require.Error(t, err)
}

// TestIssue3472_LiveWebVisitStampsShownTime: with a live TUI the web visit
// is stamped with the time the route saw the session waiting, in memory and
// in state.db, so a Stop received in between stays unseen.
func TestIssue3472_LiveWebVisitStampsShownTime(t *testing.T) {
	h, inst, db := issue3472Home(t, session.StatusWaiting)
	shownAt := time.Now().Add(-2 * time.Second).Truncate(time.Millisecond)
	acked, err := webAcknowledge(t, h, inst.ID, shownAt)
	require.NoError(t, err)
	require.True(t, acked)
	require.True(t, inst.AcknowledgedAt().Equal(shownAt), "in-memory visit time %v, want %v", inst.AcknowledgedAt(), shownAt)
	rows, err := db.ReadAllStatuses()
	require.NoError(t, err)
	require.True(t, rows[inst.ID].AcknowledgedAt.Equal(shownAt), "stored visit time %v, want %v", rows[inst.ID].AcknowledgedAt, shownAt)
	// A Stop received after the route's check (but before this write) is a
	// turn nobody saw: it must not predate the recorded visit.
	stopBetween := shownAt.Add(time.Second)
	require.False(t, session.HookPredatesVisit(stopBetween, stopBetween, inst.AcknowledgedAt()),
		"a Stop between the check and the write would read as seen")
	require.False(t, session.HookPredatesVisit(stopBetween, stopBetween, rows[inst.ID].AcknowledgedAt),
		"a Stop between the check and the write would read as seen after a reload")
}

// TestIssue3472_HeadlessWebVisitAcks: with `web --no-tui` (the reporter's
// setup) the mutator works on sessions reloaded from storage and the ack
// must still land in state.db, where the web's next status pass reads it.
func TestIssue3472_HeadlessWebVisitAcks(t *testing.T) {
	h, inst, db := issue3472Home(t, session.StatusWaiting)
	h.headless = true
	shownAt := time.Now().Add(-2 * time.Second).Truncate(time.Millisecond)
	acked, err := webAcknowledge(t, h, inst.ID, shownAt)
	require.NoError(t, err)
	require.True(t, acked)
	rows, err := db.ReadAllStatuses()
	require.NoError(t, err)
	require.True(t, rows[inst.ID].Acknowledged, "state.db acknowledged")
	// The visit is when the route saw it waiting, not when the row was
	// written: a Stop received in between is a turn nobody saw.
	require.True(t, rows[inst.ID].AcknowledgedAt.Equal(shownAt),
		"acknowledged_at = %v, want the time it was shown (%v)", rows[inst.ID].AcknowledgedAt, shownAt)
	stopBetween := shownAt.Add(time.Second)
	require.False(t, session.HookPredatesVisit(stopBetween, stopBetween, rows[inst.ID].AcknowledgedAt),
		"a Stop after the check must stay unseen")
}

// Headless, the write itself establishes that the session exists.
func TestIssue3472_HeadlessWebVisitUnknownSession(t *testing.T) {
	h, _, _ := issue3472Home(t, session.StatusWaiting)
	h.headless = true
	acked, err := webAcknowledge(t, h, "no-such-session", time.Now())
	require.Error(t, err)
	require.False(t, acked)
}

// TestIssue3472_VisitAcksWhenStoredRowStillRunning: the incremental status
// poll turns a session waiting in memory (and on screen) a few seconds
// before the full sweep persists it, so state.db can still say running when
// the user opens it. The visit must still land in state.db, as it did
// before #3473, or other TUIs, the web and the next start keep it unseen.
func TestIssue3472_VisitAcksWhenStoredRowStillRunning(t *testing.T) {
	visits := map[string]func(t *testing.T, h *Home, inst *session.Instance, at time.Time) bool{
		"tui attach": func(t *testing.T, h *Home, inst *session.Instance, at time.Time) bool {
			return acknowledgeWaitingVisitAt(inst, at)
		},
		"web visit": func(t *testing.T, h *Home, inst *session.Instance, at time.Time) bool {
			acked, err := webAcknowledge(t, h, inst.ID, at)
			require.NoError(t, err)
			return acked
		},
	}
	for name, visit := range visits {
		t.Run(name, func(t *testing.T) {
			h, inst, db := issue3472Home(t, session.StatusWaiting)
			// The sweep has not persisted the poll's waiting yet.
			require.NoError(t, db.WriteStatus(inst.ID, string(session.StatusRunning), inst.Tool))

			at := time.Now().Add(-time.Second).Truncate(time.Millisecond)
			require.True(t, visit(t, h, inst, at), "a waiting session is acked")
			require.True(t, inst.GetTmuxSession().IsAcknowledged(), "in-memory seen mark")

			rows, err := db.ReadAllStatuses()
			require.NoError(t, err)
			require.True(t, rows[inst.ID].Acknowledged, "state.db acknowledged")
			require.True(t, rows[inst.ID].AcknowledgedAt.Equal(at),
				"acknowledged_at = %v, want %v", rows[inst.ID].AcknowledgedAt, at)
			require.Equal(t, string(session.StatusWaiting), rows[inst.ID].Status,
				"stored status follows the waiting the user saw")
		})
	}

	// A session that is running in memory too is not acked, and its stored
	// status is left alone.
	t.Run("running in memory", func(t *testing.T) {
		_, inst, db := issue3472Home(t, session.StatusRunning)
		require.NoError(t, db.WriteStatus(inst.ID, string(session.StatusRunning), inst.Tool))
		require.False(t, acknowledgeWaitingVisitAt(inst, time.Now()))
		require.False(t, storedAck(t, db, inst.ID))
	})
}
