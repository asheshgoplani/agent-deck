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

// issue3406ScanCap mirrors claudePromptScanCap, the bound on the first read
// of a transcript. It is a copy so this file also builds on the base commit
// and the fail-first tests run there.
const issue3406ScanCap int64 = 16 << 20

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

// issue3406ToolResultOfLen is a tool-result line exactly n bytes long,
// newline included.
func issue3406ToolResultOfLen(t *testing.T, n int) string {
	t.Helper()
	overhead := len(issue3406ToolResultLine(t, 0))
	if n < overhead {
		t.Fatalf("tool result line of %d bytes is under the %d-byte overhead", n, overhead)
	}
	line := issue3406ToolResultLine(t, n-overhead)
	if len(line) != n {
		t.Fatalf("tool result line is %d bytes, want %d", len(line), n)
	}
	return line
}

// Review of #3445: a prompt followed by more than issue3406ScanCap bytes
// of tool output between two reads must not be skipped, and must stay found
// on later reads.
func TestIssue3406_ReadJSONLTail_PromptBeforeAppendOverScanCap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	issue3406Append(t, path, issue3406UserLine(t, "first prompt")+issue3406AssistantLine(t, "ok"))
	inst := &Instance{}
	if got := inst.readJSONLTail(path); got != "first prompt" {
		t.Fatalf("readJSONLTail = %q, want %q", got, "first prompt")
	}

	// One 4 MB line, appended repeatedly between the two reads.
	chunk := issue3406ToolResultLine(t, 4<<20)
	issue3406Append(t, path, issue3406UserLine(t, "second prompt"))
	var appended int64
	for appended <= issue3406ScanCap {
		issue3406Append(t, path, chunk)
		appended += int64(len(chunk))
	}
	if got := inst.readJSONLTail(path); got != "second prompt" {
		t.Fatalf("readJSONLTail after a %d-byte append = %q, want %q", appended, got, "second prompt")
	}

	issue3406Append(t, path, issue3406AssistantLine(t, "done"))
	if got := inst.readJSONLTail(path); got != "second prompt" {
		t.Fatalf("readJSONLTail on the next read = %q, want %q", got, "second prompt")
	}
}

// Review of #3445: a transcript replaced or rewritten at the same path with
// the same size must not keep returning the old prompt.
func TestIssue3406_ReadJSONLTail_SameSizeRewrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.jsonl")
	content := func(prompt string) string {
		return issue3406UserLine(t, prompt) + issue3406AssistantLine(t, "ok")
	}

	t.Run("atomic replace", func(t *testing.T) {
		issue3406Append(t, path, content("alpha prompt"))
		inst := &Instance{}
		if got := inst.readJSONLTail(path); got != "alpha prompt" {
			t.Fatalf("readJSONLTail = %q, want %q", got, "alpha prompt")
		}
		tmp := filepath.Join(dir, "s.jsonl.tmp")
		issue3406Append(t, tmp, content("bravo prompt"))
		// os.Rename replaces an existing file on every platform ("If newpath
		// already exists and is not a directory, Rename replaces it"); on
		// Windows it is MoveFileEx with MOVEFILE_REPLACE_EXISTING. readJSONLTail
		// closed the file before returning, so nothing holds it open here.
		if err := os.Rename(tmp, path); err != nil {
			t.Fatalf("rename: %v", err)
		}
		if got := inst.readJSONLTail(path); got != "bravo prompt" {
			t.Fatalf("readJSONLTail after same-size replace = %q, want %q", got, "bravo prompt")
		}
	})

	t.Run("rewrite in place", func(t *testing.T) {
		if err := os.WriteFile(path, []byte(content("delta prompt")), 0o600); err != nil {
			t.Fatalf("write: %v", err)
		}
		inst := &Instance{}
		if got := inst.readJSONLTail(path); got != "delta prompt" {
			t.Fatalf("readJSONLTail = %q, want %q", got, "delta prompt")
		}
		// Truncate and regrow to the same size between two reads.
		if err := os.WriteFile(path, []byte(content("gamma prompt")), 0o600); err != nil {
			t.Fatalf("rewrite: %v", err)
		}
		later := time.Now().Add(2 * time.Second)
		if err := os.Chtimes(path, later, later); err != nil {
			t.Fatalf("chtimes: %v", err)
		}
		if got := inst.readJSONLTail(path); got != "gamma prompt" {
			t.Fatalf("readJSONLTail after same-size rewrite = %q, want %q", got, "gamma prompt")
		}
	})
}

