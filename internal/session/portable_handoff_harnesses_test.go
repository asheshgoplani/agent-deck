package session

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	_ "modernc.org/sqlite"
)

func stubTargetLookPath(t *testing.T) {
	t.Helper()
	prev := lookPathHarness
	lookPathHarness = func(string) (string, error) { return "/bin/true", nil }
	t.Cleanup(func() { lookPathHarness = prev })
}

func TestAllBuiltinHarnessesHaveSwitchPathsAndFreshTargetPlans(t *testing.T) {
	withTempAgentDeckHome(t, "[deepseek]\nprofile = \"tui\"\n")
	harnesses := []string{
		"antigravity", "claude", "codex", "gemini", "opencode",
		"pi", "omp", "copilot", "crush", "muse", "cursor",
		"hermes", "deepseek", "devin", "kimi",
	}
	for _, source := range harnesses {
		for _, target := range harnesses {
			got := determineCapability(source, target)
			want := CapabilityTranscriptTail
			if (source == "claude" && target == "claude") || (source == "codex" && target == "codex") {
				want = CapabilityNativeResume
			}
			if got != want {
				t.Errorf("determineCapability(%q -> %q) = %q, want %q", source, target, got, want)
			}
		}
	}
	paneTargets := map[string]bool{
		"antigravity": true, "opencode": true, "omp": true, "hermes": true, "kimi": true,
		"copilot": true, "crush": true, "muse": true, "cursor": true, "devin": true, "deepseek": true,
	}
	for _, target := range harnesses {
		for _, source := range harnesses {
			plan, err := BuildFreshTargetLaunchPlan(syntheticTransferExport(source), FreshTargetLaunchOptions{TargetHarness: target})
			if err != nil {
				t.Errorf("BuildFreshTargetLaunchPlan(%q -> %q): %v", source, target, err)
				continue
			}
			if plan.Target.Tool != target || plan.Target.InstanceID == plan.Source.InstanceID || plan.NativeCommand == "" || strings.ContainsAny(plan.NativeCommand, " \t\n") {
				t.Errorf("plan %q -> %q target/command = %+v / %q", source, target, plan.Target, plan.NativeCommand)
			}
			if paneTargets[target] {
				if plan.PromptDelivery != handoffPromptPane {
					t.Errorf("plan %q -> %q prompt delivery = %q, want pane", source, target, plan.PromptDelivery)
				}
			} else if plan.PromptDelivery != "" {
				t.Errorf("plan %q -> %q prompt delivery = %q, want positional argument", source, target, plan.PromptDelivery)
			}
			switch target {
			case "deepseek":
				if !strings.Contains(strings.Join(plan.NativeArgs, " "), "--profile tui") {
					t.Errorf("deepseek plan native args = %v, want --profile tui", plan.NativeArgs)
				}
			case "omp", "pi":
				if plan.SessionDir == "" {
					t.Errorf("%s plan has no instance-scoped session dir", target)
				}
			}
		}
	}
}

func writeSQLiteTestDB(t *testing.T, path string, statements ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, statement := range statements {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("fixture SQL %q: %v", statement, err)
		}
	}
}

func protoTestField(field uint64, value []byte) []byte {
	var out []byte
	key := (field << 3) | 2
	for key >= 0x80 {
		out = append(out, byte(key)|0x80)
		key >>= 7
	}
	out = append(out, byte(key))
	length := uint64(len(value))
	for length >= 0x80 {
		out = append(out, byte(length)|0x80)
		length >>= 7
	}
	out = append(out, byte(length))
	return append(out, value...)
}

func exportFixture(t *testing.T, inst *Instance, opts ContextExportOptions) *ContextExport {
	t.Helper()
	if opts.MaxBytes == 0 {
		opts.MaxBytes = 4096
	}
	export, err := ExportPortableContext(inst, opts)
	if err != nil {
		t.Fatalf("ExportPortableContext(%s): %v", inst.Tool, err)
	}
	if export.Manifest.Handoff == nil || export.Manifest.Handoff.Selected == 0 {
		t.Fatalf("%s manifest = %+v", inst.Tool, export.Manifest)
	}
	return export
}

