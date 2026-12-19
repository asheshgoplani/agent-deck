package session

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func handoffInt(v int) *int { return &v }

func TestHandoffByteBudgetFromTokens_MatchesT3CodeRangeAndByteCap(t *testing.T) {
	if got := HandoffByteBudgetFromTokens(100); got != MinHandoffTokenCap*4 {
		t.Fatalf("low token cap = %d, want %d", got, MinHandoffTokenCap*4)
	}
	if got := HandoffByteBudgetFromTokens(DefaultHandoffTokenCap); got != 64000 {
		t.Fatalf("default token cap = %d, want 64000", got)
	}
	if got := HandoffByteBudgetFromTokens(1_000_000); got != HandoffMaxByteCap {
		t.Fatalf("high token cap = %d, want %d", got, HandoffMaxByteCap)
	}
}

func TestSelectHandoffItems_PrioritizesOriginalRecentActivityAndReferencesOmissions(t *testing.T) {
	items := []handoffItem{
		{ID: "u-original", Kind: handoffUser, Text: "original request: fix the flaky auth test"},
		{ID: "a-mid-1", Kind: handoffAssistant, Text: strings.Repeat("middle assistant detail ", 30)},
		{ID: "u-mid-1", Kind: handoffUser, Text: strings.Repeat("middle user follow-up ", 30)},
		{ID: "a-mid-2", Kind: handoffAssistant, Text: strings.Repeat("middle assistant answer ", 30)},
		{ID: "cmd-1", Kind: handoffCommand, Text: "go test ./internal/auth/", Output: "FAIL\nExit code: 1", ExitCode: handoffInt(1)},
		{ID: "file-1", Kind: handoffFile, Files: []string{"internal/auth/auth.go"}},
		{ID: "u-latest", Kind: handoffUser, Text: "latest request: add the regression test"},
		{ID: "a-latest", Kind: handoffAssistant, Text: "latest answer: ready to add it"},
	}
	selected, summary, coverage := selectHandoffItems(items, 625)
	if summary.Total != len(items) || summary.Omitted == 0 || summary.Selected == 0 || !summary.Truncated {
		t.Fatalf("summary = %+v, want a bounded selection with omissions", summary)
	}
	if summary.Selected+summary.Omitted != summary.Total {
		t.Fatalf("selection accounting = %+v", summary)
	}
	rendered := renderHandoffChosen(selected, coverage)
	for _, want := range []string{
		"latest request: add the regression test",
		"latest answer: ready to add it",
		"original request: fix the flaky auth test",
		"Exit code: 1",
		"internal/auth/auth.go",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("high-priority item %q missing from selection:\n%s", want, rendered)
		}
	}
	if !strings.Contains(coverage, "Omitted item IDs") || len(summary.OmittedItemIDs) == 0 {
		t.Fatalf("omitted items must be referenced by ID:\nsummary=%+v\n%s", summary, rendered)
	}
	// Selected messages are never partially cut.
	if strings.Contains(rendered, "latest answer: ready to ad…") {
		t.Fatalf("selected message was truncated:\n%s", rendered)
	}
}

func TestHandoffCommandOutputIsTailLimited(t *testing.T) {
	item := handoffItem{ID: "cmd", Kind: handoffCommand, Text: "go test ./...", Output: "HEAD\n" + strings.Repeat("x", 4000) + "\nTAIL VERDICT\nExit code: 2"}
	item.normalize(0)
	rendered := item.render()
	if !strings.Contains(rendered, "[truncated]") || !strings.Contains(rendered, "TAIL VERDICT") || !strings.Contains(rendered, "Exit code: 2") {
		t.Fatalf("command output was not tail-limited with verdict preserved:\n%s", rendered)
	}
	if strings.Contains(rendered, "HEAD") || len(rendered) > 2500 {
		t.Fatalf("command output retained its head or exceeded the bound (%d bytes):\n%s", len(rendered), rendered)
	}
}

