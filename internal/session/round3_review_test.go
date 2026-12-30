package session

import (
	"testing"
	"time"
)

func TestRound3ReviewQuietBootPollHonorsStatusProbeBudget(t *testing.T) {
	now := time.Now()
	boot := newUntokenedBoot(t, now.Add(-10*time.Second))
	statuses := map[string]string{boot.child.ID: "waiting"}
	boot.d.recordTerminalTurns("default", boot.byID, statuses, nil)
	boot.wantQuiet(t)

	// A detached status refresh can still own the instance lock after timeout.
	turnCachedSubstate = func(inst *Instance) Substate { return inst.CachedSubstate() }
	boot.child.mu.Lock()
	started := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		close(started)
		boot.d.recordTerminalTurns("default", boot.byID, statuses, nil)
		close(finished)
	}()
	<-started
	select {
	case <-finished:
		boot.child.mu.Unlock()
	case <-time.After(750 * time.Millisecond):
		boot.child.mu.Unlock()
		<-finished
		t.Fatal("an unchanged quiet boot stalled the terminal polling pass until the timed-out status probe released the instance lock")
	}
}

func TestRound3ReviewTokenedBootDeliversBlockingEvidence(t *testing.T) {
	for _, source := range []string{"latest hook", "history only"} {
		t.Run(source, func(t *testing.T) {
			fixture := newTurnTestFixture(t)
			stub := stubRestartPIDs(t)
			stub.substate = string(SubstateIdleAtEmptyPrompt)
			fixture.freshStart(time.Now().Add(-10 * time.Second))
			token, ok := readFreshStartToken(fixture.child.ID)
			if !ok {
				t.Fatal("missing fresh-start token")
			}
			zero := uint64(0)
			token.TurnSeq = &zero
			writeTokenFile(freshStartDir, fixture.child.ID, ".json", token)
			stub.hook = sessionStartNow()
			hookHistory(t, fixture.child.ID, "SessionStart")
			fixture.turnSeqFile(t, 0)
			statuses := fixture.status("waiting")
			fixture.d.recordTerminalTurns("default", fixture.byID, statuses, nil)
			if got := fixture.pending(t); len(got) != 1 || got[0] != freshStartLine || *fixture.sends != 0 {
				t.Fatalf("initial boot: records=%q wakes=%d", got, *fixture.sends)
			}

			hookHistory(t, fixture.child.ID, "SessionStart", "PermissionRequest")
			if source == "latest hook" {
				stub.hook = &HookStatus{Status: "waiting", Event: "PermissionRequest", UpdatedAt: time.Now()}
			}
			fixture.d.recordTerminalTurns("default", fixture.byID, statuses, nil)
			if got := fixture.pending(t); len(got) != 2 || got[1] != "urgent: " || *fixture.sends != 1 {
				t.Fatalf("blocking evidence from %s must wake after the boot: records=%q wakes=%d", source, got, *fixture.sends)
			}
		})
	}
}
