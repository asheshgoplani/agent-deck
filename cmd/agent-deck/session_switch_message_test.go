package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func TestSessionSwitch_CLIForwardsContinuationMessage(t *testing.T) {
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	env, title := setupSessionSwitchPreviewFixture(t, true)
	const sid = "11111111-2222-3333-4444-555555555555"
	project := filepath.Join(env.home, "project")
	transcriptDir := filepath.Join(env.home, ".claude-personal", "projects", session.ConvertToClaudeDirName(project))
	if err := os.MkdirAll(transcriptDir, 0o700); err != nil {
		t.Fatal(err)
	}
	transcript := strings.Join([]string{
		`{"sessionId":"` + sid + `","type":"user","message":{"role":"user","content":"remember the blue lantern"}}`,
		`{"sessionId":"` + sid + `","type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Noted."},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"go test ./..."}}]}}`,
		`{"sessionId":"` + sid + `","type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","is_error":true,"content":"FAIL\nExit code: 1"}]}}`,
	}, "\n")
	if err := os.WriteFile(filepath.Join(transcriptDir, sid+".jsonl"), []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := session.LoadUserConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Codex.Command = "codex --token private-launcher-argument"
	if err := session.SaveUserConfig(cfg); err != nil {
		t.Fatal(err)
	}
	for _, format := range [][]string{nil, {"--json"}} {
		args := []string{"session", "switch-preview", title, "--to-harness", "codex", "--message", "private-request", "--include-tool-output"}
		out, code := runSessionSwitchPreviewHelper(t, env, append(args, format...)...)
		if code != 0 || !strings.Contains(out, "-C") || strings.Contains(out, "private-launcher-argument") || strings.Contains(out, "private-request") {
			t.Errorf("preview (exit %d): %s", code, out)
		}
	}
	out, code := runSessionSwitchPreviewHelper(t, env, "session", "switch", title, "--to-harness", "codex",
		"--max-bytes", "100", "--message", "continue", "--confirm-context-loss", "--no-start", "--json")
	if code == 0 || !strings.Contains(out, "handoff-unavailable") {
		t.Errorf("missing budget refusal (exit %d): %s", code, out)
	}
	out, code = runSessionSwitchPreviewHelper(t, env,
		"session", "switch", title, "--to-harness", "codex", "--confirm-context-loss",
		"--no-start", "--message", "NEXT: add the regression test", "--json",
	)
	if code != 0 {
		t.Fatalf("session switch --message failed (exit %d):\n%s", code, out)
	}
	var payload struct {
		OperationID   string                          `json:"operation_id"`
		Status        string                          `json:"status"`
		Pending       bool                            `json:"pending"`
		TargetID      string                          `json:"target_id"`
		Handoff       *session.PortableHandoffSummary `json:"handoff"`
		TargetCreated bool                            `json:"target_created"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("parse switch JSON: %v\n%s", err, out)
	}
	if !payload.TargetCreated || payload.TargetID == "" || !payload.Pending || payload.Status != "pending" {
		t.Fatalf("switch --no-start receipt = %+v\n%s", payload, out)
	}
	if payload.Handoff == nil || payload.Handoff.Selected != 3 || payload.Handoff.Omitted != 0 {
		t.Fatalf("handoff summary did not carry all three structured items: %+v", payload.Handoff)
	}
	path := filepath.Join(env.xdgData, "agent-deck", "runtime", "cross-harness-handoff-staging", payload.OperationID, "portable-context.txt")
	staged, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	_, continuation, found := strings.Cut(string(staged), "\n--- END TRANSFERRED CONTEXT ")
	if !found || !strings.HasSuffix(continuation, "\nUser message:\nNEXT: add the regression test") {
		t.Fatalf("wrong staged continuation: %q", continuation)
	}
}
