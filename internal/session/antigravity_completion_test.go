package session

import (
	"strings"
	"testing"
)

func TestAgyCompletion(t *testing.T) {
	const attempt = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const conversation = "528bd5c5-c5df-4d58-bd90-605173d0a6bc"
	const stream = `{"event":"init","conversation_id":"ID","init":{"cwd":"/work"}}
{"event":"step_update","step_update":{"conversation_id":"ID","step_type":"user_input","state":"DONE","step_index":0}}
{"event":"step_update","step_update":{"conversation_id":"ID","step_type":"agent_response","state":"ACTIVE","step_index":1,"thinking":"omit","text_delta":"REF answer"}}
{"event":"step_update","step_update":{"conversation_id":"ID","step_type":"agent_response","state":"DONE","step_index":1}}
{"event":"result","result":{"conversation_id":"ID","status":"SUCCESS","num_turns":1,"response":"REF answer\n"}}
`
	s := strings.NewReplacer("ID", conversation, "REF", attempt).Replace(stream)
	result, err := AgyCompletion(strings.NewReader(s), attempt, "/work")
	if err != nil || result.Conversation != conversation || result.Reply != "answer" {
		t.Fatalf("valid turn: %+v %v", result, err)
	}
	if got, err := result.ExportAntigravity("question", 100); err != nil || got.User != "question" || got.Assistant != "answer" {
		t.Fatalf("handoff: %+v %v", got, err)
	}
	if _, err := result.ExportAntigravity("question", 4); err == nil {
		t.Fatal("oversized handoff")
	}
	for name, bad := range map[string]string{
		"wrong workdir":  strings.Replace(s, "/work", "/elsewhere", 1),
		"previous":       strings.ReplaceAll(s, attempt, "old"),
		"foreign":        strings.Replace(s, conversation, attempt, 1),
		"interleaved":    strings.Replace(s, "agent_response", "user_input", 1),
		"tool":           strings.Replace(s, "agent_response", "tool_call", 1),
		"tool metadata":  strings.Replace(s, `"state":"ACTIVE"`, `"state":"ACTIVE","tool_calls":[{}]`, 1),
		"not terminal":   strings.ReplaceAll(s, "DONE", "ACTIVE"),
		"partial":        s[:len(s)-20],
		"failed":         strings.Replace(s, "SUCCESS", "ERROR", 1),
		"multiple":       s + s,
		"changed result": strings.Replace(s, "answer", "changed", 1),
		"empty":          "",
	} {
		if _, err := AgyCompletion(strings.NewReader(bad), attempt, "/work"); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}
