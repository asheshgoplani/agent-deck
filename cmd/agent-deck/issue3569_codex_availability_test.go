package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// An ordinary completion (no receipt, no held reply) publishes exactly as on
// main: it writes no completion record, so a record write that fails or
// hangs cannot block or delay it.
func TestIssue3569CodexOrdinaryCompletionWritesNoRecord(t *testing.T) {
	const instance, thread = "plain-worker", "plain-thread"
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	setupCodexNotify2899(t, instance, thread)
	t.Cleanup(session.SetCommsLedgerForTest(false))

	var calls atomic.Int32
	orig := openCodexCompletionRecord
	openCodexCompletionRecord = func(string) (*os.File, error) {
		calls.Add(1)
		time.Sleep(3 * time.Second)
		return nil, errors.New("injected record failure")
	}
	t.Cleanup(func() { openCodexCompletionRecord = orig })
	// A receipt directory that cannot be written must not matter either.
	recordDir := filepath.Join(getHooksDir(), ".codex-send", instance)
	if err := os.MkdirAll(recordDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(recordDir, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(recordDir, 0700) })

	if running := runCodexNotifyPayload(t, instance, map[string]any{
		"type": "turn/started", "thread-id": thread, "turn-id": "turn-1",
	}); running.Status != "running" {
		t.Fatalf("start did not publish: %q", running.Status)
	}
	for _, turn := range []string{"turn-1", "turn-2"} {
		start := time.Now()
		done := runCodexNotifyPayload(t, instance, map[string]any{
			"type": "agent-turn-complete", "thread-id": thread, "turn-id": turn,
			"input-messages":         []string{"Check the working tree."},
			"last-assistant-message": "Done.\n\n===AGENTDECK_DONE=== status=ok summary=Working tree checked",
		})
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("%s: ordinary completion waited on a record write: %v", turn, elapsed)
		}
		if done.Status != "waiting" || done.CodexCompletedGeneration != thread+":"+turn || done.DoneStatus != "ok" {
			t.Fatalf("%s: ordinary completion did not publish: status=%q generation=%q done=%q",
				turn, done.Status, done.CodexCompletedGeneration, done.DoneStatus)
		}
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("ordinary completions attempted %d completion record writes, want 0", n)
	}
	if done, _ := filepath.Glob(filepath.Join(recordDir, "*.done")); len(done) != 0 {
		t.Fatalf("ordinary completions left completion records: %v", done)
	}
}

// daemonStatusReadLimit is the most the daemon reads of a status snapshot
// (maxHookStatusFileSize in internal/session).
const daemonStatusReadLimit = 64 << 10

// A verified reply plus the largest done summary still yields a snapshot the
// daemon reads whole: the reply text is kept, the summary is clipped with a
// marker, and the receipt is retired only once that snapshot is written.
func TestIssue3569CodexVerifiedReplyFitsDaemonReader(t *testing.T) {
	const thread, turn, sender = "size-thread", "size-turn", "size-sender"
	reply := strings.Repeat("a", 2200)
	for _, tc := range []struct {
		name    string
		summary string
	}{
		{"summary-near-limit", strings.Repeat("s", 63<<10)},
		{"summary-past-limit", strings.Repeat("s", 96<<10)},
		{"escaped-multibyte-summary", strings.Repeat("<é\"", 30<<10)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const instance = "size-worker"
			t.Setenv("XDG_DATA_HOME", "")
			t.Setenv("XDG_CONFIG_HOME", "")
			setupCodexNotify2899(t, instance, thread)
			t.Cleanup(session.SetCommsLedgerForTest(false))
			prompt := session.SendEnvelope(sender) + "\nRecord the result."
			lock, err := session.AcquireCodexAcceptanceLock(thread, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			rememberCodexSend(&codexAcceptedTurnReceipt{
				InstanceID: instance, CodexSessionID: thread, TurnGeneration: thread + ":" + turn,
			}, prompt)
			lock.Release()

			runCodexNotifyPayload(t, instance, map[string]any{
				"type": "agent-turn-complete", "thread-id": thread, "turn-id": turn,
				"input-messages":         []string{prompt},
				"last-assistant-message": reply + "\n\n===AGENTDECK_DONE=== status=ok summary=" + tc.summary,
			})
			data, err := os.ReadFile(filepath.Join(getHooksDir(), instance+".json"))
			if err != nil {
				t.Fatal(err)
			}
			if len(data) > daemonStatusReadLimit {
				t.Fatalf("snapshot is %d bytes, past the daemon's %d-byte read", len(data), daemonStatusReadLimit)
			}
			var hook hookStatusFile
			if err := json.Unmarshal(data[:min(len(data), daemonStatusReadLimit)], &hook); err != nil {
				t.Fatalf("the daemon's read of the snapshot does not decode: %v", err)
			}
			want := session.CapTurnText(reply+"\n\n===AGENTDECK_DONE=== status=ok summary="+tc.summary, session.MaxTurnTextBytes)
			if hook.CodexReplyFrom != sender || hook.CodexReplyText != want {
				t.Fatalf("verified reply lost: sender %q, %d reply bytes", hook.CodexReplyFrom, len(hook.CodexReplyText))
			}
			clipped, ok := strings.CutSuffix(hook.DoneSummary, "…")
			if hook.DoneStatus != "ok" || !ok || !utf8.ValidString(clipped) || !strings.HasPrefix(tc.summary, clipped) || len(data) < daemonStatusReadLimit-256 {
				t.Fatalf("summary not clipped to the remaining room with a marker: status %q, %d bytes", hook.DoneStatus, len(hook.DoneSummary))
			}
			if !codexGenerationPublished(instance, thread, thread+":"+turn) {
				t.Fatal("receipt was not retired after the snapshot was written")
			}
		})
	}
}

// The receipt stays when the bounded snapshot cannot be written.
func TestIssue3569CodexReceiptKeptWhenBoundedWriteFails(t *testing.T) {
	const instance, thread, turn, sender = "keep-worker", "keep-thread", "keep-turn", "keep-sender"
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	setupCodexNotify2899(t, instance, thread)
	t.Cleanup(session.SetCommsLedgerForTest(false))
	prompt := session.SendEnvelope(sender) + "\nRecord the result."
	lock, err := session.AcquireCodexAcceptanceLock(thread, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	rememberCodexSend(&codexAcceptedTurnReceipt{
		InstanceID: instance, CodexSessionID: thread, TurnGeneration: thread + ":" + turn,
	}, prompt)
	lock.Release()
	payload := map[string]any{
		"type": "agent-turn-complete", "thread-id": thread, "turn-id": turn,
		"input-messages":         []string{prompt},
		"last-assistant-message": "Answer.\n\n===AGENTDECK_DONE=== status=ok summary=" + strings.Repeat("s", 96<<10),
	}
	// A stale hook generation makes the status writer refuse publication.
	t.Setenv("AGENTDECK_HOOK_GENERATION", "stale")
	raw, _ := json.Marshal(payload)
	origArgs := os.Args
	os.Args = []string{"agent-deck", "codex-notify", string(raw)}
	handleCodexNotify()
	os.Args = origArgs
	if codexGenerationPublished(instance, thread, thread+":"+turn) {
		t.Fatal("receipt retired although the snapshot was not written")
	}
	t.Setenv("AGENTDECK_HOOK_GENERATION", "")
	if hook := runCodexNotifyPayload(t, instance, payload); hook.CodexReplyFrom != sender || !strings.HasPrefix(hook.CodexReplyText, "Answer.") {
		t.Fatalf("retry did not publish the verified reply: sender %q text %q", hook.CodexReplyFrom, hook.CodexReplyText)
	}
}