func TestExportPortableContext_OMPAndHermesAndLegacyHermes(t *testing.T) {
	t.Run("omp", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		inst := &Instance{ID: "omp-src", Title: "omp", ProjectPath: t.TempDir(), Tool: "omp"}
		dir := filepath.Join(home, ".omp", "agent-deck", inst.ID)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		data := strings.Join([]string{
			`{"type":"session","version":3,"id":"omp-sess-1","cwd":"/p"}`,
			`{"type":"message","id":"u1","message":{"role":"user","content":[{"type":"text","text":"Fix OMP"}]}}`,
			`{"type":"message","id":"a1","message":{"role":"assistant","content":[{"type":"text","text":"OMP working"},{"type":"toolCall","id":"call1","name":"bash","arguments":{"command":"echo hi"}}]}}`,
			`{"type":"message","id":"r1","message":{"role":"toolResult","toolCallId":"call1","toolName":"bash","content":[{"type":"text","text":"OMP_SECRET_OUTPUT"}],"isError":false}}`,
		}, "\n")
		if err := os.WriteFile(filepath.Join(dir, "session.jsonl"), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		export := exportFixture(t, inst, ContextExportOptions{})
		text := string(export.Payload)
		for _, want := range []string{"Fix OMP", "OMP working", "[COMMAND]\necho hi"} {
			if !strings.Contains(text, want) {
				t.Fatalf("OMP payload missing %q:\n%s", want, text)
			}
		}
		if strings.Contains(text, "OMP_SECRET_OUTPUT") {
			t.Fatalf("OMP payload leaked output by default:\n%s", text)
		}
		if export.Manifest.Source.Tool != "omp" || export.Manifest.Source.SessionID != "omp-sess-1" {
			t.Fatalf("OMP source identity = %+v", export.Manifest.Source)
		}
		stubTargetLookPath(t)
		preview := PreviewSwitch(nil, inst, SwitchPreviewTarget{Harness: "claude"})
		if preview.Refusal != nil || preview.SourceSessionID != "omp-sess-1" || preview.LaunchPlan == nil {
			t.Fatalf("OMP preview = %+v", preview)
		}
	})

	t.Run("hermes state.db", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		dbPath := filepath.Join(home, ".hermes", "state.db")
		writeSQLiteTestDB(t, dbPath,
			`CREATE TABLE sessions (id TEXT PRIMARY KEY, source TEXT, started_at REAL, title TEXT, model TEXT, parent_session_id TEXT, git_branch TEXT, title_source TEXT)`,
			`CREATE TABLE messages (id INTEGER PRIMARY KEY AUTOINCREMENT, session_id TEXT, role TEXT, content TEXT, tool_calls TEXT, tool_name TEXT, tool_call_id TEXT, timestamp REAL)`,
			`INSERT INTO sessions (id, source, started_at, title) VALUES ('20260814_101329_7730e5', 'cli', 1, 'Hermes fixture')`,
			`INSERT INTO messages (session_id, role, content, timestamp) VALUES ('20260814_101329_7730e5', 'user', 'Fix Hermes', 1)`,
			`INSERT INTO messages (session_id, role, content, tool_calls, timestamp) VALUES ('20260814_101329_7730e5', 'assistant', 'Hermes working', '[{"id":"call1","type":"function","function":{"name":"bash","arguments":"{\"command\":\"echo hi\"}"}}]', 2)`,
			`INSERT INTO messages (session_id, role, content, tool_call_id, timestamp) VALUES ('20260814_101329_7730e5', 'tool', 'HERMES_SECRET_OUTPUT', 'call1', 3)`,
			`INSERT INTO messages (session_id, role, content, timestamp) VALUES ('20260814_101329_7730e5', 'assistant', 'Hermes answer', 4)`,
		)
		inst := &Instance{ID: "hermes-src", Title: "hermes", ProjectPath: t.TempDir(), Tool: "hermes", HermesSessionID: "20260814_101329_7730e5"}
		export := exportFixture(t, inst, ContextExportOptions{})
		text := string(export.Payload)
		for _, want := range []string{"Fix Hermes", "Hermes working", "[COMMAND]\necho hi", "Hermes answer"} {
			if !strings.Contains(text, want) {
				t.Fatalf("Hermes payload missing %q:\n%s", want, text)
			}
		}
		if strings.Contains(text, "HERMES_SECRET_OUTPUT") {
			t.Fatalf("Hermes payload leaked output by default:\n%s", text)
		}
	})

	t.Run("hermes legacy json", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		dir := filepath.Join(home, ".hermes", "sessions")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		const id = "20260514_104240_61bd65"
		legacy := `{"session_id":"` + id + `","messages":[{"role":"user","content":"Legacy Hermes prompt"},{"role":"assistant","content":"Legacy Hermes reply"}]}`
		if err := os.WriteFile(filepath.Join(dir, "session_"+id+".json"), []byte(legacy), 0o600); err != nil {
			t.Fatal(err)
		}
		inst := &Instance{ID: "hermes-legacy", Title: "hermes", ProjectPath: t.TempDir(), Tool: "hermes", HermesSessionID: id}
		export := exportFixture(t, inst, ContextExportOptions{})
		text := string(export.Payload)
		if !strings.Contains(text, "Legacy Hermes prompt") || !strings.Contains(text, "Legacy Hermes reply") {
			t.Fatalf("legacy Hermes payload:\n%s", text)
		}
	})
}

