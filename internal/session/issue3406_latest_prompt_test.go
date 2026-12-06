package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Issue #3406: the latest-prompt preview (web MenuSession.latestPrompt,
// command center prompt) went stale for hook-driven sessions. Three causes:
// the hook fast path returned before the metadata sync, the transcript tail
// read only looked at the last 32 KB, and any role:user text counted as a
// prompt.

const issue3406ClaudeSessionID = "3406aaaa-0000-4000-8000-000000000001"

func issue3406UserLine(t *testing.T, text string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"type":    "user",
		"message": map[string]any{"role": "user", "content": text},
	})
	if err != nil {
		t.Fatalf("marshal user line: %v", err)
	}
	return string(raw) + "\n"
}

func issue3406Record(t *testing.T, rec map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal record: %v", err)
	}
	return string(raw) + "\n"
}

// issue3406ToolResultLine is a user record that only echoes a tool's output,
// padded to roughly size bytes.
func issue3406ToolResultLine(t *testing.T, size int) string {
	t.Helper()
	return issue3406Record(t, map[string]any{
		"type": "user",
		"message": map[string]any{
			"role": "user",
			"content": []map[string]any{{
				"type":        "tool_result",
				"tool_use_id": "toolu_1",
				"content":     strings.Repeat("x", size),
			}},
		},
	})
}

func issue3406AssistantLine(t *testing.T, text string) string {
	t.Helper()
	return issue3406Record(t, map[string]any{
		"type": "assistant",
		"message": map[string]any{
			"role":    "assistant",
			"content": []map[string]any{{"type": "text", "text": text}},
		},
	})
}

func issue3406Append(t *testing.T, path, data string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	if _, err := f.WriteString(data); err != nil {
		t.Fatalf("append %s: %v", path, err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close %s: %v", path, err)
	}
}

func issue3406WriteHook(t *testing.T, instID, status, event, sessionID string) {
	t.Helper()
	hooksDir := GetHooksDir()
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		t.Fatalf("mkdir hooks: %v", err)
	}
	raw, _ := json.Marshal(map[string]any{
		"status":     status,
		"session_id": sessionID,
		"event":      event,
		"ts":         time.Now().Unix(),
	})
	if err := os.WriteFile(filepath.Join(hooksDir, instID+".json"), raw, 0o600); err != nil {
		t.Fatalf("write hook file: %v", err)
	}
}

func startIssue3406PaneInstance(t *testing.T, name, tool string) *Instance {
	t.Helper()
	inst := NewInstanceWithTool(name, t.TempDir(), "shell")
	inst.Command = "sleep 30"
	if err := inst.Start(); err != nil {
		t.Fatalf("Start() failed: %v", err)
	}
	t.Cleanup(func() { _ = inst.Kill() })
	inst.mu.Lock()
	inst.lastStartTime = time.Now().Add(-10 * time.Second)
	inst.Tool = tool
	inst.mu.Unlock()
	return inst
}

// issue3406ForceStatus runs one status pass with the metadata rate limit
// cleared, so each call is a fresh sync opportunity.
func issue3406ForceStatus(t *testing.T, inst *Instance) {
	t.Helper()
	inst.mu.Lock()
	inst.lastSessionMetaSync = time.Time{}
	inst.mu.Unlock()
	if err := inst.UpdateStatus(); err != nil {
		t.Fatalf("UpdateStatus: %v", err)
	}
}

