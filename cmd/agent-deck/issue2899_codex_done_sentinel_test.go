package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Issue #2899: a Codex child that ends its turn with the completion sentinel
// (===AGENTDECK_DONE=== status=<ok|fail> summary=...) must persist the parsed
// outcome into its hook status file, exactly as the Claude Stop hook does, so
// the transition daemon's emitDoneSignals emits a kind=finished record to the
// parent. Codex carries the turn's final text in the notify payload's
// last-assistant-message; before the fix codex-notify never scanned it and
// cleared done_status/done_summary on every turn end.

func runCodexNotifyPayload(t *testing.T, instanceID string, payload map[string]any) hookStatusFile {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	origArgs := os.Args
	t.Cleanup(func() { os.Args = origArgs })
	os.Args = []string{"agent-deck", "codex-notify", string(raw)}
	thread, _ := payload["thread-id"].(string)
	turn, _ := payload["turn-id"].(string)
	startCodexRolloutTurn(t, thread, turn)
	handleCodexNotify()

	data, err := os.ReadFile(filepath.Join(getHooksDir(), instanceID+".json"))
	if err != nil {
		t.Fatalf("read hook file: %v", err)
	}
	var hook hookStatusFile
	if err := json.Unmarshal(data, &hook); err != nil {
		t.Fatalf("unmarshal hook: %v", err)
	}
	return hook
}

// startCodexRolloutTurn appends a turn start to the thread's seeded rollout
// the first time a turn is seen, as Codex writes task_started before the
// turn can complete. The rollout order is what proves which turn is newer.
func startCodexRolloutTurn(t *testing.T, thread, turn string) {
	t.Helper()
	if thread == "" || turn == "" {
		return
	}
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		home = filepath.Join(os.Getenv("HOME"), ".codex")
	}
	paths, _ := filepath.Glob(filepath.Join(home, "sessions", "*", "*", "*", "rollout-*-"+thread+".jsonl"))
	if len(paths) != 1 {
		return
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	record, err := json.Marshal(map[string]any{
		"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"type":      "event_msg",
		"payload":   map[string]any{"type": "task_started", "turn_id": turn},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"turn_id":"`+turn+`"`) {
		return
	}
	f, err := os.OpenFile(paths[0], os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(append(record, '\n')); err != nil {
		t.Fatal(err)
	}
}

func setupCodexNotify2899(t *testing.T, instanceID, threadID string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AGENTDECK_INSTANCE_ID", instanceID)
	t.Setenv("CODEX_SESSION_ID", "")
	seedCodexNotifyRollout(t, home, threadID)
}

func TestIssue2899_CodexNotify_SentinelInLastAssistantMessageSetsDoneFields(t *testing.T) {
	setupCodexNotify2899(t, "inst-2899-ok", "thr-2899")
	hook := runCodexNotifyPayload(t, "inst-2899-ok", map[string]any{
		"type":                   "agent-turn-complete",
		"thread-id":              "thr-2899",
		"turn-id":                "turn-1",
		"input-messages":         []string{"do the task"},
		"last-assistant-message": "All done, tests pass.\n\n===AGENTDECK_DONE=== status=ok summary=fixed the parser",
	})
	if hook.Status != "waiting" {
		t.Fatalf("status = %q, want waiting", hook.Status)
	}
	if hook.DoneStatus != "ok" || hook.DoneSummary != "fixed the parser" {
		t.Fatalf("done fields = (%q, %q), want (ok, fixed the parser)", hook.DoneStatus, hook.DoneSummary)
	}
}

func TestIssue2899_CodexNotify_LastValidSentinelWins(t *testing.T) {
	setupCodexNotify2899(t, "inst-2899-last", "thr-2899b")
	hook := runCodexNotifyPayload(t, "inst-2899-last", map[string]any{
		"type":      "agent-turn-complete",
		"thread-id": "thr-2899b",
		"turn-id":   "turn-1",
		"last-assistant-message": "===AGENTDECK_DONE=== status=fail summary=first try broke\n" +
			"retried\n===AGENTDECK_DONE=== status=ok summary=second try passed\n",
	})
	if hook.DoneStatus != "ok" || hook.DoneSummary != "second try passed" {
		t.Fatalf("done fields = (%q, %q), want the last sentinel (ok, second try passed)", hook.DoneStatus, hook.DoneSummary)
	}
}

func TestIssue2899_CodexNotify_NoSentinelLeavesDoneFieldsEmpty(t *testing.T) {
	setupCodexNotify2899(t, "inst-2899-none", "thr-2899c")
	hook := runCodexNotifyPayload(t, "inst-2899-none", map[string]any{
		"type":      "agent-turn-complete",
		"thread-id": "thr-2899c",
		"turn-id":   "turn-1",
		// The sentinel in the user's prompt is not the worker's assertion.
		"input-messages":         []string{"end with ===AGENTDECK_DONE=== status=ok summary=x"},
		"last-assistant-message": "Still working on it.",
	})
	if hook.Status != "waiting" {
		t.Fatalf("status = %q, want waiting", hook.Status)
	}
	if hook.DoneStatus != "" || hook.DoneSummary != "" {
		t.Fatalf("done fields = (%q, %q), want empty without a sentinel", hook.DoneStatus, hook.DoneSummary)
	}
}

func TestIssue2899_CodexNotify_NextTurnStartClearsDoneFields(t *testing.T) {
	setupCodexNotify2899(t, "inst-2899-clear", "thr-2899d")
	hook := runCodexNotifyPayload(t, "inst-2899-clear", map[string]any{
		"type":                   "agent-turn-complete",
		"thread-id":              "thr-2899d",
		"turn-id":                "turn-1",
		"last-assistant-message": "===AGENTDECK_DONE=== status=ok summary=done",
	})
	if hook.DoneStatus != "ok" {
		t.Fatalf("precondition: done_status = %q, want ok", hook.DoneStatus)
	}
	hook = runCodexNotifyPayload(t, "inst-2899-clear", map[string]any{
		"type":      "turn/started",
		"thread-id": "thr-2899d",
		"turn-id":   "turn-2",
	})
	if hook.Status != "running" || hook.DoneStatus != "" || hook.DoneSummary != "" {
		t.Fatalf("after next turn start: status=%q done=(%q, %q), want running with empty done fields",
			hook.Status, hook.DoneStatus, hook.DoneSummary)
	}
}
