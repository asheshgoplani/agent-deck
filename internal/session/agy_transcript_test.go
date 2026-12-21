package session

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAgyNativeTranscript(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ANTIGRAVITY_DATA_DIR", dir)
	inst := &Instance{Tool: "antigravity", AntigravitySessionID: "conv-id"}
	path := filepath.Join(dir, "brain", "conv-id", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	good := `{"source":"USER_EXPLICIT","step_index":0,"type":"USER_INPUT","status":"DONE","content":"ask"}
{"source":"MODEL","step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","content":"answer","thinking":"private"}
`
	if err := os.WriteFile(path, []byte(good), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := inst.GetLastResponse()
	if err != nil || got.Content != "answer" || got.SessionID != "conv-id" || got.Role != "assistant" {
		t.Fatalf("got %+v (%v)", got, err)
	}
	for _, tail := range []string{`{"type":"USER_INPUT"}`, `{"type":"PLANNER_RESPONSE","status":"RUNNING"}`, "{broken"} {
		if err := os.WriteFile(path, []byte(good+tail+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := inst.GetLastResponse(); err == nil || got != nil {
			t.Fatalf("stale answer: %+v", got)
		}
	}
}

func TestAgyNativeTranscriptRejectsWrongConversation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ANTIGRAVITY_DATA_DIR", dir)
	path := filepath.Join(dir, "brain", "sibling", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{\"type\":\"PLANNER_RESPONSE\",\"status\":\"DONE\",\"source\":\"MODEL\",\"content\":\"sibling\"}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("sibling", filepath.Join(dir, "brain", "alias")); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"alias", "", "../brain/sibling", "sibling"} {
		inst := &Instance{Tool: "antigravity", AntigravitySessionID: id}
		if id == "sibling" {
			inst.SSHHost = "remote"
		}
		if got, err := inst.GetLastResponse(); err == nil || got != nil {
			t.Errorf("bad binding %s read %+v", id, got)
		}
	}
}
