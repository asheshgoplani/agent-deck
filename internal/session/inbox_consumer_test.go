package session

import (
	"os"
	"testing"
	"time"
)

func TestPendingInboxTurnsRecoversStagedTurn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	parent := "snapshot-parent"
	ev := TransitionNotificationEvent{ChildSessionID: "child", LastOutputHash: "turn:one", Timestamp: time.Now()}
	if err := CommitToInbox(parent, ev); err != nil {
		t.Fatal(err)
	}
	lock, err := acquireInboxLock(parent)
	if err != nil {
		t.Fatal(err)
	}
	_, err = stageInboxDrainLocked(parent)
	lock.Release()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		got, err := PendingInboxTurns(parent)
		if err != nil || len(got) != 1 || got[0].TurnFingerprint != TurnFingerprint(ev) {
			t.Fatalf("snapshot: %v, %v", got, err)
		}
	}
	got, err := DrainInboxForParent(parent)
	if err != nil || len(got) != 1 {
		t.Fatalf("drain: %v, %v", got, err)
	}
	if err = os.WriteFile(consumedTurnsPathFor(parent), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = PendingInboxTurns(parent); err == nil {
		t.Fatal("snapshot accepted a restored ledger")
	}
}
