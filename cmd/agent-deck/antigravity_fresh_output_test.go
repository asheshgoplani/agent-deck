package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func TestWaitForFreshOutputAntigravity(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	freshOutputTestConfig = &freshOutputConfig{pollInterval: time.Millisecond, timeout: 50 * time.Millisecond}
	t.Cleanup(func() { freshOutputTestConfig = nil })

	const id = "11111111-2222-4333-8444-555555555555"
	inst := &session.Instance{ID: "agy-fresh", Tool: "antigravity", AntigravitySessionID: id, ProjectPath: home}
	logs := filepath.Join(home, ".gemini", "antigravity-cli", "brain", id, ".system_generated", "logs")
	if err := os.MkdirAll(logs, 0o700); err != nil {
		t.Fatal(err)
	}
	sent := time.Date(2027, 1, 2, 3, 4, 5, 700e6, time.UTC)
	for _, tc := range []struct {
		name string
		at   time.Time
		want string
	}{
		{"earlier turn", sent.Add(-2 * time.Second), ""},
		{"same second", sent.Truncate(time.Second), "reply"},
		{"later", sent.Add(time.Minute), "reply"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stamp := tc.at.Format(time.RFC3339)
			data := fmt.Sprintf(`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":%q,"content":"<USER_REQUEST>q</USER_REQUEST>"}
{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":%q,"content":"reply"}
`, stamp, stamp)
			if err := os.WriteFile(filepath.Join(logs, "transcript_full.jsonl"), []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := waitForFreshOutput(inst, sent, nil)
			if tc.want == "" {
				if err == nil || got != nil {
					t.Fatalf("returned an earlier turn: %+v", got)
				}
				return
			}
			if err != nil || got == nil || got.Content != tc.want {
				t.Fatalf("got %+v, %v", got, err)
			}
		})
	}
}