func TestRenderPortableHandoff_ReservesContinuationPromptUnchanged(t *testing.T) {
	items := []handoffItem{
		{ID: "u1", Kind: handoffUser, Text: "earlier request"},
		{ID: "a1", Kind: handoffAssistant, Text: strings.Repeat("assistant context ", 40)},
	}
	next := "NEXT PROMPT: keep every critical constraint verbatim — " + strings.Repeat("z", 400)
	payload, summary, ok := renderPortableHandoff(items, 700, next)
	if !ok {
		t.Fatal("handoff unexpectedly reported no readable items")
	}
	if len(payload) > 700-len(continuationPromptBlock(next)) && summary.Selected > 0 {
		t.Fatalf("history payload used space reserved for the continuation prompt: payload=%d reserve=%d", len(payload), len(continuationPromptBlock(next)))
	}
	export := &ContextExport{
		Manifest: ContextManifest{Source: ContextSourceIdentity{Tool: "claude", SessionID: "sid"}},
		Payload:  []byte(payload),
		portable: true,
	}
	prompt := string(transferredPrompt(export, "claude", "codex", "/project", "title", "group", next))
	if !strings.Contains(prompt, next) {
		t.Fatalf("continuation prompt was shortened or omitted:\n%s", prompt)
	}
	if !strings.Contains(prompt, "The user's next request is below") {
		t.Fatalf("continuation prompt lacks its framing:\n%s", prompt)
	}
}

func TestExtractClaudeHandoffItems_StructuredActivityWithoutPrivateState(t *testing.T) {
	data := []byte(strings.Join([]string{
		`{"type":"system","message":{"role":"system","content":"system prompt must not transfer"}}`,
		`{"type":"user","uuid":"u1","message":{"role":"user","content":[{"type":"text","text":"Fix the flaky test"},{"type":"image","source":{"data":"attachment-secret"}}]}}`,
		`{"type":"assistant","uuid":"a1","message":{"role":"assistant","content":[{"type":"thinking","thinking":"private reasoning"},{"type":"text","text":"I will run the test."},{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"go test ./internal/auth/"}}]}}`,
		`{"type":"user","uuid":"u2","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","is_error":true,"content":"FAIL\nExit code: 1"}]}}`,
		`{"type":"assistant","uuid":"a2","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_2","name":"Edit","input":{"file_path":"internal/auth/auth.go"}}]}}`,
		`{"type":"user","uuid":"u3","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_2","content":"updated"}]}}`,
		`{"type":"user","uuid":"u4","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"orphan","content":"orphan raw tool state"}]}}`,
		`{"type":"user","uuid":"u5","message":{"role":"user","content":"The test still fails; fix the clock skew."}}`,
	}, "\n"))
	items := extractClaudeHandoffItems(data)
	rendered := renderHandoffChosen(items, "")
	for _, want := range []string{
		"[USER]\nFix the flaky test",
		"[ASSISTANT]\nI will run the test.",
		"[COMMAND]\ngo test ./internal/auth/",
		"Exit code: 1",
		"[FILE CHANGE]\ninternal/auth/auth.go",
		"[USER]\nThe test still fails; fix the clock skew.",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("structured Claude handoff missing %q:\n%s", want, rendered)
		}
	}
	for _, forbidden := range []string{"system prompt", "attachment-secret", "private reasoning", "orphan raw tool state", "updated"} {
		if strings.Contains(rendered, forbidden) {
			t.Fatalf("structured Claude handoff leaked %q:\n%s", forbidden, rendered)
		}
	}
}

func TestExtractCodexHandoffItems_StructuredActivity(t *testing.T) {
	data := []byte(strings.Join([]string{
		`{"type":"session_meta","payload":{"id":"codex-sid","cwd":"/p"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>\n  <cwd>/p</cwd>\n</environment_context>"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Fix the flaky auth test"}]}}`,
		`{"type":"response_item","payload":{"type":"function_call","name":"shell","arguments":"{\"command\":[\"go\",\"test\",\"./internal/auth/\"]}","call_id":"call_1"}}`,
		`{"type":"response_item","payload":{"type":"function_call_output","call_id":"call_1","output":"FAIL\nExit code: 1"}}`,
		`{"type":"response_item","payload":{"type":"custom_tool_call","name":"exec","input":"const r = await tools.exec_command({\"cmd\":\"sed -n 1,20p auth.go\"})","call_id":"call_2"}}`,
		`{"type":"response_item","payload":{"type":"custom_tool_call_output","call_id":"call_2","output":[{"type":"input_text","text":"package auth"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"The root cause was clock skew."}]}}`,
		`{"type":"compacted","payload":{"message":"Summary so far: flaky clock skew"}}`,
	}, "\n"))
	items := extractCodexHandoffItems(data)
	rendered := renderHandoffChosen(items, "")
	for _, want := range []string{
		"Fix the flaky auth test",
		"[COMMAND]\ngo test ./internal/auth/",
		"Exit code: 1",
		"exec_command",
		"The root cause was clock skew.",
		"Summary so far: flaky clock skew",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("structured Codex handoff missing %q:\n%s", want, rendered)
		}
	}
	if strings.Contains(rendered, "environment_context") {
		t.Fatalf("structured Codex handoff leaked injected context:\n%s", rendered)
	}
}