func TestIssue3406_ClaudeHookFastPathRefreshesLatestPrompt(t *testing.T) {
	skipIfNoTmuxBinary(t)

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AGENT_DECK_HOME", "")
	claudeDir := filepath.Join(home, "claude-config")
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)

	inst := startIssue3406PaneInstance(t, "test-claude-prompt-3406", "claude")

	projectDir := filepath.Join(claudeDir, "projects", ConvertToClaudeDirName(inst.ProjectPath))
	if err := os.MkdirAll(projectDir, 0o700); err != nil {
		t.Fatalf("mkdir project dir: %v", err)
	}
	transcript := filepath.Join(projectDir, issue3406ClaudeSessionID+".jsonl")
	issue3406Append(t, transcript, issue3406UserLine(t, "first prompt")+issue3406AssistantLine(t, "done"))

	// The value stored before hooks took over.
	inst.mu.Lock()
	inst.ClaudeSessionID = issue3406ClaudeSessionID
	inst.LatestPrompt = "first prompt"
	inst.mu.Unlock()

	issue3406Append(t, transcript, issue3406UserLine(t, "second prompt"))
	issue3406WriteHook(t, inst.ID, "running", "UserPromptSubmit", issue3406ClaudeSessionID)
	RefreshInstancesForCLIStatus([]*Instance{inst})
	issue3406ForceStatus(t, inst)

	if got := inst.GetStatusThreadSafe(); got != StatusRunning {
		t.Fatalf("Status = %q, want running (hook fast path)", got)
	}
	inst.mu.RLock()
	got := inst.LatestPrompt
	inst.mu.RUnlock()
	if got != "second prompt" {
		t.Fatalf("LatestPrompt = %q, want %q (hook fast path skipped the prompt refresh)", got, "second prompt")
	}

	// A third prompt followed by tool output larger than the old 32 KB tail
	// window, still under fresh hooks.
	issue3406Append(t, transcript, issue3406UserLine(t, "third prompt")+
		issue3406ToolResultLine(t, 40*1024)+issue3406ToolResultLine(t, 40*1024))
	issue3406WriteHook(t, inst.ID, "running", "PostToolUse", issue3406ClaudeSessionID)
	inst.UpdateHookStatus(&HookStatus{Status: "running", Event: "PostToolUse", SessionID: issue3406ClaudeSessionID, UpdatedAt: time.Now()})
	issue3406ForceStatus(t, inst)

	inst.mu.RLock()
	got = inst.LatestPrompt
	inst.mu.RUnlock()
	if got != "third prompt" {
		t.Fatalf("LatestPrompt = %q, want %q", got, "third prompt")
	}
}

func TestIssue3406_GeminiHookFastPathRefreshesLatestPrompt(t *testing.T) {
	skipIfNoTmuxBinary(t)

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AGENT_DECK_HOME", "")

	inst := startIssue3406PaneInstance(t, "test-gemini-prompt-3406", "gemini")
	const geminiID = "3406bbbb-0000-4000-8000-000000000002"

	chats := GetGeminiSessionsDir(inst.ProjectPath)
	if chats == "" {
		t.Fatal("GetGeminiSessionsDir returned empty")
	}
	if err := os.MkdirAll(chats, 0o700); err != nil {
		t.Fatalf("mkdir chats: %v", err)
	}
	file := filepath.Join(chats, "session-2026-12-06T10-00-"+geminiID[:8]+".json")
	writeSession := func(prompts ...string) {
		t.Helper()
		msgs := []map[string]any{}
		for _, p := range prompts {
			msgs = append(msgs, map[string]any{"type": "user", "content": p}, map[string]any{"type": "gemini", "content": "ok"})
		}
		raw, _ := json.Marshal(map[string]any{
			"sessionId":   geminiID,
			"startTime":   "2026-12-06T10:00:00Z",
			"lastUpdated": time.Now().UTC().Format(time.RFC3339),
			"messages":    msgs,
		})
		if err := os.WriteFile(file, raw, 0o600); err != nil {
			t.Fatalf("write gemini session: %v", err)
		}
	}
	writeSession("first gemini prompt", "second gemini prompt")

	inst.mu.Lock()
	inst.GeminiSessionID = geminiID
	inst.LatestPrompt = "first gemini prompt"
	inst.mu.Unlock()

	issue3406WriteHook(t, inst.ID, "running", "BeforeAgent", geminiID)
	RefreshInstancesForCLIStatus([]*Instance{inst})
	issue3406ForceStatus(t, inst)

	if got := inst.GetStatusThreadSafe(); got != StatusRunning {
		t.Fatalf("Status = %q, want running (hook fast path)", got)
	}
	inst.mu.RLock()
	got := inst.LatestPrompt
	inst.mu.RUnlock()
	if got != "second gemini prompt" {
		t.Fatalf("LatestPrompt = %q, want %q (hook fast path skipped the Gemini prompt refresh)", got, "second gemini prompt")
	}
}

func TestIssue3406_ReadJSONLTail_PromptBeforeLargeOutput(t *testing.T) {
	cases := []struct {
		name    string
		content func(t *testing.T) string
	}{
		{
			name: "many tool results past 32KB",
			content: func(t *testing.T) string {
				s := issue3406UserLine(t, "old prompt") + issue3406UserLine(t, "the real prompt")
				for n := 0; n < 10; n++ {
					s += issue3406ToolResultLine(t, 10*1024)
				}
				return s
			},
		},
		{
			name: "one tool result line over 1MB",
			content: func(t *testing.T) string {
				return issue3406UserLine(t, "old prompt") + issue3406UserLine(t, "the real prompt") +
					issue3406ToolResultLine(t, 1536*1024) + issue3406AssistantLine(t, "summary")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "s.jsonl")
			issue3406Append(t, path, tc.content(t))
			inst := &Instance{}
			if got := inst.readJSONLTail(path); got != "the real prompt" {
				t.Fatalf("readJSONLTail = %q, want %q", got, "the real prompt")
			}
		})
	}
}

