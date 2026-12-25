package session

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Round-9 interleavings of a pending seen mark (PR #3604): each test lands
// an input in the window between a decision and its commit.

func setObservedRevCheckedHook(t *testing.T, f func()) {
	t.Helper()
	testHookObservedRevChecked = f
	t.Cleanup(func() { testHookObservedRevChecked = nil })
}

// A busy sample of a real spinner-title pane that starts after the observed
// row's final revision check is ordered after the row's status and visit
// writes, never between the check and them.
func TestObservedRowPublishIsOneStepWithItsRevisionCheck(t *testing.T) {
	inst, cleanup := startPaneInstance(t, "claude", "ack-observed-commit", "Working")
	t.Cleanup(cleanup)
	setPaneTitle(t, inst.tmuxSession.TmuxName(), "⠋ working")
	tmux.RefreshPaneInfoCache()
	inst.SetStatusThreadSafe(StatusWaiting)
	inst.tmuxSession.ResetAcknowledged()

	sampled := make(chan string, 1)
	landedInside := false
	setObservedRevCheckedHook(t, func() {
		require.True(t, inst.tmuxSession.IsAcknowledged(), "the observed row reached its mark write")
		go func() {
			status, _ := inst.tmuxSession.GetStatus()
			sampled <- status
		}()
		select {
		case status := <-sampled:
			landedInside = true
			sampled <- status
		case <-time.After(2 * time.Second):
		}
	})
	visit := time.Now().Add(-time.Minute).Truncate(time.Millisecond)
	inst.ApplyObservedStatusAt(StatusIdle, true, visit)

	require.Equal(t, "active", <-sampled, "spinner-title pane status")
	require.False(t, landedInside,
		"a busy sample landed between the row's revision check and its status and visit writes")
	require.False(t, inst.tmuxSession.IsAcknowledged(), "the busy sample after the row clears the mark")
}

// A confirmed kill is a lifecycle input, not a hook record: a visit whose
// mark write it beats is dropped, not retried onto the stopped session.
func TestLocalVisitDroppedAcrossConfirmedKill(t *testing.T) {
	inst := newIssue2361Instance(t, "ack-visit-kill")
	inst.SetStatusThreadSafe(StatusWaiting)
	inst.tmuxSession.ResetAcknowledged()
	attempts := 0
	setMarkSeenHook(t, func() {
		attempts++
		if attempts == 1 {
			require.NoError(t, inst.Kill())
			require.Equal(t, StatusStopped, inst.GetStatusThreadSafe())
		}
	})
	inst.AcknowledgeVisit()
	require.Equal(t, 1, attempts, "the kill was retried as a hook record")
	require.False(t, inst.tmuxSession.IsAcknowledged(), "the visit marked the stopped session seen")
	require.True(t, inst.AcknowledgedAt().IsZero(), "the dropped visit published its time")
}

// A visit is bound to the tmux session object it decided on: when the
// restart fallback replaces that object, the visit writes nothing to the
// old one and publishes no time on the instance.
func TestLocalVisitDroppedAcrossTmuxSessionReplacement(t *testing.T) {
	inst := newIssue2361Instance(t, "ack-visit-recreate")
	inst.SetStatusThreadSafe(StatusWaiting)
	previous := inst.tmuxSession
	previous.ResetAcknowledged()
	setMarkSeenHook(t, func() {
		require.NoError(t, previous.Kill())
		inst.recreateTmuxSession()
		require.NotSame(t, previous, inst.tmuxSession)
		require.NoError(t, inst.tmuxSession.Start("sleep 300"))
	})
	inst.AcknowledgeVisit()
	t.Cleanup(func() { _ = inst.tmuxSession.Kill() })
	require.False(t, inst.tmuxSession.IsAcknowledged(), "the replacement pane starts unseen")
	require.False(t, previous.IsAcknowledged(), "the visit wrote its mark to the replaced session object")
	require.True(t, inst.AcknowledgedAt().IsZero(), "the visit published its time on the rebound instance")
}

// The visit reports whether its mark was written, so the caller persists
// only an accepted visit.
func TestLocalVisitReportsAcceptance(t *testing.T) {
	inst := newIssue2361Instance(t, "ack-visit-accepted")
	inst.SetStatusThreadSafe(StatusWaiting)
	inst.tmuxSession.ResetAcknowledged()
	require.True(t, inst.AcknowledgeVisitAt(time.Now()), "an uncontended visit is accepted")

	inst.tmuxSession.ResetAcknowledged()
	setMarkSeenHook(t, func() { require.NoError(t, inst.tmuxSession.RespawnPane("sleep 300")) })
	require.False(t, inst.AcknowledgeVisitAt(time.Now()), "a visit beaten by a new pane is rejected")
	require.False(t, inst.tmuxSession.IsAcknowledged())
}

// A hook-only retry never waits on tmux I/O: when a pane respawn holds the
// tmux session's lock, the retry is dropped instead of waiting for it.
func TestLocalVisitRetryDoesNotWaitOnTmuxIO(t *testing.T) {
	inst := newIssue2361Instance(t, "ack-visit-retry-io")
	inst.SetStatusThreadSafe(StatusWaiting)
	inst.tmuxSession.ResetAcknowledged()
	retryDecided := make(chan struct{})
	resume := make(chan struct{})
	done := make(chan struct{})
	var resumeOnce sync.Once
	releaseRetry := func() { resumeOnce.Do(func() { close(resume) }) }

	attempts := 0
	setMarkSeenHook(t, func() {
		attempts++
		switch attempts {
		case 1:
			inst.tmuxSession.BumpAckGeneration()
		case 2:
			close(retryDecided)
			<-resume
		}
	})
	t.Cleanup(func() {
		releaseRetry()
		<-done
	})
	go func() {
		inst.AcknowledgeVisit()
		close(done)
	}()
	select {
	case <-retryDecided:
	case <-done:
		t.Fatal("visit finished before making the hook-only retry")
	case <-time.After(5 * time.Second):
		t.Fatal("visit did not reach the hook-only retry")
	}

	releaseRespawn := holdTmuxLockWithRespawn(t, inst)
	releaseRetry()
	select {
	case <-done:
	case <-time.After(time.Second):
		releaseRespawn()
		<-done
		t.Fatal("the hook-only retry waited on a pane respawn holding the tmux lock")
	}
	releaseRespawn()
	require.Equal(t, 2, attempts)
	require.False(t, inst.tmuxSession.IsAcknowledged())
	require.True(t, inst.AcknowledgedAt().IsZero())
}