func TestExtractPiHandoffItems_StructuredActivity(t *testing.T) {
	data := []byte(strings.Join([]string{
		`{"type":"message","id":"m1","message":{"role":"user","content":[{"type":"text","text":"Evaluate Hermes"}]}}`,
		`{"type":"message","id":"m2","message":{"role":"assistant","content":[{"type":"thinking","thinking":"private"},{"type":"text","text":"Reading first."},{"type":"toolCall","id":"call_1","name":"read","arguments":{"path":"/repo/README.md"}}]}}`,
		`{"type":"message","id":"m3","message":{"role":"toolResult","toolCallId":"call_1","toolName":"read","content":[{"type":"text","text":"raw read result"}],"isError":false}}`,
		`{"type":"message","id":"m4","message":{"role":"assistant","content":[{"type":"toolCall","id":"call_2","name":"bash","arguments":{"command":"ls notes"}}]}}`,
		`{"type":"message","id":"m5","message":{"role":"toolResult","toolCallId":"call_2","toolName":"bash","content":[{"type":"text","text":"ls: notes: No such file\nExit code: 2"}],"isError":true}}`,
	}, "\n"))
	items := extractPiHandoffItems(data)
	rendered := renderHandoffChosen(items, "")
	for _, want := range []string{
		"[USER]\nEvaluate Hermes",
		"[ASSISTANT]\nReading first.",
		"[COMMAND]\nls notes",
		"Exit code: 2",
		"[TOOL read]",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("structured Pi handoff missing %q:\n%s", want, rendered)
		}
	}
	for _, forbidden := range []string{"private", "raw read result"} {
		if strings.Contains(rendered, forbidden) {
			t.Fatalf("structured Pi handoff leaked %q:\n%s", forbidden, rendered)
		}
	}
}

