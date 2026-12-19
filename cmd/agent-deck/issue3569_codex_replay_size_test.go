package main

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

const r8Worker, r8Thread, r8Sender = "r8-worker", "r8-thread", "r8-sender"

func setupR8CodexReview(t *testing.T) string {
	t.Helper()
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("CODEX_HOME", "")
	t.Setenv("AGENTDECK_HOOK_GENERATION", "")
	setupCodexNotify2899(t, r8Worker, r8Thread)
	t.Cleanup(session.SetCommsLedgerForTest(false))
	return filepath.Join(getHooksDir(), r8Worker+".json")
}

func r8CodexReceipt(t *testing.T, turn string) string {
	t.Helper()
	prompt := session.SendEnvelope(r8Sender) + "\nReport the result."
	lock, err := session.AcquireCodexAcceptanceLock(r8Thread, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	rememberCodexSend(&codexAcceptedTurnReceipt{
		InstanceID: r8Worker, CodexSessionID: r8Thread, TurnGeneration: r8Thread + ":" + turn,
	}, prompt)
	return prompt
}

func r8CodexNotify(t *testing.T, event, turn, prompt, answer string) hookStatusFile {
	t.Helper()
	payload := map[string]any{"type": event, "thread-id": r8Thread, "turn-id": turn}
	if prompt != "" {
		payload["input-messages"] = []string{prompt}
	}
	if answer != "" {
		payload["last-assistant-message"] = answer
	}
	return runCodexNotifyPayload(t, r8Worker, payload)
}

func r8ReadCodexSnapshot(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestIssue3569CodexPublishedReplayDoesNotEndNextTurn(t *testing.T) {
	path := setupR8CodexReview(t)
	prompt := r8CodexReceipt(t, "turn-1")
	first := r8CodexNotify(t, "agent-turn-complete", "turn-1", prompt, "The check passed.")
	if first.CodexReplyFrom != r8Sender || !codexGenerationPublished(r8Worker, r8Thread, r8Thread+":turn-1") {
		t.Fatal("turn-1 did not publish its reply and marker")
	}
	started := r8CodexNotify(t, "turn/started", "turn-2", "", "")
	if started.Status != "running" || started.CodexReplyFrom != "" || started.CodexStartedGeneration != r8Thread+":turn-2" {
		t.Fatalf("turn-2 did not start: %+v", started)
	}
	before := r8ReadCodexSnapshot(t, path)
	// A repeated completion can arrive without its original prompt text.
	after := r8CodexNotify(t, "agent-turn-complete", "turn-1", "", "The check passed.")
	if !bytes.Equal(before, r8ReadCodexSnapshot(t, path)) {
		t.Fatalf("published replay changed turn-2 status to %q, event %q (started %q, completed %q)",
			after.Status, after.Event, after.CodexStartedGeneration, after.CodexCompletedGeneration)
	}
}

func TestIssue3569CodexUnfitReplyKeepsHeldReply(t *testing.T) {
	path := setupR8CodexReview(t)
	first := r8CodexNotify(t, "agent-turn-complete", "turn-1", r8CodexReceipt(t, "turn-1"), "First answer.")
	if first.CodexReplyFrom != r8Sender || first.CodexReplyText != "First answer." {
		t.Fatal("turn-1 did not publish its verified reply")
	}
	before := r8ReadCodexSnapshot(t, path)
	// A synthetic long event label exercises fixed metadata at the size limit
	// with compact thread, turn and sender identities and a short answer.
	prompt := r8CodexReceipt(t, "turn-2")
	r8CodexNotify(t, "agent-turn-complete/"+strings.Repeat("x", 64<<10), "turn-2", prompt, "Second answer.")
	after := r8ReadCodexSnapshot(t, path)
	if len(after) > 64<<10 || !json.Valid(after) {
		t.Errorf("unreadable replacement: %d bytes (held reply was %d bytes)", len(after), len(before))
	}
	if !bytes.Equal(before, after) {
		t.Error("an unpublishable reply replaced the readable held reply")
	}
	if codexGenerationPublished(r8Worker, r8Thread, r8Thread+":turn-2") {
		t.Error("the unpublishable turn-2 reply retired its receipt")
	}
	if retried := r8CodexNotify(t, "agent-turn-complete", "turn-2", prompt, "Second answer."); retried.CodexReplyText != "Second answer." {
		t.Errorf("a compact retry lost the reply: %q", retried.CodexReplyText)
	}
}

func TestIssue3569CodexReplySnapshotWithWideWriterCounters(t *testing.T) {
	path := setupR8CodexReview(t)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	generation := "fixture-generation"
	t.Setenv("AGENTDECK_HOOK_GENERATION", generation)
	state, err := json.Marshal(hookGenerationControl{Generation: generation, NextSequence: math.MaxUint64 - 1, InitialMessagePending: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(getHooksDir(), r8Worker+".generation.json"), state, 0600); err != nil {
		t.Fatal(err)
	}
	previous, err := json.Marshal(hookStatusFile{Status: "waiting", TurnSeq: math.MaxUint64, PromptTurnSeq: math.MaxUint64})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, previous, 0600); err != nil {
		t.Fatal(err)
	}
	summary := strings.Repeat("<é\"", 30<<10)
	answer := strings.Repeat("&é\"", 700) + "\n\n===AGENTDECK_DONE=== status=ok summary=" + summary
	hook := r8CodexNotify(t, "agent-turn-complete", "turn-1", r8CodexReceipt(t, "turn-1"), answer)
	if hook.TurnSeq != math.MaxUint64 || hook.PromptTurnSeq != math.MaxUint64 || hook.Sequence != math.MaxUint64 || !hook.InitialMessagePending {
		t.Fatal("writer did not add the configured counters and pending flag")
	}
	const limit = 64 << 10
	data := r8ReadCodexSnapshot(t, path)
	if len(data) > limit || len(data) < limit-8 || !json.Valid(data) {
		t.Fatalf("final snapshot with widest counters: %d bytes", len(data))
	}
	if hook.CodexReplyFrom != r8Sender || hook.CodexReplyText != session.CapTurnText(answer, session.MaxTurnTextBytes) {
		t.Fatal("capped reply did not survive byte budgeting")
	}
	if prefix, clipped := strings.CutSuffix(hook.DoneSummary, "…"); !clipped || !utf8.ValidString(prefix) || !strings.HasPrefix(summary, prefix) {
		t.Fatal("summary was not clipped at a rune boundary")
	}
	t.Logf("serialized snapshot with the widest counters: %d bytes", len(data))
}