func TestExportPortableContext_OpenCodeSQLiteV2AndLegacy(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	dbDir := filepath.Join(home, ".local", "share", "opencode")
	writeSQLiteTestDB(t, filepath.Join(dbDir, "opencode.db"),
		`CREATE TABLE session_v2 (id TEXT PRIMARY KEY, title TEXT)`,
		`CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT, type TEXT, seq INTEGER, time_created INTEGER, data TEXT)`,
		`INSERT INTO session_v2 VALUES ('ses_sqlite1', 'SQLite fixture')`,
		`INSERT INTO session_message VALUES ('m1', 'ses_sqlite1', 'user', 0, 1, '{"text":"Fix SQLite OpenCode"}')`,
		`INSERT INTO session_message VALUES ('m2', 'ses_sqlite1', 'assistant', 1, 2, '{"content":[{"type":"text","text":"SQLite assistant"},{"type":"tool","id":"call1","name":"bash","state":{"status":"error","input":{"command":"go test"},"output":"OPENCODE_SECRET_OUTPUT"}}]}')`,
	)
	inst := &Instance{ID: "oc-sqlite", Title: "oc", ProjectPath: t.TempDir(), Tool: "opencode", OpenCodeSessionID: "ses_sqlite1"}
	export := exportFixture(t, inst, ContextExportOptions{})
	text := string(export.Payload)
	for _, want := range []string{"Fix SQLite OpenCode", "SQLite assistant", "[COMMAND]\ngo test"} {
		if !strings.Contains(text, want) {
			t.Fatalf("OpenCode SQLite payload missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "OPENCODE_SECRET_OUTPUT") {
		t.Fatalf("OpenCode SQLite payload leaked output by default:\n%s", text)
	}
	if export.Manifest.Artifact.Format != "opencode-sqlite" || export.Manifest.Source.SessionID != "ses_sqlite1" {
		t.Fatalf("OpenCode SQLite manifest = %+v", export.Manifest)
	}
}

func TestExportPortableContext_DevinAndCopilot(t *testing.T) {
	t.Run("devin", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
		path := filepath.Join(home, ".local", "share", "devin", "cli", "sessions.db")
		writeSQLiteTestDB(t, path,
			`CREATE TABLE sessions (id TEXT PRIMARY KEY, main_chain_id INTEGER)`,
			`CREATE TABLE message_nodes (session_id TEXT, node_id INTEGER, parent_node_id INTEGER, chat_message TEXT, PRIMARY KEY(session_id, node_id))`,
			`INSERT INTO sessions VALUES ('devin-sess-1', 3)`,
			`INSERT INTO message_nodes VALUES ('devin-sess-1', 1, NULL, '{"message_id":"m1","role":"user","content":"Fix Devin","metadata":{"is_user_input":true}}')`,
			`INSERT INTO message_nodes VALUES ('devin-sess-1', 2, 1, '{"message_id":"m2","role":"assistant","content":"Devin working","tool_calls":[{"id":"call1","name":"bash","arguments":{"command":"ls"}}]}')`,
			`INSERT INTO message_nodes VALUES ('devin-sess-1', 3, 2, '{"message_id":"m3","role":"tool","tool_call_id":"call1","content":"DEVIN_SECRET_OUTPUT"}')`,
		)
		inst := &Instance{ID: "devin-src", Title: "devin", ProjectPath: t.TempDir(), Tool: "devin", DevinSessionID: "devin-sess-1"}
		export := exportFixture(t, inst, ContextExportOptions{})
		text := string(export.Payload)
		for _, want := range []string{"Fix Devin", "Devin working", "[COMMAND]\nls"} {
			if !strings.Contains(text, want) {
				t.Fatalf("Devin payload missing %q:\n%s", want, text)
			}
		}
		if strings.Contains(text, "DEVIN_SECRET_OUTPUT") {
			t.Fatalf("Devin payload leaked output by default:\n%s", text)
		}
	})

	t.Run("copilot", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		configDir := filepath.Join(home, ".copilot")
		t.Setenv("COPILOT_CONFIG_DIR", configDir)
		dir := filepath.Join(configDir, "session-state", "copilot-sess-1")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		events := strings.Join([]string{
			`{"type":"session.start","data":{"sessionId":"copilot-sess-1"}}`,
			`{"type":"user.message","data":{"messageId":"u1","content":"Fix Copilot"}}`,
			`{"type":"assistant.message","data":{"messageId":"a1","content":"Copilot working","toolRequests":[{"id":"call1","name":"bash","arguments":{"command":"go test ./..."}}]}}`,
			`{"type":"tool.execution_complete","data":{"toolCallId":"call1","result":"COPILOT_SECRET_OUTPUT"}}`,
			`{"type":"assistant.message","data":{"messageId":"a2","content":"Copilot answer"}}`,
		}, "\n")
		if err := os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(events), 0o600); err != nil {
			t.Fatal(err)
		}
		inst := &Instance{ID: "copilot-src", Title: "copilot", ProjectPath: t.TempDir(), Tool: "copilot", CopilotSessionID: "copilot-sess-1"}
		export := exportFixture(t, inst, ContextExportOptions{})
		text := string(export.Payload)
		for _, want := range []string{"Fix Copilot", "Copilot working", "[COMMAND]\ngo test ./...", "Copilot answer"} {
			if !strings.Contains(text, want) {
				t.Fatalf("Copilot payload missing %q:\n%s", want, text)
			}
		}
		if strings.Contains(text, "COPILOT_SECRET_OUTPUT") {
			t.Fatalf("Copilot payload leaked output by default:\n%s", text)
		}
	})
}