func writeGeminiSessionFixture(t *testing.T, sessionID, project string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	geminiConfigDirOverride = filepath.Join(home, ".gemini")
	t.Cleanup(func() { geminiConfigDirOverride = "" })
	chats := GetGeminiSessionsDir(project)
	if err := os.MkdirAll(chats, 0o700); err != nil {
		t.Fatal(err)
	}
	short := sessionID
	if len(short) > 8 {
		short = short[:8]
	}
	path := filepath.Join(chats, "session-2026-01-19T12-18-"+short+".json")
	body := `{"sessionId":"` + sessionID + `","messages":[
		{"id":"u1","type":"user","content":"Fix the flaky auth test"},
		{"id":"g1","type":"gemini","content":"I will run the test.","thoughts":[{"description":"private thinking"}],"toolCalls":[{"id":"tc1","name":"run_shell_command","args":{"command":"go test ./internal/auth/"},"status":"error","result":[{"functionResponse":{"response":{"output":"FAIL\nExit code: 1"}}}]}]},
		{"id":"u2","type":"user","content":"Now add a regression test"}
	]}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestExportPortableContext_GeminiStructuredSource(t *testing.T) {
	project := t.TempDir()
	const sid = "196a60d9-6cfb-4069-8443-a78a64cedff5"
	writeGeminiSessionFixture(t, sid, project)
	previousLookPath := lookPathHarness
	lookPathHarness = func(string) (string, error) { return "/bin/true", nil }
	t.Cleanup(func() { lookPathHarness = previousLookPath })
	inst := &Instance{ID: "gem-src", Title: "gem-src", ProjectPath: project, Tool: "gemini", GeminiSessionID: sid}

	export, err := ExportPortableContext(inst, ContextExportOptions{MaxBytes: 4096})
	if err != nil {
		t.Fatalf("ExportPortableContext(Gemini): %v", err)
	}
	payload := string(export.Payload)
	for _, want := range []string{"Fix the flaky auth test", "I will run the test.", "go test ./internal/auth/", "Exit code: 1", "Now add a regression test"} {
		if !strings.Contains(payload, want) {
			t.Fatalf("Gemini handoff missing %q:\n%s", want, payload)
		}
	}
	if strings.Contains(payload, "private thinking") {
		t.Fatalf("Gemini thoughts leaked into handoff:\n%s", payload)
	}
	if export.Manifest.Handoff == nil || export.Manifest.Handoff.Selected == 0 {
		t.Fatalf("Gemini handoff summary missing: %+v", export.Manifest)
	}

	preview := PreviewSwitch(nil, inst, SwitchPreviewTarget{Harness: "claude"})
	if preview.Capability != CapabilityTranscriptTail || preview.Refusal != nil || preview.LaunchPlan == nil {
		t.Fatalf("Gemini→Claude preview = %+v", preview)
	}

	// Wrong native identity must refuse rather than borrowing another chat.
	inst.GeminiSessionID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	if _, err := ExportPortableContext(inst, ContextExportOptions{MaxBytes: 1024}); err == nil {
		t.Fatal("Gemini export accepted a mismatched session identity")
	}
}

func writeOpenCodeSessionFixture(t *testing.T) (storage, sessionID string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	storage = filepath.Join(home, ".local", "share", "opencode", "storage")
	sessionID = "ses_41edf7088ffezWqCkbEE66oiGT"
	files := map[string]string{
		"session/proj/" + sessionID + ".json":  `{"id":"` + sessionID + `","directory":"/project","title":"fix auth"}`,
		"message/" + sessionID + "/msg_a.json": `{"id":"msg_a","role":"user","time":{"created":1769133410652}}`,
		"message/" + sessionID + "/msg_b.json": `{"id":"msg_b","role":"assistant","time":{"created":1769133412000}}`,
		"part/msg_a/prt_1.json":                `{"id":"prt_1","type":"text","text":"Fix the flaky auth test"}`,
		"part/msg_b/prt_1.json":                `{"id":"prt_1","type":"text","text":"I will run the tests."}`,
		"part/msg_b/prt_2.json":                `{"id":"prt_2","type":"tool","tool":"bash","callID":"call-1","state":{"status":"error","input":{"command":"go test ./internal/auth/"},"output":"FAIL\nExit code: 1"}}`,
		"part/msg_b/prt_3.json":                `{"id":"prt_3","type":"tool","tool":"edit","callID":"call-2","state":{"status":"completed","input":{"file_path":"internal/auth/auth.go"}}}`,
		"part/msg_b/prt_4.json":                `{"id":"prt_4","type":"reasoning","text":"private reasoning"}`,
	}
	for rel, body := range files {
		path := filepath.Join(storage, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return storage, sessionID
}

func TestExportPortableContext_OpenCodeStructuredSource(t *testing.T) {
	project := t.TempDir()
	_, sid := writeOpenCodeSessionFixture(t)
	inst := &Instance{ID: "oc-src", Title: "oc-src", ProjectPath: project, Tool: "opencode", OpenCodeSessionID: sid}

	export, err := ExportPortableContext(inst, ContextExportOptions{MaxBytes: 4096})
	if err != nil {
		t.Fatalf("ExportPortableContext(OpenCode): %v", err)
	}
	payload := string(export.Payload)
	for _, want := range []string{"Fix the flaky auth test", "I will run the tests.", "go test ./internal/auth/", "Exit code: 1", "[FILE CHANGE]\ninternal/auth/auth.go"} {
		if !strings.Contains(payload, want) {
			t.Fatalf("OpenCode handoff missing %q:\n%s", want, payload)
		}
	}
	if strings.Contains(payload, "private reasoning") {
		t.Fatalf("OpenCode reasoning leaked into handoff:\n%s", payload)
	}
	if !strings.Contains(payload, "FAIL") {
		t.Fatalf("command outcome was lost:\n%s", payload)
	}
	if export.Manifest.Handoff == nil || export.Manifest.Handoff.Selected == 0 || export.Manifest.Artifact.SourceSHA256 == "" {
		t.Fatalf("OpenCode export manifest = %+v", export.Manifest)
	}

	preview := PreviewSwitch(nil, inst, SwitchPreviewTarget{Harness: "codex"})
	if preview.Capability != CapabilityTranscriptTail || preview.Refusal != nil || preview.LaunchPlan == nil {
		t.Fatalf("OpenCode→Codex preview = %+v", preview)
	}
}

func TestPreviewSwitch_GeminiAndOpenCodeSourcesAreTranscriptTail(t *testing.T) {
	for _, source := range []*Instance{
		{ID: "g", Title: "g", ProjectPath: t.TempDir(), Tool: "gemini", GeminiSessionID: "196a60d9-6cfb-4069-8443-a78a64cedff5"},
		{ID: "o", Title: "o", ProjectPath: t.TempDir(), Tool: "opencode", OpenCodeSessionID: "ses_41edf7088ffezWqCkbEE66oiGT"},
	} {
		preview := PreviewSwitch(nil, source, SwitchPreviewTarget{Harness: "claude"})
		if preview.Capability != CapabilityTranscriptTail {
			t.Errorf("%s → claude capability = %q, want transcript-tail", source.Tool, preview.Capability)
		}
		if preview.Refusal != nil {
			t.Errorf("%s → claude refused: %+v", source.Tool, preview.Refusal)
		}
		if preview.SourceSessionID == "" {
			t.Errorf("%s preview did not expose its exact source session ID", source.Tool)
		}
		// Same-harness and unsupported targets are explicit refusals, never
		// silently treated as portable handoffs.
		same := PreviewSwitch(nil, source, SwitchPreviewTarget{Harness: source.Tool})
		if same.Refusal == nil || same.Capability != CapabilityUnsupported {
			t.Errorf("%s → %s should be refused: %+v", source.Tool, source.Tool, same)
		}
		unsupported := PreviewSwitch(nil, source, SwitchPreviewTarget{Harness: "hermes"})
		if unsupported.Refusal == nil || unsupported.Capability != CapabilityUnsupported {
			t.Errorf("%s → hermes should be refused: %+v", source.Tool, unsupported)
		}
	}
}

func TestExecuteCrossHarnessSwitch_ContinuesWithPrompt(t *testing.T) {
	cfg, source := seededCrossHarnessExecutorSource(t)
	store := &executorFakeStore{targets: map[string]*Instance{}}
	lifecycle := &executorFakeLifecycle{}
	const next = "continue: add the regression test and run it"
	result, err := ExecuteCrossHarnessSwitch(context.Background(), cfg, source, CrossHarnessSwitchOptions{
		Target:   SwitchPreviewTarget{Harness: "codex", Account: "work"},
		Message:  next,
		MaxBytes: DefaultHandoffMaxChars,
	}, CrossHarnessSwitchDependencies{
		Store: store, Lifecycle: lifecycle, Observer: &executorFakeObserver{}, SourceOwnership: executorSourceOwnership(),
	})
	if err != nil {
		t.Fatalf("ExecuteCrossHarnessSwitch: %v", err)
	}
	if !result.TargetReady || lifecycle.plan == nil {
		t.Fatalf("result=%+v lifecycle=%+v", result, lifecycle)
	}
	payload, readErr := os.ReadFile(lifecycle.plan.PayloadPath)
	if readErr != nil {
		t.Fatalf("read staged handoff payload: %v", readErr)
	}
	prompt := string(payload)
	if !strings.Contains(prompt, "seed context") || !strings.Contains(prompt, next) {
		t.Fatalf("target prompt did not carry handoff then continuation:\n%s", prompt)
	}
	if lifecycle.plan.Handoff == nil || lifecycle.plan.Handoff.Selected != 1 {
		t.Fatalf("plan handoff summary = %+v", lifecycle.plan.Handoff)
	}
}
