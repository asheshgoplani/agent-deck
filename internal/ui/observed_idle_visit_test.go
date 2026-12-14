package ui

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// The in-place apply orders an observed idle row by the row's own visit
// time: the row of the older visit keeps a live turn after it unseen, the
// row of a newer visit (another TUI's) marks it seen.
func TestObservedIdleRowOrdersLiveTurnByRowVisit(t *testing.T) {
	h, storage, w, _, inst, _ := setupIssue3420Home(t)
	db := storage.GetDB()
	accessed := time.Now().Unix()
	observe := func() {
		t.Helper()
		accessed++ // an observation-only change
		_, err := db.DB().Exec("UPDATE instances SET last_accessed = ? WHERE id = ?", accessed, inst.ID)
		require.NoError(t, err)
		w.checkAndNotify()
		fullReload, obs, _, _, _ := w.peekPending()
		require.True(t, !fullReload && obs != nil, "precondition: an observation-only change")
		_, _ = h.Update(storageChangedMsg{})
		require.Same(t, inst, h.getInstanceByID(inst.ID), "precondition: applied in place")
	}

	// The row: idle, seen at the visit.
	visit := time.Now().Add(-10 * time.Minute)
	require.NoError(t, db.WriteStatus(inst.ID, string(session.StatusIdle), "claude"))
	_, err := db.SetAcknowledgedAt(inst.ID, visit)
	require.NoError(t, err)
	observe()
	inst.AcknowledgeVisitAt(visit)
	require.Equal(t, session.StatusIdle, inst.GetStatusThreadSafe())

	// A live turn after the visit, its running edge missed.
	inst.UpdateHookStatus(&session.HookStatus{Status: "waiting", Event: "Stop", SessionID: inst.ClaudeSessionID,
		UpdatedAt: time.Unix(time.Now().Add(-time.Minute).Unix(), 0)})
	require.False(t, inst.GetTmuxSession().IsAcknowledged(), "precondition: the live turn is unseen")

	observe()
	require.False(t, inst.GetTmuxSession().IsAcknowledged(), "the idle row of the older visit marked the live turn seen")

	_, err = db.SetAcknowledgedAt(inst.ID, time.Now())
	require.NoError(t, err)
	observe()
	require.True(t, inst.GetTmuxSession().IsAcknowledged(), "the idle row of a newer visit did not mark the turn seen")
}
