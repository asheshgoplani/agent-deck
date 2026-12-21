package session

import (
	"os"
	"path/filepath"
	"strings"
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
	got, err := inst.GetAgyDisplayResponse()
	if err != nil || got.Content != "answer" || got.SessionID != "conv-id" || got.Role != "assistant" {
		t.Fatalf("got %+v (%v)", got, err)
	}
	for _, tail := range []string{`{"type":"USER_INPUT"}`, `{"type":"PLANNER_RESPONSE","status":"RUNNING"}`, "{broken"} {
		if err := os.WriteFile(path, []byte(good+tail+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if got, err := inst.GetAgyDisplayResponse(); err == nil || got != nil {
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
	if err := os.WriteFile(path, []byte("{\"type\":\"PLANNER_RESPONSE\",\"step_index\":7,\"status\":\"DONE\",\"source\":\"MODEL\",\"content\":\"sibling\"}\n"), 0600); err != nil {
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
		if got, err := inst.GetAgyDisplayResponse(); err == nil || got != nil {
			t.Errorf("bad binding %s read %+v", id, got)
		}
	}
}

func TestAgyNativeTranscriptDisplay(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ANTIGRAVITY_DATA_DIR", dir)
	inst := &Instance{Tool: "antigravity", AntigravitySessionID: "conv-id"}
	path := filepath.Join(dir, "brain", "conv-id", ".system_generated", "logs")
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, row string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(path, name), []byte(row+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const short, full = "transcript.jsonl", "transcript_full.jsonl"
	const step = `{"source":"MODEL","step_index":7,"created_at":"2026-12-20T00:00:00Z","type":"PLANNER_RESPONSE","status":"DONE","content":"answer"`
	write(short, step+"}")
	t.Setenv("AGENTDECK_AGY_TRANSCRIPT", "")
	if got, err := inst.GetLastResponse(); err == nil || got != nil {
		t.Error("transcripts enabled by default")
	}
	t.Setenv("AGENTDECK_AGY_TRANSCRIPT", "1")
	if got, _ := inst.GetLastResponseBestEffort(); got != nil && got.Content == "answer" {
		t.Error("display setting affected send --wait")
	}
	check := func(want string) {
		t.Helper()
		got, err := inst.GetAgyDisplayResponse()
		if want == "" {
			if err == nil || got != nil {
				t.Error("unexpected answer")
			}
		} else if err != nil || got == nil || got.Content != want {
			t.Errorf("wrong answer or read error: %v", err)
		}
	}
	write(short, step+`,"tool_calls":[{"name":"read"}]}`)
	check("")
	write(short, step+`,"truncated_fields":["thinking"]}`)
	check("answer")
	write(short, step+`,"truncated_fields":["content"]}`)
	check("")
	write(full, strings.Replace(step, "7", "6", 1)+"}")
	check("")
	reply := strings.Repeat("語", 4097)
	fullText := strings.Replace(step, "answer", reply, 1) + "}"
	write(full, fullText)
	check(reply)
	if got, _, _ := inst.GetLastResponseAtVersion(nil, ""); got != nil && got.Content == reply {
		t.Error("shared versioned reader exposed opt-in transcript")
	}
	if got, _ := inst.GetLastResponse(); got != nil && got.Content == reply {
		t.Error("shared reader exposed opt-in transcript")
	}
	inst.ConductorName = "managed"
	check("")
	inst.ConductorName = ""
	inst.IsConductor = true
	check("")
	inst.IsConductor = false
	if err := os.Rename(filepath.Join(path, full), filepath.Join(path, "other")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("other", filepath.Join(path, full)); err != nil {
		t.Fatal(err)
	}
	check("")
}
