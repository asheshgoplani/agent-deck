package ui

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// A visit the in-memory check rejects (here: the pane was respawned between
// the decision and the mark write) is not stored in state.db, so the shared
// sweep cannot replay it onto the replacement pane, and the web visit
// reports it as not acknowledged.
func TestRejectedLocalVisitIsNotPersisted(t *testing.T) {
	_, inst, db := issue3472Home(t, session.StatusWaiting)
	pane := inst.GetTmuxSession()
	require.NoError(t, pane.Start("sleep 300"))
	t.Cleanup(func() { _ = pane.Kill() })
	require.False(t, storedAck(t, db, inst.ID))

	attempts := 0
	session.SetMarkSeenHookForTest(func() {
		attempts++
		if attempts == 1 {
			require.NoError(t, pane.RespawnPane("sleep 300"))
		}
	})
	t.Cleanup(func() { session.SetMarkSeenHookForTest(nil) })

	acked := acknowledgeWaitingVisitAt(inst, time.Now())
	require.Equal(t, 1, attempts, "the visit was dropped without retry after the respawn")
	require.False(t, pane.IsAcknowledged(), "the replacement pane is unseen")
	require.True(t, inst.AcknowledgedAt().IsZero(), "the rejected visit published no time")
	require.False(t, acked, "the rejected visit was reported as acknowledged")
	require.False(t, storedAck(t, db, inst.ID), "the rejected visit was stored in state.db")

	rows, err := db.ReadAllStatuses()
	require.NoError(t, err)
	if row := rows[inst.ID]; row.Acknowledged {
		inst.SetAcknowledgedFromSharedAt(row.AcknowledgedAt)
	}
	require.False(t, pane.IsAcknowledged(), "the shared sweep marked the replacement seen")
}