// Review of #3445: on the first read, a complete prompt line that starts
// exactly where the capped backward search window starts is still read.
func TestIssue3406_ReadJSONLTail_PromptAtScanCapBoundary(t *testing.T) {
	prompt := issue3406UserLine(t, "boundary prompt")
	s := issue3406UserLine(t, "older prompt") + issue3406AssistantLine(t, "ok") + prompt +
		issue3406ToolResultOfLen(t, int(issue3406ScanCap)-len(prompt))
	path := filepath.Join(t.TempDir(), "s.jsonl")
	issue3406Append(t, path, s)
	inst := &Instance{}
	if got := inst.readJSONLTail(path); got != "boundary prompt" {
		t.Fatalf("readJSONLTail = %q, want %q", got, "boundary prompt")
	}
}

// Review of #3445: a prompt before a single line longer than
// issue3406ScanCap is found, on both the first and an incremental read.
func TestIssue3406_ReadJSONLTail_PromptBeforeLineOverScanCap(t *testing.T) {
	huge := issue3406ToolResultLine(t, int(issue3406ScanCap)+(1<<20))

	t.Run("incremental", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "s.jsonl")
		issue3406Append(t, path, issue3406UserLine(t, "first prompt"))
		inst := &Instance{}
		if got := inst.readJSONLTail(path); got != "first prompt" {
			t.Fatalf("readJSONLTail = %q, want %q", got, "first prompt")
		}
		issue3406Append(t, path, issue3406UserLine(t, "second prompt")+huge+issue3406AssistantLine(t, "ok"))
		if got := inst.readJSONLTail(path); got != "second prompt" {
			t.Fatalf("readJSONLTail = %q, want %q", got, "second prompt")
		}
	})

	t.Run("first read stays capped", func(t *testing.T) {
		// The first read searches only the last issue3406ScanCap bytes,
		// so a prompt before a longer line is not found then (documented
		// bound), and a later prompt is.
		path := filepath.Join(t.TempDir(), "s.jsonl")
		issue3406Append(t, path, issue3406UserLine(t, "buried prompt")+huge)
		inst := &Instance{}
		if got := inst.readJSONLTail(path); got != "" {
			t.Fatalf("readJSONLTail = %q, want empty", got)
		}
		issue3406Append(t, path, issue3406UserLine(t, "next prompt"))
		if got := inst.readJSONLTail(path); got != "next prompt" {
			t.Fatalf("readJSONLTail = %q, want %q", got, "next prompt")
		}
	})
}

// Review round 2 of #3445: a prompt followed by an unfinished line that
// spans several read chunks is found, and the unfinished line is read once
// it completes (the saved offset is the start of that line, not a point
// inside it).
func TestIssue3406_ReadJSONLTail_PromptBeforeUnfinishedLargeLine(t *testing.T) {
	t.Run("unfinished tool result", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "s.jsonl")
		issue3406Append(t, path, issue3406UserLine(t, "first prompt")+issue3406AssistantLine(t, "ok"))
		inst := &Instance{}
		if got := inst.readJSONLTail(path); got != "first prompt" {
			t.Fatalf("readJSONLTail = %q, want %q", got, "first prompt")
		}
		big := issue3406ToolResultLine(t, 3<<20)
		half := len(big) / 2
		issue3406Append(t, path, issue3406UserLine(t, "second prompt")+big[:half])
		if got := inst.readJSONLTail(path); got != "second prompt" {
			t.Fatalf("readJSONLTail with unfinished line = %q, want %q", got, "second prompt")
		}
		issue3406Append(t, path, big[half:]+issue3406UserLine(t, "third prompt"))
		if got := inst.readJSONLTail(path); got != "third prompt" {
			t.Fatalf("readJSONLTail after completion = %q, want %q", got, "third prompt")
		}
	})

	t.Run("unfinished long prompt", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "s.jsonl")
		issue3406Append(t, path, issue3406UserLine(t, "first prompt"))
		inst := &Instance{}
		if got := inst.readJSONLTail(path); got != "first prompt" {
			t.Fatalf("readJSONLTail = %q, want %q", got, "first prompt")
		}
		longText := "pasted " + strings.Repeat("z", 1<<20)
		long := issue3406UserLine(t, longText)
		cut := len(long) - 100
		issue3406Append(t, path, issue3406UserLine(t, "second prompt")+long[:cut])
		if got := inst.readJSONLTail(path); got != "second prompt" {
			t.Fatalf("readJSONLTail with unfinished prompt = %q, want %q", got, "second prompt")
		}
		issue3406Append(t, path, long[cut:])
		if got := inst.readJSONLTail(path); got != longText {
			t.Fatalf("readJSONLTail after completion = %.40q..., want the long prompt", got)
		}
	})
}

