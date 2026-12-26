package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// A late completion of any turn that already completed must never replace
// a newer verified reply, whether or not that turn routed a reply and
// however many turns followed it. The ledger is off so only the status
// snapshot carries the reply.
func TestIssue3569CodexLateCompletionKeepsNewerReply(t *testing.T) {
	const instance, thread, sender = "order-worker", "order-thread", "order-sender"
	tagged := session.SendEnvelope(sender) + "\nRecord the result."
	const untagged = "Check the working tree."
	setup := func(t *testing.T) {
		setupCodexNotify2899(t, instance, thread)
		t.Cleanup(session.SetCommsLedgerForTest(false))
	}
	complete := func(t *testing.T, turn, prompt, answer string) hookStatusFile {
		t.Helper()
		return runCodexNotifyPayload(t, instance, map[string]any{
			"type": "agent-turn-complete", "thread-id": thread, "turn-id": turn,
			"input-messages": []string{prompt}, "last-assistant-message": answer,
		})
	}
	verified := func(t *testing.T, turn string) {
		t.Helper()
		lock, err := session.AcquireCodexAcceptanceLock(thread, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		rememberCodexSend(&codexAcceptedTurnReceipt{
			InstanceID: instance, CodexSessionID: thread, TurnGeneration: thread + ":" + turn,
		}, tagged)
		lock.Release()
		if hook := complete(t, turn, tagged, "Done "+turn); hook.CodexReplyFrom != sender ||
			hook.CodexReplyText != "Done "+turn || hook.CodexCompletedGeneration != thread+":"+turn {
			t.Fatalf("verified %s did not publish its reply: %+v", turn, hook)
		}
	}
	snapshot := func(t *testing.T) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(getHooksDir(), instance+".json"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	keeps := func(t *testing.T, turn, prompt, newest string) {
		t.Helper()
		before := snapshot(t)
		hook := complete(t, turn, prompt, "late")
		if after := snapshot(t); after != before || hook.CodexCompletedGeneration != thread+":"+newest || hook.CodexReplyFrom != sender {
			t.Fatalf("late completion of %s replaced %s's verified reply: generation %q, sender %q",
				turn, newest, hook.CodexCompletedGeneration, hook.CodexReplyFrom)
		}
	}

	t.Run("untagged", func(t *testing.T) {
		setup(t)
		if hook := complete(t, "turn-1", untagged, "Clean."); hook.CodexCompletedGeneration != thread+":turn-1" || hook.CodexReplyFrom != "" {
			t.Fatalf("ordinary turn-1 did not publish its status: %+v", hook)
		}
		verified(t, "turn-2")
		keeps(t, "turn-1", untagged, "turn-2")
		keeps(t, "turn-1", "", "turn-2")
	})

	t.Run("after33", func(t *testing.T) {
		setup(t)
		for i := 1; i <= 33; i++ {
			verified(t, fmt.Sprintf("turn-%d", i))
		}
		keeps(t, "turn-1", tagged, "turn-33")
		keeps(t, "turn-2", "", "turn-33")
	})

	t.Run("new-turn", func(t *testing.T) {
		setup(t)
		verified(t, "turn-1")
		// A genuinely new turn replaces the previous reply as before.
		if hook := complete(t, "turn-2", untagged, "Clean."); hook.CodexCompletedGeneration != thread+":turn-2" ||
			hook.CodexReplyFrom != "" || hook.CodexReplyText != "" {
			t.Fatalf("new ordinary turn-2 did not replace turn-1's delivered reply: %+v", hook)
		}
		verified(t, "turn-3")
		keeps(t, "turn-2", untagged, "turn-3")
		// The TUI removes the snapshot on attach-return; a new turn still
		// publishes from scratch.
		if err := os.Remove(filepath.Join(getHooksDir(), instance+".json")); err != nil {
			t.Fatal(err)
		}
		verified(t, "turn-4")
	})
}

// Reply receipts and completion records belong to their session and go
// with its other hook artifacts when it is deleted.
func TestIssue3569CodexSendReceiptsPrunedOnDelete(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("AGENTDECK_PROFILE", "")
	storage, err := session.NewStorageWithProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	gone := session.NewInstanceWithTool("gone", t.TempDir(), "codex")
	keep := session.NewInstanceWithTool("keep", t.TempDir(), "codex")
	if err := saveSessionData(storage, []*session.Instance{gone, keep}, nil); err != nil {
		t.Fatal(err)
	}
	const thread = "prune-thread"
	for _, inst := range []*session.Instance{gone, keep} {
		rememberCodexSend(&codexAcceptedTurnReceipt{
			InstanceID: inst.ID, CodexSessionID: thread, TurnGeneration: thread + ":turn-1",
		}, session.SendEnvelope("sender")+"\nhi")
		if _, err := os.Lstat(codexSendPath(inst.ID, thread)); err != nil {
			t.Fatalf("receipt for %s not written: %v", inst.ID, err)
		}
	}
	if err := storage.DeleteInstance(gone.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(codexSendPath(gone.ID, thread)); !os.IsNotExist(err) {
		t.Fatalf("deleted session's reply receipts remain at %s (%v)", codexSendPath(gone.ID, thread), err)
	}
	if _, err := os.Lstat(codexSendPath(keep.ID, thread)); err != nil {
		t.Fatalf("another session's reply receipts were pruned: %v", err)
	}
}
