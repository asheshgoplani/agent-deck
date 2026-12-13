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
// handleCodexNotify trusts; anything it cannot prove keeps the held reply.
func TestCodexTurnStartedAfter(t *testing.T) {
	home := t.TempDir()
	writeCodexTurnOrderRollout(t, home, "thr-a",
		codexTurnStartRecord("2026-12-13T10:00:00Z", "t1"),
		codexTurnStartRecord("2026-12-13T10:01:00Z", "t2"),
		codexTurnStartRecord("2026-12-13T10:02:00Z", "t3"))
	writeCodexTurnOrderRollout(t, home, "thr-b", codexTurnStartRecord("2026-12-13T11:00:00Z", "b1"))
	cases := []struct {
		name                  string
		thread, turn, hThread string
		hTurn                 string
		wantAfter, wantKnown  bool
	}{
		{"older-turn-same-thread", "thr-a", "t1", "thr-a", "t2", false, true},
		{"newer-turn-same-thread", "thr-a", "t3", "thr-a", "t2", true, true},
		{"unknown-turn-is-not-newer", "thr-a", "t9", "thr-a", "t2", false, true},
		{"neither-turn-in-rollout", "thr-a", "t8", "thr-a", "t9", false, false},
		{"missing-rollout", "thr-x", "t1", "thr-x", "t2", false, false},
		{"newer-thread", "thr-b", "b1", "thr-a", "t3", true, true},
		{"older-thread", "thr-a", "t3", "thr-b", "b1", false, true},
		{"glob-in-thread-id", "thr-*", "t3", "thr-*", "t2", false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			after, known := session.CodexTurnStartedAfter(home, c.thread, c.turn, c.hThread, c.hTurn)
			if after != c.wantAfter || known != c.wantKnown {
				t.Fatalf("CodexTurnStartedAfter = (%v, %v), want (%v, %v)", after, known, c.wantAfter, c.wantKnown)
			}
		})
	}
}
