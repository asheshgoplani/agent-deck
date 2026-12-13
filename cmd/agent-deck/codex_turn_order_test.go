package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func writeCodexTurnOrderRollout(t *testing.T, home, thread string, records ...string) {
	t.Helper()
	dir := filepath.Join(home, "sessions", "2026", "12", "13")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"type":"session_meta","payload":{"id":"` + thread + `"}}` + "\n" + strings.Join(records, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, "rollout-2026-12-13T00-00-00-"+thread+".jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func codexTurnStartRecord(at, turn string) string {
	return `{"timestamp":"` + at + `","type":"event_msg","payload":{"type":"task_started","turn_id":"` + turn + `"}}`
}

// The rollout is the only proof of turn order that the snapshot guard in
// handleCodexNotify trusts, and it may only hold a completion back on proof
// that its turn is older: anything it cannot prove publishes.
func TestCodexTurnStartedBefore(t *testing.T) {
	home := t.TempDir()
	writeCodexTurnOrderRollout(t, home, "thr-a",
		codexTurnStartRecord("2026-12-13T10:00:00Z", "t1"),
		codexTurnStartRecord("2026-12-13T10:01:00Z", "t2"),
		codexTurnStartRecord("2026-12-13T10:02:00Z", "t3"))
	writeCodexTurnOrderRollout(t, home, "thr-b", codexTurnStartRecord("2026-12-13T11:00:00Z", "b1"))
	// Both starts lie far more than any fixed tail from the end: a long
	// turn's output follows them.
	output := `{"type":"response_item","payload":{"type":"function_call_output","output":"` + strings.Repeat("x", 32<<10) + `"}}`
	long := []string{codexTurnStartRecord("2026-12-13T12:00:00Z", "l1"), codexTurnStartRecord("2026-12-13T12:01:00Z", "l2")}
	for range 320 {
		long = append(long, output)
	}
	// One line longer than any turn start, split across read chunks.
	long = append(long, `{"type":"response_item","payload":{"output":"`+strings.Repeat("y", 1<<20)+`"}}`)
	writeCodexTurnOrderRollout(t, home, "thr-long", long...)
	cases := []struct {
		name                  string
		thread, turn, hThread string
		hTurn                 string
		want                  bool
	}{
		{"older-turn-same-thread", "thr-a", "t1", "thr-a", "t2", true},
		{"newer-turn-same-thread", "thr-a", "t3", "thr-a", "t2", false},
		{"same-turn", "thr-a", "t2", "thr-a", "t2", false},
		{"unknown-turn-is-not-older", "thr-a", "t9", "thr-a", "t2", false},
		{"unknown-held-turn", "thr-a", "t1", "thr-a", "t9", false},
		{"neither-turn-in-rollout", "thr-a", "t8", "thr-a", "t9", false},
		{"missing-rollout", "thr-x", "t1", "thr-x", "t2", false},
		{"newer-thread", "thr-b", "b1", "thr-a", "t3", false},
		{"older-thread", "thr-a", "t3", "thr-b", "b1", true},
		{"glob-in-thread-id", "thr-*", "t1", "thr-*", "t2", false},
		{"long-turn-newer", "thr-long", "l2", "thr-long", "l1", false},
		{"long-turn-older", "thr-long", "l1", "thr-long", "l2", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := session.CodexTurnStartedBefore(home, c.thread, c.turn, c.hThread, c.hTurn); got != c.want {
				t.Fatalf("CodexTurnStartedBefore = %v, want %v", got, c.want)
			}
		})
	}
}
