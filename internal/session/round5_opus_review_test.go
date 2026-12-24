package session

import (
	"testing"
	"time"
)

func r5poll(b *untokenedBoot) map[string]string {
	return map[string]string{b.child.ID: "waiting", b.parent.ID: "waiting"}
}

// The parent was told about a held menu. The daemon restarts and its first
// pass cannot read the pane; the next pass can. Nothing new happened.
func TestR5Opus_RestartSeedUnknownPaneDoesNotRepeatMenu(t *testing.T) {
	b := newUntokenedBoot(t, time.Now().Add(-30*time.Second))
	st := r5poll(b)
	b.pane = SubstateIdleAtEmptyPrompt
	b.d.recordTerminalTurns("default", b.byID, st, nil)
	b.pane = SubstateInteractiveMenu
	b.d.recordTerminalTurns("default", b.byID, st, nil)
	before := *b.sends
	if before != 1 {
		t.Logf("wakes before the restart: %d", before)
	}
	b.restartDaemon()
	b.pane = SubstateNone
	b.d.seedTurnBaseline("default", b.byID, st)
	b.d.recordTerminalTurns("default", b.byID, st, nil)
	b.pane = SubstateInteractiveMenu
	b.d.recordTerminalTurns("default", b.byID, st, nil)
	if *b.sends != before {
		t.Fatalf("held menu told again after a daemon restart: wakes %d -> %d", before, *b.sends)
	}
}

// Same, but the first pass finds the instance lock held by a timed-out refresh.
func TestR5Opus_RestartSeedBusyInstanceDoesNotRepeatMenu(t *testing.T) {
	b := newUntokenedBoot(t, time.Now().Add(-30*time.Second))
	st := r5poll(b)
	b.d.recordTerminalTurns("default", b.byID, st, nil)
	b.pane = SubstateInteractiveMenu
	b.d.recordTerminalTurns("default", b.byID, st, nil)
	before := *b.sends
	b.restartDaemon()
	b.child.mu.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.d.seedTurnBaseline("default", b.byID, st)
		b.d.recordTerminalTurns("default", b.byID, st, nil)
	}()
	select {
	case <-done:
		b.child.mu.Unlock()
	case <-time.After(3 * time.Second):
		b.child.mu.Unlock()
		<-done
		t.Fatal("the seed pass blocked on the busy instance")
	}
	b.d.recordTerminalTurns("default", b.byID, st, nil)
	if *b.sends != before {
		t.Fatalf("held menu told again after a daemon restart: wakes %d -> %d", before, *b.sends)
	}
}

// A second request of the same kind, 1 s after the told one and with its own
// history line, comes in while the daemon is down.
func TestR5Opus_RestartSeedNearbySameKindRequestWakes(t *testing.T) {
	now := time.Now()
	b := newUntokenedBoot(t, now.Add(-30*time.Second))
	st := r5poll(b)
	b.d.recordTerminalTurns("default", b.byID, st, nil)
	first := now.Add(-3 * time.Second)
	b.pane = SubstateInteractiveMenu
	b.hookEvent("PermissionRequest", first)
	b.d.recordTerminalTurns("default", b.byID, st, nil)
	b.wantWakes(t, 1, "the first request")
	b.restartDaemon()
	b.hookEvent("PermissionRequest", first.Add(time.Second))
	b.d.seedTurnBaseline("default", b.byID, st)
	for range 3 {
		b.d.recordTerminalTurns("default", b.byID, st, nil)
	}
	b.wantWakes(t, 2, "a second request while the daemon was down")
}

// One request, seen by the poll and by the hook candidate of the same pass,
// while an async SessionStart has already replaced it in the hook file and
// the event history is off.
func TestR5Opus_TokenedPollThenCandidateIsOneWake(t *testing.T) {
	f := newTurnTestFixture(t)
	st := stubRestartPIDs(t)
	st.substate = string(SubstateIdleAtEmptyPrompt)
	prev := turnCachedSubstate
	turnCachedSubstate = func(*Instance) Substate { return SubstateIdleAtEmptyPrompt }
	t.Cleanup(func() { turnCachedSubstate = prev })
	f.freshStart(time.Now().Add(-10 * time.Second))
	st.hook = sessionStartNow()
	at := time.Now().Truncate(time.Second).Add(-1500 * time.Millisecond)
	hs := &HookStatus{Status: "waiting", Event: "PermissionRequest", UpdatedAt: at.Truncate(time.Second), ReceivedAt: at}
	cand, ok := terminalHookTransitionCandidate(f.child.Tool, hs)
	if !ok {
		t.Fatal("no candidate")
	}
	statuses := f.status("waiting")
	f.d.recordTerminalTurns("default", f.byID, statuses, map[string]*HookStatus{f.child.ID: hs})
	first := *f.sends
	f.d.emitHookTransitionCandidates("default", f.byID, statuses, statuses, map[string]hookTransitionCandidate{f.child.ID: cand})
	if first != 1 || *f.sends != 1 {
		t.Fatalf("one request must wake once: after the poll %d, after the candidate %d", first, *f.sends)
	}
}
