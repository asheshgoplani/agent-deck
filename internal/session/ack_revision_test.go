package session

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A shared ack waits for the tmux lock (a respawn holds it) while a busy
// sample lands. The sample moves the revision (clearAcknowledgedLocked) in
// GetStatus, before updateStatus commits running under the instance lock.
// The ack must not decide again from the status still shown and mark the
// busy pane seen: it is dropped, and the next sweep decides once running is
// committed. The test makes the sample's revision bump directly.
func TestSharedAckDropsWhenBusySampleLands(t *testing.T) {
	inst := newIssue2361Instance(t, "test-ack-shared-busy")
	inst.Status = StatusWaiting
	inst.tmuxSession.ResetAcknowledged()
	release := holdTmuxLockWithRespawn(t, inst)

	acked := make(chan struct{})
	t.Cleanup(func() { release(); <-acked })
	go func() { inst.SetAcknowledgedFromSharedAt(time.Now()); close(acked) }()
	waitParkedOnTmuxLock(t, 1)
	inst.tmuxSession.BumpAckGeneration() // the busy sample; running is not committed yet
	release()
	<-acked

	require.False(t, inst.tmuxSession.IsAcknowledged(), "the shared ack marked the busy pane seen: running and seen")
}

// state.db stores a local visit at milliseconds. A visit made exactly on a
// millisecond reads back equal to the local one: the local visit, with its
// exact precision, must decide, or a Stop just after it in that millisecond
// truncates into the visit and an idle row hides it.
func TestObservedIdleRowTiedWithLocalVisitComparesExactly(t *testing.T) {
	inst := newIssue2361Instance(t, "test-ack-observed-tie")
	inst.Status = StatusWaiting
	visit := time.Unix(time.Now().Add(-time.Minute).Unix(), 0).Add(500 * time.Millisecond)
	inst.AcknowledgeVisitAt(visit)
	inst.UpdateHookStatus(&HookStatus{Status: "waiting", Event: "Stop", SessionID: "owner-session",
		UpdatedAt: visit.Truncate(time.Second), ReceivedAt: visit.Add(100 * time.Microsecond)})
	require.False(t, inst.tmuxSession.IsAcknowledged(), "precondition: the Stop after the visit is unseen")

	inst.ApplyObservedStatusAt(StatusIdle, true, time.UnixMilli(visit.UnixMilli()))
	require.False(t, inst.tmuxSession.IsAcknowledged(), "the idle row of the same visit marked the later Stop seen")
	require.NotEqual(t, StatusIdle, inst.GetStatusThreadSafe(), "the idle row of the same visit hid the later Stop")
}