func TestIssue3406_ReadJSONLTail_NewPromptThenLargeOutput(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	issue3406Append(t, path, issue3406UserLine(t, "first prompt")+issue3406AssistantLine(t, "ok"))
	inst := &Instance{}
	if got := inst.readJSONLTail(path); got != "first prompt" {
		t.Fatalf("readJSONLTail = %q, want %q", got, "first prompt")
	}

	// The prompt and its tool output land between two reads.
	s := issue3406UserLine(t, "second prompt")
	for n := 0; n < 8; n++ {
		s += issue3406ToolResultLine(t, 16*1024)
	}
	issue3406Append(t, path, s)
	if got := inst.readJSONLTail(path); got != "second prompt" {
		t.Fatalf("readJSONLTail = %q, want %q", got, "second prompt")
	}

	// A record still being written (no trailing newline) is picked up once
	// it completes.
	partial := issue3406UserLine(t, "third prompt")
	issue3406Append(t, path, partial[:len(partial)/2])
	if got := inst.readJSONLTail(path); got != "second prompt" {
		t.Fatalf("readJSONLTail with partial line = %q, want %q", got, "second prompt")
	}
	issue3406Append(t, path, partial[len(partial)/2:])
	if got := inst.readJSONLTail(path); got != "third prompt" {
		t.Fatalf("readJSONLTail after completed line = %q, want %q", got, "third prompt")
	}
}

func TestIssue3406_ParseClaudeLatestUserPrompt_SkipsInjectedUserRecords(t *testing.T) {
	prompt := issue3406UserLine(t, "fix the login bug")
	injected := []struct {
		name string
		line string
	}{
		{"isMeta", issue3406Record(t, map[string]any{
			"type": "user", "isMeta": true,
			"message": map[string]any{"role": "user", "content": "Caveat: the messages below were generated by the user"},
		})},
		{"system reminder", issue3406UserLine(t, "<system-reminder>\nfile changed\n</system-reminder>")},
		{"task notification", issue3406UserLine(t, "<task-notification>\n<task-id>a1</task-id>\n</task-notification>")},
		{"task notification origin", issue3406Record(t, map[string]any{
			"type": "user", "turnOrigin": "task_notification",
			"message": map[string]any{"role": "user", "content": "background agent finished"},
		})},
		{"compact summary", issue3406Record(t, map[string]any{
			"type": "user", "isCompactSummary": true,
			"message": map[string]any{"role": "user", "content": "This session is being continued from a previous conversation"},
		})},
		{"local command output", issue3406UserLine(t, "<local-command-stdout>ok</local-command-stdout>")},
		{"sidechain", issue3406Record(t, map[string]any{
			"type": "user", "isSidechain": true,
			"message": map[string]any{"role": "user", "content": "subagent instructions"},
		})},
		{"tool result", issue3406ToolResultLine(t, 64)},
		{"reminder block only", issue3406Record(t, map[string]any{
			"type": "user",
			"message": map[string]any{"role": "user", "content": []map[string]any{
				{"type": "text", "text": "<system-reminder>todo list empty</system-reminder>"},
			}},
		})},
	}
	for _, tc := range injected {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseClaudeLatestUserPrompt([]byte(prompt + tc.line))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if got != "fix the login bug" {
				t.Fatalf("latest prompt = %q, want %q", got, "fix the login bug")
			}
		})
	}

	t.Run("reminder block beside the prompt", func(t *testing.T) {
		line := issue3406Record(t, map[string]any{
			"type": "user",
			"message": map[string]any{"role": "user", "content": []map[string]any{
				{"type": "text", "text": "<system-reminder>ide selection</system-reminder>"},
				{"type": "text", "text": "rename the handler"},
			}},
		})
		got, err := parseClaudeLatestUserPrompt([]byte(prompt + line))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		if got != "rename the handler" {
			t.Fatalf("latest prompt = %q, want %q", got, "rename the handler")
		}
	})
}
