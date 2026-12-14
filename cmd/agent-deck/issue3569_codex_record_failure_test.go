package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// A completion is published only together with its completion record. If
// the record cannot be written, a later replay of that turn would look new
// and erase a newer verified reply, so the snapshot must stay as it was.
// If the status write fails instead, the record must not block the retry.
// The ledger is off so only the status snapshot carries the reply.
func TestIssue3569CodexCompletionRecordFailure(t *testing.T) {
	const instance, thread, sender = "record-worker", "record-thread", "record-sender"
	tagged := session.SendEnvelope(sender) + "\nRecord the result."
	const ordinary = "Check the working tree."
	setup := func(t *testing.T) {
		t.Setenv("XDG_DATA_HOME", "")
		t.Setenv("XDG_CONFIG_HOME", "")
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
	accept := func(t *testing.T, turn string) {
		t.Helper()
		lock, err := session.AcquireCodexAcceptanceLock(thread, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		rememberCodexSend(&codexAcceptedTurnReceipt{
			InstanceID: instance, CodexSessionID: thread, TurnGeneration: thread + ":" + turn,
		}, tagged)
		lock.Release()
	}
	snapshot := func(t *testing.T) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(getHooksDir(), instance+".json"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	// A record is written only when a verified reply is involved: the
	// completion carries a receipt, or the snapshot holds a reply. Ordinary
	// completions never wait on one (TestIssue3569CodexOrdinaryCompletionWritesNoRecord).
	t.Run("record-write-fails", func(t *testing.T) {
		setup(t)
		if hook := complete(t, "turn-0", ordinary, "Clean."); hook.CodexCompletedGeneration != thread+":turn-0" {
			t.Fatalf("ordinary turn-0 did not publish its status: %+v", hook)
		}
		fail := func() func() {
			orig := openCodexCompletionRecord
			openCodexCompletionRecord = func(string) (*os.File, error) { return nil, errors.New("injected record failure") }
			return func() { openCodexCompletionRecord = orig }
		}
		// A completion carrying a receipt is not published without its record.
		accept(t, "turn-1")
		restore := fail()
		before := snapshot(t)
		hook := complete(t, "turn-1", tagged, "Verified answer.")
		restore()
		if after := snapshot(t); after != before || codexGenerationPublished(instance, thread, thread+":turn-1") {
			t.Fatalf("turn-1 published without its completion record: generation %q", hook.CodexCompletedGeneration)
		}
		// The failed turn is retried once records work again.
		if hook := complete(t, "turn-1", tagged, "Verified answer."); hook.CodexReplyFrom != sender || hook.CodexReplyText != "Verified answer." {
			t.Fatalf("turn-1 retry did not publish its reply: %+v", hook)
		}
		// A held reply is not replaced by a completion without its record.
		restore = fail()
		before = snapshot(t)
		complete(t, "turn-2", ordinary, "Clean.")
		restore()
		if after := snapshot(t); after != before {
			t.Fatal("turn-2 replaced the held reply without its completion record")
		}
		// turn-0, the completion turn-1's reply replaced, was recorded with it.
		before = snapshot(t)
		hook = complete(t, "turn-0", ordinary, "Clean.")
		if after := snapshot(t); after != before || hook.CodexReplyFrom != sender || hook.CodexCompletedGeneration != thread+":turn-1" {
			t.Fatalf("older completion erased the verified reply: generation %q, sender %q",
				hook.CodexCompletedGeneration, hook.CodexReplyFrom)
		}
		if hook := complete(t, "turn-2", ordinary, "Clean."); hook.CodexCompletedGeneration != thread+":turn-2" || hook.CodexReplyFrom != "" {
			t.Fatalf("turn-2 retry did not publish: %+v", hook)
		}
	})

	// Codex rereview 4 and 7: an ordinary completion leaves no record, and a
	// verified reply records only the completion it replaces. A replay of a
	// turn older than that one cannot be placed from the snapshot, so it
	// publishes and clears the held reply, as every completion did on main.
	// This is the accepted fail-open trade-off: turn order is never read
	// from the rollout under the writer lock.
	t.Run("unrecorded-older-turn-fails-open", func(t *testing.T) {
		setup(t)
		complete(t, "turn-0", ordinary, "Baseline.")
		complete(t, "turn-1", ordinary, "First result.")
		accept(t, "turn-2")
		if hook := complete(t, "turn-2", tagged, "Verified result."); hook.CodexReplyFrom != sender {
			t.Fatalf("turn-2 did not publish its verified reply: %+v", hook)
		}
		if hook := complete(t, "turn-1", ordinary, "First result."); hook.CodexReplyFrom != sender || hook.CodexCompletedGeneration != thread+":turn-2" {
			t.Fatalf("replay of the replaced turn erased the verified reply: %+v", hook)
		}
		hook := complete(t, "turn-0", ordinary, "Baseline.")
		if hook.CodexCompletedGeneration != thread+":turn-0" || hook.CodexReplyFrom != "" || hook.CodexReplyText != "" {
			t.Fatalf("unrecorded completion did not publish as on main: generation %q, sender %q",
				hook.CodexCompletedGeneration, hook.CodexReplyFrom)
		}
	})

	t.Run("status-write-fails", func(t *testing.T) {
		setup(t)
		accept(t, "turn-1")
		if hook := complete(t, "turn-1", tagged, "Verified answer."); hook.CodexReplyFrom != sender {
			t.Fatalf("turn-1 did not publish its reply: %+v", hook)
		}
		// A stale hook generation makes the status writer refuse publication.
		t.Setenv("AGENTDECK_HOOK_GENERATION", "stale")
		complete(t, "turn-2", ordinary, "Clean.")
		t.Setenv("AGENTDECK_HOOK_GENERATION", "")
		if hook := complete(t, "turn-2", ordinary, "Clean."); hook.CodexCompletedGeneration != thread+":turn-2" || hook.CodexReplyFrom != "" {
			t.Fatalf("turn-2 retry after a refused status write did not publish: generation %q, sender %q",
				hook.CodexCompletedGeneration, hook.CodexReplyFrom)
		}
	})
}
