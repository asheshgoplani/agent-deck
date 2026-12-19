package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// The notify writer reads its status snapshot as main does. A valid snapshot
// larger than any read cap, such as one holding a long done summary, must be
// replaced by the next completion and keep its turn counter.
func TestIssue3569CodexNotifyReplacesOversizedSnapshot(t *testing.T) {
	const instance, thread = "large-worker", "large-thread"
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	setupCodexNotify2899(t, instance, thread)
	t.Cleanup(session.SetCommsLedgerForTest(false))

	summary := strings.Repeat("s", 96<<10)
	first := runCodexNotifyPayload(t, instance, map[string]any{
		"type": "agent-turn-complete", "thread-id": thread, "turn-id": "turn-1",
		"last-assistant-message": "Done.\n\n===AGENTDECK_DONE=== status=ok summary=" + summary,
	})
	if first.DoneSummary != summary {
		t.Fatalf("first completion did not store its summary: %d bytes", len(first.DoneSummary))
	}
	info, err := os.Stat(filepath.Join(getHooksDir(), instance+".json"))
	if err != nil || info.Size() <= 64<<10 {
		t.Fatalf("snapshot is not oversized: %v, %v", info, err)
	}

	next := runCodexNotifyPayload(t, instance, map[string]any{
		"type": "agent-turn-complete", "thread-id": thread, "turn-id": "turn-2",
		"last-assistant-message": "Next.",
	})
	if next.CodexCompletedGeneration != thread+":turn-2" || next.DoneSummary != "" ||
		next.CodexCompletedSequence < first.CodexCompletedSequence {
		t.Fatalf("next completion did not replace the oversized snapshot: generation %q, summary %d bytes, sequence %d (was %d)",
			next.CodexCompletedGeneration, len(next.DoneSummary), next.CodexCompletedSequence, first.CodexCompletedSequence)
	}
}

// The notify writer decides from the snapshot alone: rollout content cannot
// change the outcome. TestIssue3569CodexWriterLockReadsNoRollout shows the
// locked writer does not open the rollout at all.
func TestIssue3569CodexNotifyIgnoresRollout(t *testing.T) {
	const instance, thread, sender = "rollout-worker", "rollout-thread", "rollout-sender"
	tagged := session.SendEnvelope(sender) + "\nRun the checks."
	setup := func(t *testing.T) string {
		t.Helper()
		t.Setenv("XDG_DATA_HOME", "")
		t.Setenv("XDG_CONFIG_HOME", "")
		setupCodexNotify2899(t, instance, thread)
		t.Cleanup(session.SetCommsLedgerForTest(false))
		paths, err := filepath.Glob(filepath.Join(os.Getenv("HOME"), ".codex", "sessions", "*", "*", "*", "rollout-*-"+thread+".jsonl"))
		if err != nil || len(paths) != 1 {
			t.Fatalf("find seeded rollout: %v, %v", paths, err)
		}
		return paths[0]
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
		if hook := complete(t, turn, tagged, "Done "+turn); hook.CodexReplyFrom != sender {
			t.Fatalf("verified %s did not publish its reply: %+v", turn, hook)
		}
	}
	appendRollout := func(t *testing.T, path, text string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, writeErr := f.WriteString(text)
		if closeErr := f.Close(); writeErr != nil || closeErr != nil {
			t.Fatalf("append rollout: write %v, close %v", writeErr, closeErr)
		}
	}
	start := func(turn string) string {
		return `{"type":"event_msg","payload":{"type":"task_started","turn_id":"` + turn + `"}}` + "\n"
	}

	// The rollout says turn-1 started first, but turn-1 has never completed
	// here, so the snapshot alone cannot call it older: it is delivered, as
	// main delivers every completion.
	t.Run("rollout-order-does-not-hold-back", func(t *testing.T) {
		rollout := setup(t)
		appendRollout(t, rollout, start("turn-1")+start("turn-2"))
		verified(t, "turn-2")
		hook := complete(t, "turn-1", "Check the tree.", "Clean.")
		if hook.CodexCompletedGeneration != thread+":turn-1" || hook.CodexReplyFrom != "" {
			t.Fatalf("rollout order held a completion back: generation %q, sender %q",
				hook.CodexCompletedGeneration, hook.CodexReplyFrom)
		}
	})
}