func TestExportPortableContext_KimiDeepSeekMuseCrushCursorAntigravity(t *testing.T) {
	t.Run("kimi context", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		root := filepath.Join(home, "kimi-home")
		t.Setenv("KIMI_CODE_HOME", root)
		ClearUserConfigCache()
		t.Cleanup(ClearUserConfigCache)
		dir := filepath.Join(root, "sessions", "ws", "kimi-sess-1")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		lines := strings.Join([]string{
			`{"role":"system","content":"KIMI_SYSTEM_PROMPT"}`,
			`{"role":"user","content":"Fix Kimi"}`,
			`{"role":"assistant","content":"Kimi working","tool_calls":[{"id":"call1","function":{"name":"bash","arguments":"{\"command\":\"pwd\"}"}}]}`,
			`{"role":"tool","tool_call_id":"call1","content":"KIMI_SECRET_OUTPUT"}`,
			`{"role":"assistant","content":"Kimi answer"}`,
		}, "\n")
		if err := os.WriteFile(filepath.Join(dir, "context.jsonl"), []byte(lines), 0o600); err != nil {
			t.Fatal(err)
		}
		inst := &Instance{ID: "kimi-src", Title: "kimi", ProjectPath: t.TempDir(), Tool: "kimi", KimiSessionID: "kimi-sess-1"}
		export := exportFixture(t, inst, ContextExportOptions{})
		text := string(export.Payload)
		for _, want := range []string{"Fix Kimi", "Kimi working", "[COMMAND]\npwd", "Kimi answer"} {
			if !strings.Contains(text, want) {
				t.Fatalf("Kimi payload missing %q:\n%s", want, text)
			}
		}
		if strings.Contains(text, "KIMI_SECRET_OUTPUT") || strings.Contains(text, "KIMI_SYSTEM_PROMPT") {
			t.Fatalf("Kimi payload leaked private data:\n%s", text)
		}
	})

	t.Run("deepseek zstd", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		dshHome := filepath.Join(home, "dsh-home")
		t.Setenv("DSH_HOME", dshHome)
		dir := filepath.Join(dshHome, "sessions", "--project--", "deepseek-sess-1")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		jsonl := strings.Join([]string{
			`{"role":"user","content":"Fix DeepSeek"}`,
			`{"role":"assistant","content":[{"type":"text","text":"DeepSeek answer"}]}`,
		}, "\n")
		var enc bytes.Buffer
		zw, err := zstd.NewWriter(&enc)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := zw.Write([]byte(jsonl)); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "session.jsonl.zstd"), enc.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
		inst := &Instance{ID: "deepseek-src", Title: "deepseek", ProjectPath: t.TempDir(), Tool: "deepseek", DeepSeekSessionID: "deepseek-sess-1"}
		export := exportFixture(t, inst, ContextExportOptions{SessionID: "deepseek-sess-1"})
		text := string(export.Payload)
		for _, want := range []string{"Fix DeepSeek", "DeepSeek answer"} {
			if !strings.Contains(text, want) {
				t.Fatalf("DeepSeek payload missing %q:\n%s", want, text)
			}
		}
	})

	t.Run("muse", func(t *testing.T) {
		root := t.TempDir()
		prev := museSessionsRootOverride
		museSessionsRootOverride = root
		t.Cleanup(func() { museSessionsRootOverride = prev })
		dir := filepath.Join(root, "2026", "10", "01", "muse-sess-1")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		lines := strings.Join([]string{
			`{"retained_frame":"frame","children":[{"record_json":"{\"payload_type\":\"runtime.session.metadata\",\"payload\":{\"record\":{\"workspace_root\":\"/project\"}}}"}]}`,
			`{"payload_type":"runtime.user_intent.accepted","payload":{"intent_id":"u1","refill_blocks":[{"kind":"text","text":"Fix Muse"}]}}`,
			`{"payload_type":"runtime.session","payload":{"event":{"kind":"assistant_tool_calls_committed","message_id":"m2","tool_calls":[{"id":"call1","call_id":"call1","name":"bash","args":"{\"command\":\"ls\"}"}]}}}`,
			`{"payload_type":"runtime.session","payload":{"event":{"kind":"tool_result_batch_committed","results":[{"tool_call_id":"call1","text":"MUSE_SECRET_OUTPUT"}]}}}`,
			`{"payload_type":"runtime.session","payload":{"event":{"kind":"assistant_message_committed","message_id":"m3","text":"Muse answer"}}}`,
		}, "\n")
		if err := os.WriteFile(filepath.Join(dir, "session.jsonl"), []byte(lines), 0o600); err != nil {
			t.Fatal(err)
		}
		inst := &Instance{ID: "muse-src", Title: "muse", ProjectPath: filepath.Join("/project"), Tool: "muse"}
		export := exportFixture(t, inst, ContextExportOptions{SessionID: "muse-sess-1"})
		text := string(export.Payload)
		for _, want := range []string{"Fix Muse", "[COMMAND]\nls", "Muse answer"} {
			if !strings.Contains(text, want) {
				t.Fatalf("Muse payload missing %q:\n%s", want, text)
			}
		}
		if strings.Contains(text, "MUSE_SECRET_OUTPUT") {
			t.Fatalf("Muse payload leaked output by default:\n%s", text)
		}
		withOutput := exportFixture(t, inst, ContextExportOptions{SessionID: "muse-sess-1", IncludeToolOutput: true})
		if !strings.Contains(string(withOutput.Payload), "MUSE_SECRET_OUTPUT") {
			t.Fatalf("Muse opt-in output missing:\n%s", withOutput.Payload)
		}
	})

	t.Run("crush", func(t *testing.T) {
		project := t.TempDir()
		path := filepath.Join(project, ".crush", "crush.db")
		writeSQLiteTestDB(t, path,
			`CREATE TABLE sessions (id TEXT PRIMARY KEY)`,
			`CREATE TABLE messages (id TEXT PRIMARY KEY, session_id TEXT, role TEXT, parts TEXT)`,
			`INSERT INTO messages VALUES ('m1', 'crush-sess-1', 'user', '[{"type":"text","data":{"text":"Fix Crush"}}]')`,
			`INSERT INTO messages VALUES ('m2', 'crush-sess-1', 'assistant', '[{"type":"text","data":{"text":"Crush working"}},{"type":"tool_call","data":{"id":"call1","name":"bash","input":{"command":"ls"}}}]')`,
			`INSERT INTO messages VALUES ('m3', 'crush-sess-1', 'tool', '[{"type":"tool_result","data":{"tool_call_id":"call1","content":"CRUSH_SECRET_OUTPUT"}}]')`,
		)
		optsJSON, err := MarshalToolOptions(&CrushOptions{ResumeSessionID: "crush-sess-1"})
		if err != nil {
			t.Fatal(err)
		}
		inst := &Instance{ID: "crush-src", Title: "crush", ProjectPath: project, Tool: "crush", ToolOptionsJSON: optsJSON}
		export := exportFixture(t, inst, ContextExportOptions{})
		text := string(export.Payload)
		for _, want := range []string{"Fix Crush", "Crush working", "[COMMAND]\nls"} {
			if !strings.Contains(text, want) {
				t.Fatalf("Crush payload missing %q:\n%s", want, text)
			}
		}
		if strings.Contains(text, "CRUSH_SECRET_OUTPUT") {
			t.Fatalf("Crush payload leaked output by default:\n%s", text)
		}
	})

	t.Run("cursor", func(t *testing.T) {
		home := t.TempDir()
		project := t.TempDir()
		t.Setenv("HOME", home)
		dataRoot := filepath.Join(home, "cursor-data")
		t.Setenv("CURSOR_DATA_DIR", dataRoot)
		const id = "cursor-chat-1"
		dir := filepath.Join(dataRoot, "projects", cursorProjectSlug(project), "agent-transcripts", id)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		lines := strings.Join([]string{
			`{"role":"user","message":{"content":[{"type":"text","text":"Fix Cursor"}]}}`,
			`{"role":"assistant","message":{"content":[{"type":"text","text":"Cursor working"},{"type":"tool_use","name":"bash","input":{"command":"ls"}}]}}`,
		}, "\n")
		if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(lines), 0o600); err != nil {
			t.Fatal(err)
		}
		WriteHookSessionAnchor("cursor-src", id)
		inst := &Instance{ID: "cursor-src", Title: "cursor", ProjectPath: project, Tool: "cursor"}
		export := exportFixture(t, inst, ContextExportOptions{})
		text := string(export.Payload)
		for _, want := range []string{"Fix Cursor", "Cursor working", "[COMMAND]\nls"} {
			if !strings.Contains(text, want) {
				t.Fatalf("Cursor payload missing %q:\n%s", want, text)
			}
		}
	})

	t.Run("antigravity", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		dataDir := filepath.Join(home, "agy-data")
		t.Setenv("ANTIGRAVITY_DATA_DIR", dataDir)
		ClearUserConfigCache()
		t.Cleanup(ClearUserConfigCache)
		path := filepath.Join(dataDir, "conversations", "antigravity-1.db")
		user := protoTestField(19, protoTestField(2, []byte("Fix Antigravity")))
		assistant := protoTestField(20, protoTestField(1, []byte("Antigravity answer")))
		writeSQLiteTestDB(t, path,
			`CREATE TABLE steps (idx INTEGER PRIMARY KEY, step_type INTEGER, status INTEGER, step_payload BLOB)`,
		)
		db, err := sql.Open("sqlite", "file:"+path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO steps VALUES (0, 14, 3, ?), (1, 15, 3, ?)`, user, assistant); err != nil {
			t.Fatal(err)
		}
		_ = db.Close()
		inst := &Instance{ID: "agy-src", Title: "agy", ProjectPath: t.TempDir(), Tool: "antigravity", AntigravitySessionID: "antigravity-1"}
		export := exportFixture(t, inst, ContextExportOptions{})
		text := string(export.Payload)
		for _, want := range []string{"Fix Antigravity", "Antigravity answer"} {
			if !strings.Contains(text, want) {
				t.Fatalf("Antigravity payload missing %q:\n%s", want, text)
			}
		}
		if export.Manifest.Source.Tool != "antigravity" || export.Manifest.Source.SessionID != "antigravity-1" {
			t.Fatalf("Antigravity manifest = %+v", export.Manifest)
		}
	})
}

func TestPreviewSwitch_OMPWithoutExactSessionRefusesNoSessionID(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	inst := &Instance{ID: "omp-missing", Title: "omp", ProjectPath: t.TempDir(), Tool: "omp"}
	preview := PreviewSwitch(nil, inst, SwitchPreviewTarget{Harness: "claude"})
	if preview.Capability != CapabilityTranscriptTail {
		t.Fatalf("OMP preview capability = %q, want transcript-tail", preview.Capability)
	}
	if preview.Refusal == nil || preview.Refusal.Code != "no-session-id" {
		t.Fatalf("OMP preview without session artifact refusal = %+v, want no-session-id", preview.Refusal)
	}
}

func TestExpectedCrossHarnessSourceIdentityCanonicalizesPortableTool(t *testing.T) {
	inst := &Instance{ID: "oc-src", Title: "oc", ProjectPath: t.TempDir(), Tool: "opencode2", OpenCodeSessionID: "ses_exact1"}
	got := expectedCrossHarnessSourceIdentity(inst)
	if got.Tool != "opencode" || got.SessionID != "ses_exact1" {
		t.Fatalf("expected source identity = %+v, want canonical opencode/ses_exact1", got)
	}
}

func TestDeepSeekCrossHarnessStartSkipsWebOrHeadlessTaskValidation(t *testing.T) {
	withTempAgentDeckHome(t, "[deepseek]\nprofile = \"headless\"\n")
	target := &Instance{
		ID: "switch-deepseek-target", Title: "deepseek target", Tool: "deepseek", Command: "dsh",
		ProjectPath: t.TempDir(), GroupPath: "default", crossHarnessLaunch: &FreshTargetLaunchPlan{},
	}
	if got := target.resolveDeepSeekProfile(); got != "headless" {
		t.Fatalf("deepseek profile = %q, want headless from config", got)
	}
	err := target.StartWithMessage("")
	if err == nil {
		t.Fatal("cross-harness DeepSeek target without tmux unexpectedly started")
	}
	if strings.Contains(err.Error(), "answers one task and exits") {
		t.Fatalf("cross-harness DeepSeek target ran ordinary headless task validation: %v", err)
	}
}

func TestCrossHarnessPlanCommandSupportsEveryTarget(t *testing.T) {
	home := withTempAgentDeckHome(t, "[deepseek]\nprofile = \"tui\"\n")
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	paneTargets := map[string]bool{
		"antigravity": true, "opencode": true, "omp": true, "hermes": true, "kimi": true,
		"copilot": true, "crush": true, "muse": true, "cursor": true, "devin": true, "deepseek": true,
	}
	for _, target := range []string{
		"antigravity", "claude", "codex", "gemini", "opencode", "pi", "omp",
		"hermes", "kimi", "copilot", "crush", "muse", "cursor", "devin", "deepseek",
	} {
		t.Run(target, func(t *testing.T) {
			plan, err := BuildFreshTargetLaunchPlan(syntheticTransferExport("claude"), FreshTargetLaunchOptions{TargetHarness: target})
			if err != nil {
				t.Fatal(err)
			}
			if err := crossHarnessPlanMatchesConfig(nil, plan); err != nil {
				t.Fatalf("crossHarnessPlanMatchesConfig: %v", err)
			}
			plan.Prompt = []byte("handoff prompt payload")
			if err := stageCrossHarnessPayload(plan); err != nil {
				t.Fatal(err)
			}
			inst := &Instance{ID: plan.Target.InstanceID, Tool: plan.Target.Tool, Account: plan.Target.Account, ProjectPath: plan.Target.ProjectPath, Title: plan.Target.Title, GroupPath: plan.Target.GroupPath}
			command, embedded, err := crossHarnessPlanCommand(inst, plan, "")
			if err != nil {
				t.Fatalf("crossHarnessPlanCommand: %v", err)
			}
			if paneTargets[target] {
				if embedded {
					t.Fatalf("pane target %s embedded the prompt in the tmux command", target)
				}
				if strings.Contains(command, `exec "$command" "$@" "$payload"`) {
					t.Fatalf("pane target %s appended the prompt argument:\n%s", target, command)
				}
			} else if !embedded {
				t.Fatalf("non-pane target %s did not embed the prompt argument", target)
			}
			if strings.Contains(command, "handoff prompt payload") || !strings.Contains(command, plan.PayloadPath) {
				t.Fatalf("target %s command did not reference the staged payload safely:\n%s", target, command)
			}
		})
	}
}

// A pane-delivery target gets the staged handoff as its message. Staging drops
// the in-memory prompt, so StartTarget once started these targets with nothing.
func TestStartTargetDeliversStagedPayloadToPaneTargets(t *testing.T) {
	skipIfNoTmuxBinary(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	stubTargetLookPath(t)
	project := t.TempDir()
	plan, err := BuildFreshTargetLaunchPlan(syntheticTransferExport("claude"), FreshTargetLaunchOptions{
		TargetHarness: "crush", TargetProjectPath: project,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := string(plan.Prompt)
	plan.NativeCommand, plan.NativeArgs = "sleep", []string{"30"}
	if err := stageCrossHarnessPayload(plan); err != nil {
		t.Fatal(err)
	}
	// Recovery rebuilds the plan from the journal, so use that shape.
	recovered, err := crossHarnessPlanFromJournal(&crossHarnessJournal{
		Source: plan.Source, Target: plan.Target, Launch: launchBindingForPlan(plan),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	previous := startMessageSender
	startMessageSender = func(_ *Instance, message string) error {
		got = append(got, message)
		return nil
	}
	t.Cleanup(func() { startMessageSender = previous })
	target := newCrossHarnessTarget(recovered)
	t.Cleanup(func() {
		_ = target.Kill()
		_ = target.AbandonOwnership()
	})
	if err := (InstanceCrossHarnessLifecycle{}).StartTarget(context.Background(), target, recovered); err != nil {
		t.Fatalf("StartTarget: %v", err)
	}
	if len(got) != 1 || got[0] != want || want == "" {
		t.Fatalf("delivered messages = %q, want the staged handoff %q", got, want)
	}
}

func TestExecuteCrossHarnessSwitch_UnconfirmedPaneDeliveryKeepsSource(t *testing.T) {
	cfg, source := seededCrossHarnessExecutorSource(t)
	store := &executorFakeStore{targets: map[string]*Instance{}}
	lifecycle := &executorFakeLifecycle{err: errors.New("composer never became ready")}
	deps := CrossHarnessSwitchDependencies{Store: store, Lifecycle: lifecycle, Observer: &executorFakeObserver{}, SourceOwnership: executorSourceOwnership()}
	opts := CrossHarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: "crush"}}
	for attempt := 1; attempt <= 2; attempt++ {
		result, err := ExecuteCrossHarnessSwitch(context.Background(), cfg, source, opts, deps)
		if !errors.Is(err, ErrCrossHarnessPending) || result == nil || result.TargetReady {
			t.Fatalf("attempt %d = %+v err=%v, want pending", attempt, result, err)
		}
		if source.IsArchived() || source.SupersededBy != "" {
			t.Fatalf("attempt %d archived the source after an unconfirmed delivery", attempt)
		}
	}
	if lifecycle.calls != 1 {
		t.Fatalf("launch attempts = %d, want 1", lifecycle.calls)
	}
}

func TestExecuteCrossHarnessSwitch_UnlaunchedRetryExportsNewTurns(t *testing.T) {
	cfg, source := seededCrossHarnessExecutorSource(t)
	store := &executorFakeStore{targets: map[string]*Instance{}}
	deps := CrossHarnessSwitchDependencies{Store: store, Lifecycle: &executorFakeLifecycle{}, Observer: &executorFakeObserver{}, SourceOwnership: executorSourceOwnership()}
	opts := CrossHarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: "codex", Account: "work"}, NoStart: true}
	if _, err := ExecuteCrossHarnessSwitch(context.Background(), cfg, source, opts, deps); !errors.Is(err, ErrCrossHarnessPending) {
		t.Fatalf("first no-start: %v", err)
	}
	transcript := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", ConvertToClaudeDirName(source.ProjectPath), source.ClaudeSessionID+".jsonl")
	line := `{"sessionId":"` + source.ClaudeSessionID + `","type":"user","message":{"role":"user","content":"turn added later"}}` + "\n"
	data, err := os.ReadFile(transcript)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, append(data, line...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ExecuteCrossHarnessSwitch(context.Background(), cfg, source, opts, deps); !errors.Is(err, ErrCrossHarnessPending) {
		t.Fatalf("second no-start: %v", err)
	}
	identity := expectedCrossHarnessSourceIdentity(source)
	journalPath, err := crossHarnessJournalPath(&FreshTargetLaunchPlan{Source: identity, Target: FreshTargetIdentity{
		InstanceID: stableTransferInstanceID(identity, "codex", "work"), Tool: "codex", Account: "work",
	}})
	if err != nil {
		t.Fatal(err)
	}
	journal, err := loadCrossHarnessJournal(journalPath)
	if err != nil || journal == nil {
		t.Fatalf("journal = %+v err=%v", journal, err)
	}
	payload, err := os.ReadFile(journal.Launch.PayloadPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(payload), "turn added later") {
		t.Fatalf("retry kept the stale handoff:\n%s", payload)
	}
}

func TestTargetLauncherHandlesEnvPrefixAliasAndRowCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	previous := lookPathHarness
	lookPathHarness = func(name string) (string, error) {
		switch name {
		case "claude", "codex", "/opt/claude-wrapper":
			return "/bin/true", nil
		}
		return "", os.ErrNotExist
	}
	t.Cleanup(func() { lookPathHarness = previous; ClearUserConfigCache() })
	for _, tc := range []struct {
		name, target string
		config       UserConfig
		command      string
		args         []string
		envKey       string
		envValue     string
	}{
		{"env prefix", "codex", UserConfig{Codex: CodexSettings{Command: "CODEX_HOME=~/.codex-work codex"}}, "codex", nil, "CODEX_HOME", filepath.Join(home, ".codex-work")},
		{"alias falls back", "claude", UserConfig{Claude: ClaudeSettings{Command: "cdw"}}, "claude", nil, "", ""},
		{"wrapper with args", "claude", UserConfig{Claude: ClaudeSettings{Command: "/opt/claude-wrapper --fast"}}, "/opt/claude-wrapper", []string{"--fast"}, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := SaveUserConfig(&tc.config); err != nil {
				t.Fatal(err)
			}
			ClearUserConfigCache()
			source := "claude"
			if tc.target == "claude" {
				source = "codex"
			}
			plan, err := BuildFreshTargetLaunchPlan(syntheticTransferExport(source), FreshTargetLaunchOptions{TargetHarness: tc.target})
			if err != nil {
				t.Fatal(err)
			}
			if plan.NativeCommand != tc.command || len(plan.NativeArgs) < len(tc.args) || strings.Join(plan.NativeArgs[:len(tc.args)], " ") != strings.Join(tc.args, " ") {
				t.Fatalf("launcher = %q %q", plan.NativeCommand, plan.NativeArgs)
			}
			if tc.envKey != "" && plan.Environment[tc.envKey] != tc.envValue {
				t.Fatalf("environment = %v", plan.Environment)
			}
			if got := targetHarnessExecutable(tc.target); got != tc.command {
				t.Fatalf("preflight executable = %q, want %q", got, tc.command)
			}
			if row := newCrossHarnessTarget(plan); row.Command != tc.target {
				t.Fatalf("row command = %q, want %q so restarts resolve the configured command", row.Command, tc.target)
			}
		})
	}
}

func TestHandoffItems_InjectedRepeatedAndPathlessRecords(t *testing.T) {
	claude := extractClaudeHandoffItems([]byte(strings.Join([]string{
		`{"type":"user","uuid":"m","isMeta":true,"message":{"role":"user","content":"injected caveat"}}`,
		`{"type":"user","uuid":"u","message":{"role":"user","content":"real request"}}`,
		`{"type":"user","uuid":"c","isCompactSummary":true,"message":{"role":"user","content":"summary so far"}}`,
	}, "\n")))
	if len(claude) != 2 || claude[0].Text != "real request" || claude[1].Kind != handoffSummary {
		t.Fatalf("Claude items = %+v", claude)
	}

	parser := newHandoffStreamParser()
	parser.dedupeUser = true
	parser.addTurn("1", "user", "continue")
	parser.addTurn("1b", "user", "continue")
	parser.addTurn("2", "assistant", "done")
	parser.addTurn("3", "user", "continue")
	if len(parser.items) != 3 || parser.items[2].ID != "3" {
		t.Fatalf("a later repeat of the same request was dropped: %+v", parser.items)
	}

	item, _ := handoffToolItemFromRaw("write", []byte(`{"content":"api_key=abcdef0123456789"}`), "w")
	payload, _, err := renderPortableHandoffWithOptions([]handoffItem{{Kind: handoffUser, Text: "go"}, *item}, PortableHandoffOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(payload, "abcdef0123456789") {
		t.Fatalf("pathless file change leaked a secret:\n%s", payload)
	}
}

func TestHandoffItems_PatchArgumentsAndTaskNotifications(t *testing.T) {
	item, _ := handoffToolItemFromRaw("apply_patch", []byte(`{"patchText":"*** Begin Patch\n*** Update File: .env\n+API_KEY=sk-live"}`), "p")
	if len(item.Files) != 1 || item.Files[0] != ".env" || item.Text != "" {
		t.Fatalf("patch item = %+v, want the .env path only", item)
	}
	items := extractClaudeHandoffItems([]byte(strings.Join([]string{
		`{"type":"user","uuid":"u","message":{"role":"user","content":"real request<system-reminder>noise</system-reminder>"}}`,
		`{"type":"user","uuid":"n","origin":{"kind":"task-notification"},"message":{"role":"user","content":"agent finished"}}`,
	}, "\n")))
	if len(items) != 1 || items[0].Text != "real request" {
		t.Fatalf("Claude items = %+v", items)
	}
}

func TestExportPortableContext_OpenCodePrefersNewestStoreOverLegacyJSON(t *testing.T) {
	storage, sid := writeOpenCodeSessionFixture(t)
	dir := filepath.Dir(storage)
	writeSQLiteTestDB(t, filepath.Join(dir, "opencode-stable.db"),
		`CREATE TABLE session (id TEXT PRIMARY KEY)`,
		`CREATE TABLE message (id TEXT PRIMARY KEY, session_id TEXT, time_created INTEGER, data TEXT)`,
		`CREATE TABLE part (id TEXT PRIMARY KEY, message_id TEXT, data TEXT)`,
		`INSERT INTO session VALUES ('`+sid+`')`,
		`INSERT INTO message VALUES ('m1', '`+sid+`', 1, '{"role":"user"}')`,
		`INSERT INTO part VALUES ('p1', 'm1', '{"type":"text","text":"turn after migration"}')`,
	)
	// Another channel's store that does not hold the session.
	writeSQLiteTestDB(t, filepath.Join(dir, "opencode.db"), `CREATE TABLE session_v2 (id TEXT PRIMARY KEY)`)
	inst := &Instance{ID: "oc", Title: "oc", ProjectPath: t.TempDir(), Tool: "opencode", OpenCodeSessionID: sid}
	if payload := string(exportFixture(t, inst, ContextExportOptions{}).Payload); !strings.Contains(payload, "turn after migration") {
		t.Fatalf("handoff used the frozen legacy copy:\n%s", payload)
	}
}

func TestSoleCrushSessionIDRefusesAmbiguity(t *testing.T) {
	inst := &Instance{ID: "c", Tool: "crush", ProjectPath: t.TempDir(), CreatedAt: time.Unix(1_700_000_000, 0)}
	path := filepath.Join(inst.ProjectPath, ".crush", "crush.db")
	writeSQLiteTestDB(t, path,
		`CREATE TABLE sessions (id TEXT PRIMARY KEY, parent_session_id TEXT, updated_at INTEGER)`,
		`INSERT INTO sessions VALUES ('old', NULL, 1600000000), ('mine', NULL, 1700000100), ('sub', 'mine', 1700000100)`,
	)
	if got := resolveSourceSessionID(inst); got != "mine" {
		t.Fatalf("Crush session = %q, want mine", got)
	}
	writeSQLiteTestDB(t, path, `INSERT INTO sessions VALUES ('other', NULL, 1700000200000)`)
	if got := resolveSourceSessionID(inst); got != "" {
		t.Fatalf("Crush session = %q with two candidates, want none", got)
	}
}

func TestFreshTargetPlanUsesDeepSeekProfileAndKimiHome(t *testing.T) {
	withTempAgentDeckHome(t, "[deepseek]\nprofile = \"tui\"\n[kimi]\nconfig_dir = \"/srv/kimi-work\"\n")
	deepseek, err := BuildFreshTargetLaunchPlan(syntheticTransferExport("claude"), FreshTargetLaunchOptions{TargetHarness: "deepseek"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(deepseek.NativeArgs, " ") != "--profile tui" || deepseek.PromptDelivery != handoffPromptPane {
		t.Fatalf("DeepSeek plan = %q via %q", deepseek.NativeArgs, deepseek.PromptDelivery)
	}
	kimi, err := BuildFreshTargetLaunchPlan(syntheticTransferExport("claude"), FreshTargetLaunchOptions{TargetHarness: "kimi"})
	if err != nil {
		t.Fatal(err)
	}
	if kimi.Environment["KIMI_CODE_HOME"] != "/srv/kimi-work" {
		t.Fatalf("Kimi environment = %v", kimi.Environment)
	}
}

func TestObserveTarget_HookCwdThroughSymlink(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "app")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	target := &Instance{ID: "t", Tool: "gemini", ProjectPath: link}
	reader := CrossHarnessTargetEvidenceReader{
		ReadHookStatus: func(string) (*HookStatus, time.Time, error) {
			return &HookStatus{Status: "waiting", SessionID: "native", Cwd: real, UpdatedAt: now}, now, nil
		},
		ProcessAlive: func(*Instance) (bool, error) { return true, nil },
	}
	expected := FreshTargetIdentity{InstanceID: "t", Tool: "gemini", ProjectPath: link}
	evidence, ready := observeCrossHarnessEvidence(now, target, expected, now.Add(-time.Second), reader)
	if !ready || evidence.Evidence != "hook-launch" {
		t.Fatalf("evidence = %+v ready=%v, want the hook accepted through the symlink", evidence, ready)
	}
}

func TestDeepSeekTargetRefusedWithoutInteractiveProfile(t *testing.T) {
	for name, config := range map[string]string{
		"default web": "",
		"web":         "[deepseek]\nprofile = \"web\"\n",
		"headless":    "[deepseek]\nprofile = \"headless\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			withTempAgentDeckHome(t, config)
			stubTargetLookPath(t)
			source := &Instance{ID: "src", Title: "src", ProjectPath: t.TempDir(), Tool: "gemini", GeminiSessionID: "196a60d9-6cfb-4069-8443-a78a64cedff5"}
			preview := PreviewSwitch(nil, source, SwitchPreviewTarget{Harness: "deepseek"})
			if preview.Refusal == nil || preview.Refusal.Code != "target-profile-not-interactive" {
				t.Fatalf("refusal = %+v, want target-profile-not-interactive", preview.Refusal)
			}
			if _, err := BuildFreshTargetLaunchPlan(syntheticTransferExport("claude"), FreshTargetLaunchOptions{TargetHarness: "deepseek"}); err == nil {
				t.Fatal("launch plan built for a DeepSeek profile that cannot continue a conversation")
			}
		})
	}
}
