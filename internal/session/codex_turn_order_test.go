package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTurnOrderRollout(t *testing.T, home, thread string, records ...string) {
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

func turnStartRecord(at, turn string) string {
	return `{"timestamp":"` + at + `","type":"event_msg","payload":{"type":"task_started","turn_id":"` + turn + `"}}`
}

func TestCodexTurnStartedAfter(t *testing.T) {
	home := t.TempDir()
	writeTurnOrderRollout(t, home, "thr-a",
		turnStartRecord("2026-12-13T10:00:00Z", "t1"),
		turnStartRecord("2026-12-13T10:01:00Z", "t2"),
		turnStartRecord("2026-12-13T10:02:00Z", "t3"))
	writeTurnOrderRollout(t, home, "thr-b", turnStartRecord("2026-12-13T11:00:00Z", "b1"))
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
			after, known := CodexTurnStartedAfter(home, c.thread, c.turn, c.hThread, c.hTurn)
			if after != c.wantAfter || known != c.wantKnown {
				t.Fatalf("CodexTurnStartedAfter = (%v, %v), want (%v, %v)", after, known, c.wantAfter, c.wantKnown)
			}
		})
	}
}
