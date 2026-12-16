package session

import (
	"sync/atomic"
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

// A shared ack whose mark write is rejected (an input landed while it
// waited on the tmux lock) must not move the visit time: later comparisons
// (the cold hook read, an observed row) would order turns against a visit
// that was never applied.
func TestRejectedSharedAckKeepsVisitTime(t *testing.T) {
	inst := newIssue2361Instance(t, "test-ack-shared-rejected-visit")
	inst.Status = StatusWaiting
	inst.tmuxSession.ResetAcknowledged()
	release := holdTmuxLockWithRespawn(t, inst)

	acked := make(chan struct{})
	t.Cleanup(func() { release(); <-acked })
	go func() { inst.SetAcknowledgedFromSharedAt(time.Now()); close(acked) }()
	waitParkedOnTmuxLock(t, 1)
	inst.tmuxSession.BumpAckGeneration() // a hook record
	release()
	<-acked

	require.False(t, inst.tmuxSession.IsAcknowledged(), "precondition: the shared mark was rejected")
	require.True(t, inst.AcknowledgedAt().IsZero(), "the rejected shared ack moved the visit time")
}

// A deliberate stop or kill, and a Hermes spawn seed, change what this
// instance shows without a hook feed. An observed idle row decided before
// any of them, its seen mark waiting on the tmux lock, must not publish idle
// over it.
func TestObservedIdleRowDecidedBeforeLifecycleCommitIsDropped(t *testing.T) {
	for _, tc := range []struct {
		name   string
		parks  bool // the commit reads the seen mark, so it waits on the tmux lock too
		commit func(*Instance) error
	}{
		{"stop", false, func(inst *Instance) error { inst.MarkStopped(); return nil }},
		{"kill", false, func(inst *Instance) error { return inst.Kill() }},
		{"hermes spawn seed", true, func(inst *Instance) error {
			_, err := inst.seedHermesHookGeneration("running", true)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			inst := newIssue2361Instance(t, "test-ack-observed-lifecycle")
			inst.Status = StatusWaiting
			inst.tmuxSession.ResetAcknowledged()
			release := holdTmuxLockWithRespawn(t, inst)

			observed, committed := make(chan struct{}), make(chan error, 1)
			commitStarted := false
			t.Cleanup(func() {
				release()
				<-observed
				if commitStarted {
					<-committed
				}
			})
			go func() { inst.ApplyObservedStatus(StatusIdle, true); close(observed) }()
			waitParkedOnTmuxLock(t, 1)
			commitStarted = true
			go func() { committed <- tc.commit(inst) }()
			if tc.parks {
				waitParkedOnTmuxLock(t, 2)
			} else {
				require.NoError(t, <-committed)
				commitStarted = false
			}
			release()
			<-observed
			if commitStarted {
				require.NoError(t, <-committed)
				commitStarted = false
			}

			require.NotEqual(t, StatusIdle, inst.GetStatusThreadSafe(), "the row decided before the commit published idle over it")
		})
	}
}

// A local visit whose mark write loses to a pane-side input (a new pane, or
// the mark clear a busy pane makes) is dropped, not decided again from the
// hook record alone: that would mark the busy pane, or its replacement,
// seen. Hook records alone are retried, but a bounded number of times: the
// TUI makes the visit synchronously.
func TestLocalVisitBoundToItsPane(t *testing.T) {
	for _, tc := range []struct {
		name     string
		meantime func(*Instance) error
	}{
		{"respawned pane", func(inst *Instance) error { return inst.tmuxSession.RespawnPane("sleep 300") }},
		{"busy pane", func(inst *Instance) error { inst.tmuxSession.ResetAcknowledged(); return nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := newIssue2361Instance(t, "test-ack-visit-pane")
			inst.Status = StatusWaiting
			inst.tmuxSession.ResetAcknowledged()
			var err error
			first := true
			setMarkSeenHook(t, func() {
				if first {
					first = false
					err = tc.meantime(inst)
				}
			})
			inst.AcknowledgeVisit()
			require.NoError(t, err)
			require.False(t, inst.tmuxSession.IsAcknowledged(), "the visit decided before the input marked the pane seen")
		})
	}

	t.Run("hook records only", func(t *testing.T) {
		inst := newIssue2361Instance(t, "test-ack-visit-bounded")
		inst.Status = StatusWaiting
		inst.tmuxSession.ResetAcknowledged()
		var attempts atomic.Int32
		var stop atomic.Bool
		setMarkSeenHook(t, func() {
			attempts.Add(1)
			if !stop.Load() {
				inst.tmuxSession.BumpAckGeneration()
			}
		})
		done := make(chan struct{})
		go func() { inst.AcknowledgeVisit(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			stop.Store(true)
			<-done
			t.Fatalf("the local visit retried without bound (%d attempts) while hook records kept landing", attempts.Load())
		}
		require.LessOrEqual(t, attempts.Load(), int32(10), "the local visit retried without a small bound")
	})
}

func setMarkSeenHook(t *testing.T, f func()) {
	t.Helper()
	testHookMarkSeenUnlocked = f
	t.Cleanup(func() { testHookMarkSeenUnlocked = nil })
}
