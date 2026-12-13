package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Codex rereview 5: a turn can write far more output than any fixed rollout
// tail between its start and its completion. Its verified reply and done
// sentinel must still replace the previous turn's reply. The writer never
// reads the rollout, so its length cannot matter.
func TestIssue3569CodexLongTurnStillCompletes(t *testing.T) {
	const instance, thread, sender = "long-worker", "long-thread", "long-sender"
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	setupCodexNotify2899(t, instance, thread)
	home := filepath.Join(os.Getenv("HOME"), ".codex")
	t.Setenv("CODEX_HOME", home)
	t.Cleanup(session.SetCommsLedgerForTest(false))

	const firstTurn, nextTurn = "turn-1", "turn-2"
	prompt := session.SendEnvelope(sender) + "\nRun the checks."
	reply := func(turn, answer string) hookStatusFile {
		t.Helper()
		lock, err := session.AcquireCodexAcceptanceLock(thread, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		rememberCodexSend(&codexAcceptedTurnReceipt{
			InstanceID: instance, CodexSessionID: thread, TurnGeneration: thread + ":" + turn,
		}, prompt)
		lock.Release()
		return runCodexNotifyPayload(t, instance, map[string]any{
			"type": "agent-turn-complete", "thread-id": thread, "turn-id": turn,
			"input-messages": []string{prompt}, "last-assistant-message": answer,
		})
	}

	paths, err := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*-"+thread+".jsonl"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("find seeded rollout: %v, %v", paths, err)
	}
	appendRollout := func(record string) {
		t.Helper()
		file, err := os.OpenFile(paths[0], os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, writeErr := file.WriteString(record)
		closeErr := file.Close()
		if writeErr != nil || closeErr != nil {
			t.Fatalf("append rollout: write %v, close %v", writeErr, closeErr)
		}
	}
	start := func(turn string) {
		t.Helper()
		appendRollout(`{"type":"event_msg","payload":{"type":"task_started","turn_id":"` + turn + `"}}` + "\n")
	}
	start(firstTurn)
	if hook := reply(firstTurn, "First result."); hook.CodexReplyFrom != sender || hook.CodexReplyText != "First result." {
		t.Fatalf("first reply was not published: generation %q, sender %q", hook.CodexCompletedGeneration, hook.CodexReplyFrom)
	}

	start(nextTurn)
	output := `{"type":"response_item","payload":{"type":"function_call_output","output":"` +
		strings.Repeat("x", 32<<10) + `"}}` + "\n"
	appendRollout(strings.Repeat(output, 288))

	const answer = "Checks passed.\n\n===AGENTDECK_DONE=== status=ok summary=checks complete"
	hook := reply(nextTurn, answer)
	if hook.CodexCompletedGeneration != thread+":"+nextTurn || hook.CodexReplyFrom != sender ||
		hook.CodexReplyText != answer || hook.DoneStatus != "ok" {
		t.Fatalf("long turn completion did not publish: generation %q, sender %q, reply %q, done %q",
			hook.CodexCompletedGeneration, hook.CodexReplyFrom, hook.CodexReplyText, hook.DoneStatus)
	}
}