// Review round 2 of #3445: when the first read's capped window holds no
// newline (one unfinished line longer than issue3406ScanCap), the saved
// offset is inside that line. The next read must drop the fragment there
// instead of parsing it as a record.
func TestIssue3406_ReadJSONLTail_FirstReadInsideHugeLine(t *testing.T) {
	phantom := `{"type":"user","message":{"role":"user","content":"phantom`
	phantomEnd := `"}}`
	fragment := phantom + strings.Repeat("y", int(issue3406ScanCap)-len(phantom)-len(phantomEnd)) + phantomEnd
	if int64(len(fragment)) != issue3406ScanCap {
		t.Fatalf("fragment is %d bytes, want %d", len(fragment), issue3406ScanCap)
	}
	path := filepath.Join(t.TempDir(), "s.jsonl")
	// A malformed record whose last issue3406ScanCap bytes alone would
	// decode as a user prompt.
	issue3406Append(t, path, issue3406UserLine(t, "buried prompt")+"garbage "+fragment)
	inst := &Instance{}
	if got := inst.readJSONLTail(path); got != "" {
		t.Fatalf("readJSONLTail = %q, want empty", got)
	}
	issue3406Append(t, path, "\n")
	if got := inst.readJSONLTail(path); strings.HasPrefix(got, "phantom") {
		t.Fatalf("readJSONLTail parsed a line fragment as a prompt: %.40q...", got)
	}
	issue3406Append(t, path, issue3406UserLine(t, "next prompt"))
	if got := inst.readJSONLTail(path); got != "next prompt" {
		t.Fatalf("readJSONLTail = %q, want %q", got, "next prompt")
	}
}

// Review round 2 of #3445: a same-size rewrite in place that keeps the old
// modification time (coarse mtime granularity) is still detected.
func TestIssue3406_ReadJSONLTail_SameSizeRewriteSameMtime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	content := func(prompt, id string) string {
		return issue3406UserLine(t, prompt) + issue3406Record(t, map[string]any{
			"type": "assistant", "uuid": id,
			"message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "ok"}}},
		})
	}
	if err := os.WriteFile(path, []byte(content("delta prompt", "uuid-aaaa")), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	inst := &Instance{}
	if got := inst.readJSONLTail(path); got != "delta prompt" {
		t.Fatalf("readJSONLTail = %q, want %q", got, "delta prompt")
	}
	if err := os.WriteFile(path, []byte(content("gamma prompt", "uuid-bbbb")), 0o600); err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	if got := inst.readJSONLTail(path); got != "gamma prompt" {
		t.Fatalf("readJSONLTail after same-size, same-mtime rewrite = %q, want %q", got, "gamma prompt")
	}
}

// Review round 2 of #3445: an injected block at the start of a string
// content prompt is removed and the operator's text after it is kept.
func TestIssue3406_ParseClaudeLatestUserPrompt_StringWithInjectedPrefix(t *testing.T) {
	cases := []struct {
		name, content, want string
	}{
		{"reminder then prompt", "<system-reminder>\nide selection\n</system-reminder>\nrename the handler", "rename the handler"},
		{"two reminders then prompt", "<system-reminder>a</system-reminder><system-reminder>b</system-reminder> add tests", "add tests"},
		{"local command output then prompt", "<local-command-stdout>ok</local-command-stdout>\nnow deploy", "now deploy"},
		{"reminder only", "<system-reminder>todo</system-reminder>", "fix the login bug"},
		{"unclosed reminder", "<system-reminder>todo list", "fix the login bug"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data := issue3406UserLine(t, "fix the login bug") + issue3406UserLine(t, tc.content)
			got, err := parseClaudeLatestUserPrompt([]byte(data))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if got != tc.want {
				t.Fatalf("latest prompt = %q, want %q", got, tc.want)
			}
		})
	}
}

