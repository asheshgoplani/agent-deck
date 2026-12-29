package session

import (
	"testing"
	"time"
)

func TestHookTurnUnseenConversationSwitchIsNoTurn(t *testing.T) {
	visit := time.Unix(2000, 0)
	hs := &HookStatus{Status: "waiting", Event: "SessionEnd", ReceivedAt: visit.Add(time.Second), UpdatedAt: visit.Add(time.Second), PriorWaitingAt: visit.Add(-time.Second)}
	if HookTurnUnseen(hs, visit, true) {
		t.Error("conversation switch after a seen turn must not read as unseen")
	}
	hs.PriorWaitingAt = visit.Add(time.Second)
	if !HookTurnUnseen(hs, visit, true) {
		t.Error("conversation switch carrying an unseen turn must read as unseen")
	}
}

func TestRestartPriorWaitingNSOverConversationSwitchCarries(t *testing.T) {
	if got := RestartPriorWaitingNS("waiting", "SessionEnd", 0, 500, 123); got != 123 {
		t.Errorf("got %d, want carried 123", got)
	}
	if got := RestartPriorWaitingNS(HookRecordStatus("waiting", "exited"), "SessionEnd", 0, 500, 123); got != 0 {
		t.Errorf("clean exit got %d, want 0", got)
	}
}
