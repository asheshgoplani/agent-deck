package ui

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// installAckFlipBetweenReads arranges for one concurrent write to commit
// right before the next registry load reads the acknowledged column: the
// session starts running again and its seen mark is cleared (#3425 review N1).
// The snapshot such a load returns must pair each row with the ack value that
// was committed alongside it, never with one committed afterwards.
func installAckFlipBetweenReads(t *testing.T, db *statedb.StateDB, id string) *bool {
	t.Helper()
	fired := new(bool)
	var once sync.Once
	restore := db.SetRegistryStatusReadHookForTest(func() {
		once.Do(func() {
			*fired = true
			require.NoError(t, db.WriteStatus(id, string(session.StatusRunning), "claude"))
			require.NoError(t, db.SetAcknowledged(id, false))
		})
	})
	t.Cleanup(restore)
	return fired
}

func rowByID(snap *statedb.RegistrySnapshotResult, id string) *statedb.InstanceRow {
	if snap == nil {
		return nil
	}
	for _, row := range snap.Instances {
		if row != nil && row.ID == id {
			return row
		}
	}
	return nil
}

// TestIssue3425_WatcherReadsAcksWithSnapshot: the watcher's observation
// snapshot and the acknowledged column must come from one read. A write that
// commits between them may not pair the snapshot's "waiting" with a later
// "not acknowledged" and so drop the user's seen mark in place.
func TestIssue3425_WatcherReadsAcksWithSnapshot(t *testing.T) {
	h, storage, w, _, activeInst, _ := setupIssue3420Home(t)
	db := storage.GetDB()
	require.Equal(t, session.StatusWaiting, activeInst.GetStatusThreadSafe())

	// The user acknowledges the waiting session.
	activeInst.AcknowledgeVisit()
	require.NoError(t, db.SetAcknowledged(activeInst.ID, true))
	require.True(t, activeInst.GetTmuxSession().IsAcknowledged(), "precondition: acknowledged")
	w.checkAndNotify()
	requireNoWatcherSignal(t, w)

	// An observation-only write lands while the row is still waiting and acked.
	_, err := db.DB().Exec("UPDATE instances SET last_accessed = ? WHERE id = ?", time.Now().Add(time.Minute).Unix(), activeInst.ID)
	require.NoError(t, err)

	fired := installAckFlipBetweenReads(t, db, activeInst.ID)
	w.checkAndNotify()
	require.True(t, *fired, "seam must fire between the snapshot and the ack read")

	fullReload, obs, acks, _, _ := w.peekPending()
	if obs != nil {
		row := rowByID(obs, activeInst.ID)
		require.NotNil(t, row)
		require.Equal(t, string(session.StatusWaiting), row.Status)
		require.True(t, acks[activeInst.ID].Acknowledged,
			"observation snapshot says waiting+acked, but the ack map was read after a later write cleared it")
	} else {
		require.True(t, fullReload, "a write inside the read window must at least force a full reload")
	}

	// End to end: applying what the watcher queued never shows the session as
	// waiting-but-unseen, a state the database never held.
	_, _ = h.Update(storageChangedMsg{})
	inst := h.getInstanceByID(activeInst.ID)
	require.NotNil(t, inst)
	if inst.GetStatusThreadSafe() == session.StatusWaiting {
		require.True(t, inst.GetTmuxSession().IsAcknowledged(), "user's ack was lost by a mixed snapshot/ack pair")
	}
}

// TestIssue3425_FullLoadReadsAcksWithSnapshot: the full load must read the
// registry rows and the acknowledged column in one transaction too.
func TestIssue3425_FullLoadReadsAcksWithSnapshot(t *testing.T) {
	_, storage, _, _, activeInst, _ := setupIssue3420Home(t)
	db := storage.GetDB()
	require.NoError(t, db.SetAcknowledged(activeInst.ID, true))

	fired := installAckFlipBetweenReads(t, db, activeInst.ID)
	instances, _, snap, err := storage.LoadWithGroupsSnapshot()
	require.NoError(t, err)
	require.True(t, *fired, "seam must fire between the registry read and the ack read")

	row := rowByID(snap, activeInst.ID)
	require.NotNil(t, row)
	require.Equal(t, string(session.StatusWaiting), row.Status, "snapshot predates the concurrent write")

	var loaded *session.Instance
	for _, inst := range instances {
		if inst.ID == activeInst.ID {
			loaded = inst
		}
	}
	require.NotNil(t, loaded)
	require.Equal(t, session.StatusWaiting, loaded.GetStatusThreadSafe())
	require.NotNil(t, loaded.GetTmuxSession())
	require.True(t, loaded.GetTmuxSession().IsAcknowledged(),
		"full load paired the snapshot's waiting row with an ack value committed after it")
}