// Review round 3 of #3445: a read that ends inside an unfinished last record
// leaves it for later, and an append that only completes it (no record after
// it) is read: the next search starts at the start of that record.
func TestIssue3406_ReadJSONLTail_AppendCompletesUnfinishedLastRecord(t *testing.T) {
	prompt := issue3406UserLine(t, "second prompt")
	for _, before := range []struct{ name, data, want string }{
		{"after a complete prompt", issue3406UserLine(t, "first prompt"), "first prompt"},
		{"as the only record", "", ""},
	} {
		t.Run(before.name, func(t *testing.T) {
			// Every cut point in the record, the newline included.
			for cut := 1; cut < len(prompt); cut++ {
				path := filepath.Join(t.TempDir(), "s.jsonl")
				issue3406Append(t, path, before.data+prompt[:cut])
				inst := &Instance{}
				if got := inst.readJSONLTail(path); got != before.want {
					t.Fatalf("cut %d: readJSONLTail with unfinished record = %q, want %q", cut, got, before.want)
				}
				issue3406Append(t, path, prompt[cut:])
				if got := inst.readJSONLTail(path); got != "second prompt" {
					t.Fatalf("cut %d: readJSONLTail after completion = %q, want %q", cut, got, "second prompt")
				}
				if got := inst.readJSONLTail(path); got != "second prompt" {
					t.Fatalf("cut %d: readJSONLTail on the next read = %q, want %q", cut, got, "second prompt")
				}
			}
		})
	}
}

// Review round 3 of #3445: a rewrite that changes the latest prompt but keeps
// the last record (the bytes before the searched offset) is detected, whether
// it keeps the size and modification time or grows the file.
func TestIssue3406_ReadJSONLTail_RewriteKeepingLastRecord(t *testing.T) {
	last := issue3406Record(t, map[string]any{
		"type": "assistant", "uuid": "uuid-3406-last-record-kept-by-the-rewrite",
		"message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "ok"}}},
	})
	old := time.Now().Add(-time.Hour).Truncate(time.Second)

	t.Run("same size and mtime", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "s.jsonl")
		if err := os.WriteFile(path, []byte(issue3406UserLine(t, "alpha prompt")+last), 0o600); err != nil {
			t.Fatalf("write: %v", err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatalf("chtimes: %v", err)
		}
		inst := &Instance{}
		if got := inst.readJSONLTail(path); got != "alpha prompt" {
			t.Fatalf("readJSONLTail = %q, want %q", got, "alpha prompt")
		}
		if err := os.WriteFile(path, []byte(issue3406UserLine(t, "bravo prompt")+last), 0o600); err != nil {
			t.Fatalf("rewrite: %v", err)
		}
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatalf("chtimes: %v", err)
		}
		if got := inst.readJSONLTail(path); got != "bravo prompt" {
			t.Fatalf("readJSONLTail after rewrite = %q, want %q", got, "bravo prompt")
		}
	})

	t.Run("grown", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "s.jsonl")
		issue3406Append(t, path, issue3406UserLine(t, "alpha prompt")+last)
		inst := &Instance{}
		if got := inst.readJSONLTail(path); got != "alpha prompt" {
			t.Fatalf("readJSONLTail = %q, want %q", got, "alpha prompt")
		}
		data := issue3406UserLine(t, "bravo prompt") + last + issue3406AssistantLine(t, "more")
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatalf("rewrite: %v", err)
		}
		if got := inst.readJSONLTail(path); got != "bravo prompt" {
			t.Fatalf("readJSONLTail after growing rewrite = %q, want %q", got, "bravo prompt")
		}
	})
}

// Review round 3 of #3445: injected blocks are removed wherever they sit in
// string content, not only at its start. Operator text naming a tag without
// closing it is kept.
func TestIssue3406_ParseClaudeLatestUserPrompt_InjectedAfterText(t *testing.T) {
	cases := []struct {
		name, content, want string
	}{
		{"prompt then reminder", "rename the handler\n<system-reminder>\nide selection\n</system-reminder>", "rename the handler"},
		{"reminder between text", "add tests <system-reminder>todo</system-reminder> for the parser", "add tests for the parser"},
		{"prompt then local command output", "now deploy <local-command-stdout>ok</local-command-stdout>", "now deploy"},
		{"unclosed tag after text", "explain the <system-reminder> tag", "explain the <system-reminder> tag"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data := issue3406UserLine(t, "fix the login bug") + issue3406UserLine(t, tc.content)
			got, err := parseClaudeLatestUserPrompt([]byte(data))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if got != tc.want {
				t.Fatalf("latest prompt = %q, want %q", got, tc.want)
			}
		})
	}
}
