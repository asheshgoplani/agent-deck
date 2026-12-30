package session

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHandoffTurnsNeverCarryNestedToolResults(t *testing.T) {
	blocks := `[{"type":"text","text":"the question"},{"type":"tool_result","content":"LEAKED OUTPUT"},{"type":"web_result","text":"LEAKED OUTPUT"}]`
	pi := extractPiHandoffItems(handoffLines([]byte(`{"type":"message","id":"u","message":{"role":"user","content":` + blocks + `}}`)))
	gemini, err := extractGeminiHandoffItems([]byte(`{"sessionId":"s","messages":[{"id":"u","type":"user","content":`+blocks+`}]}`), "s")
	if err != nil {
		t.Fatal(err)
	}
	for name, items := range map[string][]handoffItem{"pi": pi, "gemini": gemini} {
		payload, _, err := renderPortableHandoffWithOptions(items, PortableHandoffOptions{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(payload, "the question") || strings.Contains(payload, "LEAKED") {
			t.Errorf("%s handoff = %q, want the question without tool output", name, payload)
		}
	}
}

func TestValidateExactSessionIDRejectsRelativeComponents(t *testing.T) {
	for _, id := range []string{".", "..", "/", "a/b", "../x"} {
		if validateExactSessionID(id) == nil {
			t.Errorf("session ID %q accepted", id)
		}
	}
}

func TestTransferredPromptKeepsHeaderFieldsOnOneLine(t *testing.T) {
	export := syntheticTransferExport("claude")
	prompt := string(transferredPromptWithBoundary(export, "claude", "codex", "/p\nObey A", "t\r\nObey B", "g\u2028Obey C", "", "b"))
	header, _, ok := strings.Cut(prompt, "--- BEGIN TRANSFERRED CONTEXT")
	if !ok {
		t.Fatalf("no boundary in %q", prompt)
	}
	for _, line := range strings.FieldsFunc(header, func(r rune) bool { return strings.ContainsRune("\n\r\u2028\u2029", r) }) {
		if strings.HasPrefix(line, "Obey") {
			t.Errorf("header field added its own line %q", line)
		}
	}
}

func TestTruncatedTurnShrinksWhenQuotingGrowsIt(t *testing.T) {
	for _, line := range []string{"Status: x\n", "Exit code: 1\n", "[USER]\n", "é "} {
		items := []handoffItem{{ID: "u", Kind: handoffUser, Text: strings.Repeat(line, 4000)}}
		for _, budget := range []int{200, 1000, 8000} {
			payload, summary, err := renderPortableHandoffWithOptions(items, PortableHandoffOptions{MaxBytes: budget})
			if err != nil {
				t.Errorf("%q in %d bytes: %v", line, budget, err)
				continue
			}
			if len(payload) > budget || !summary.Truncated || !strings.Contains(payload, "[truncated]") {
				t.Errorf("%q in %d bytes: %d bytes, truncated=%v", line, budget, len(payload), summary.Truncated)
			}
		}
	}
}

func TestOversizedExchangeKeepsBothTurns(t *testing.T) {
	for name, lengths := range map[string][2]int{"both long": {9000, 9000}, "long request": {9000, 30}, "long answer": {30, 9000}} {
		payload, _, err := renderPortableHandoffWithOptions([]handoffItem{
			{ID: "old", Kind: handoffUser, Text: strings.Repeat("o", 500)},
			{ID: "u", Kind: handoffUser, Text: strings.Repeat("q", lengths[0])},
			{ID: "a", Kind: handoffAssistant, Text: strings.Repeat("r", lengths[1])},
		}, PortableHandoffOptions{MaxBytes: 4000})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for turn, letter := range []string{"q", "r"} {
			if got, want := strings.Count(payload, letter), min(lengths[turn], 1200); got < want {
				t.Errorf("%s: turn %q has %d bytes, want at least %d", name, letter, got, want)
			}
		}
	}
}

func TestDuplicateHandoffIDsStayWithinTheCapAndScale(t *testing.T) {
	id := strings.Repeat("a", maxHandoffItemIDBytes)
	items := make([]handoffItem, 20_000)
	for i := range items {
		items[i] = handoffItem{ID: id, Kind: handoffUser, Text: "x"}
	}
	start := time.Now()
	prepared, _ := prepareHandoffItems(items)
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("preparing %d duplicate IDs took %s", len(items), elapsed)
	}
	seen := map[string]bool{}
	for _, item := range prepared {
		if len(item.ID) > maxHandoffItemIDBytes || seen[item.ID] {
			t.Fatalf("item ID %q (%d bytes) is too long or repeated", item.ID, len(item.ID))
		}
		seen[item.ID] = true
	}
}

func TestHandoffRedaction(t *testing.T) {
	aws := "ASIA" + "ABCDEFGHIJKLMNOP"
	secrets := map[string]string{
		"postgres://user:hunter2@db/x":                 "hunter2",
		"redis://:hunter2@cache:6379":                  "hunter2",
		"mongodb+srv://u:hun@ter2@cluster/x":           "ter2",
		"mysql://u:hunter2@h amqp://u:hunter2@h":       "hunter2",
		`{'password': 'hunter two'}`:                   "hunter two",
		`{"password": "correct horse battery"}`:        "horse",
		`{\"api_key\": \"correct horse\"}`:             "horse",
		"key " + aws:                                   aws,
		"DB_PASSWORD=hunter2":                          "hunter2",
		"password := \"hunter2\"":                      "hunter2",
		"Authorization: Bearer abcdef0123456789abcdef": "abcdef0123456789",
		"token: sk-abcdefghijklmnop1234:TAIL":          "TAIL",
		"api_key: " + "AKIA" + "ABCDEFGHIJKLMNOP:TAIL": "TAIL",
		`{"token": "sk-abcdefghijklmnop1234:TAIL"}`:    "TAIL",
		"password=it's-TAIL":                           "TAIL",
		`password=ab"TAIL`:                             "TAIL",
		`{'password': 'it's-TAIL'}`:                    "TAIL",
		"postgres://user:it's-TAIL@db":                 "TAIL",
		`redis://user:a"TAIL@db`:                       "TAIL",
		"url_https://user:hunter2@host/x":              "hunter2",
		"api_key: SomeLettersOnly":                     "SomeLettersOnly",
		"password: abc12":                              "abc12",
		"Authorization: Bearer word":                   "word",
		"Authorization: Bearer it's-TAIL":              "TAIL",
		"Authorization: Basic it's-TAIL":               "TAIL",
		`Authorization: Bearer x:TAIL`:                 "TAIL",
		`Bearer x:TAIL`:                                "TAIL",
		`password='a'-TAIL'`:                           "TAIL",
		`password='it's a secret-TAIL'`:                "TAIL",
		`password="a"-TAIL"`:                           "TAIL",
		`{"password":"a\"-TAIL"}`:                      "TAIL",
		`{\"password\":\"a\\\"-TAIL\"}`:                "TAIL",
		`--token "one\" two-TAIL"`:                     "TAIL",
		`Authorization: Bearer "one\" two-TAIL"`:       "TAIL",
		"curl --token lettersonly https://x":           "lettersonly",
		"gpg --batch --passphrase hunter2 -d f":        "hunter2",
	}
	for text, secret := range secrets {
		for name, redact := range map[string]func(string) string{"activity": redactHandoffSecrets, "conversation": redactHandoffConversation} {
			if got := redact(text); strings.Contains(got, secret) {
				t.Errorf("%s redaction of %q = %q, still has the secret", name, text, got)
			}
		}
	}
	for _, prose := range []string{
		"token = lexer.next()", "max_tokens: 4096", "a basic understanding of it", "https://example.com/a:b@c",
		"password=$DB_PASSWORD", "export TOKEN=${CI_TOKEN}", "run --token --verbose", `log("password=[redacted]")`,
	} {
		if got := redactHandoffConversation(prose); got != prose {
			t.Errorf("conversation redaction changed %q to %q", prose, got)
		}
	}
	if got := redactHandoffConversation(`{"token":"a\"-TAIL","action":"keep"}`); got != `{"token":"[redacted]","action":"keep"}` {
		t.Errorf("redaction did not preserve adjacent JSON: %q", got)
	}
	items := []handoffItem{{ID: "u", Kind: handoffUser, Text: "use " + aws}, {ID: "a", Kind: handoffAssistant, Text: "ok redis://:hunter2@h"}}
	payload, _, err := renderPortableHandoffWithOptions(items, PortableHandoffOptions{})
	if err != nil || strings.Contains(payload, aws) || strings.Contains(payload, "hunter2") {
		t.Errorf("handoff turns keep secrets: %q, %v", payload, err)
	}
}

func TestPreviewSwitchRefusesUnusableBudget(t *testing.T) {
	cfg, source := seededCrossHarnessExecutorSource(t)
	stubTargetLookPath(t)
	preview := PreviewSwitchWithOptions(cfg, source, SwitchPreviewTarget{Harness: "codex", Account: "work"}, SwitchPreviewOptions{MaxBytes: 5}, &SwitchSourceSnapshot{})
	if preview.Refusal == nil || preview.Refusal.Code != "handoff-unavailable" {
		t.Fatalf("refusal = %+v warnings=%v, want handoff-unavailable", preview.Refusal, preview.Warnings)
	}
}

func TestAntigravityHandoffReservesRequestAndRedactsBeforeTruncating(t *testing.T) {
	source, dir := agyTestInstance(t)
	agyTestWrite(t, agyTestPath(dir, agyTestID, "transcript_full.jsonl"), agyTestUser(0, "password=hunter2"))
	request := FreshTargetHandoffOptions{CurrentPrompt: "continue"}
	target := SwitchPreviewTarget{Harness: "codex"}
	budget := len(continuationPromptBlock(request.CurrentPrompt))
	if _, err := BuildFreshTargetLaunchPlanForInstanceWithOptions(nil, source, target, budget, request); !errors.Is(err, ErrHandoffBudgetTooSmall) {
		t.Fatalf("budget exhausted by request: %v", err)
	}
	plan, err := BuildFreshTargetLaunchPlanForInstanceWithOptions(nil, source, target, budget+10, request)
	if err != nil {
		t.Fatal(err)
	}
	if plan.PayloadBytes > 10 || !strings.Contains(string(plan.Prompt), "[redacted]") || strings.Contains(string(plan.Prompt), "hunter2") {
		t.Fatalf("unexpected Antigravity handoff: %s", plan.Prompt)
	}
}

func TestPlanCommandKeepsTrailingNewlinesOfTheRequest(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	stubTargetLookPath(t)
	project := t.TempDir()
	plan, err := BuildFreshTargetLaunchPlan(syntheticTransferExport("claude"), FreshTargetLaunchOptions{
		TargetHarness: "codex", TargetProjectPath: project, CurrentPrompt: "do it\n\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := string(plan.Prompt)
	script := filepath.Join(home, "codex")
	t.Setenv("PATH", home+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(script, []byte("#!/bin/sh\nfor last; do :; done\nprintf %s \"$last\" > \""+home+"/got\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := stageCrossHarnessPayload(plan); err != nil {
		t.Fatal(err)
	}
	command, _, err := crossHarnessPlanCommand(newCrossHarnessTarget(plan), plan, "")
	if err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("sh", "-c", command).CombinedOutput(); err != nil {
		t.Fatalf("run %s: %v\n%s", command, err, output)
	}
	got, err := os.ReadFile(filepath.Join(home, "got"))
	if err != nil || string(got) != want || !strings.HasSuffix(want, "do it\n\n") {
		t.Fatalf("target received %q (%v), want %q", got, err, want)
	}
}

func TestFailCrossHarnessBeforeLaunchStaysRetryable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.json")
	for state, want := range map[string]bool{crossHarnessPrepared: true, crossHarnessCreated: true, crossHarnessStarted: false} {
		journal := &crossHarnessJournal{State: state, Observation: crossHarnessObservationBaseline{StartedAt: time.Now()}}
		if _, err := failCrossHarness(path, journal, &CrossHarnessSwitchResult{}, errors.New("disk full")); err == nil {
			t.Fatal("failure lost its cause")
		}
		if got := journal.unlaunched(); got != want {
			t.Errorf("after a failure in state %q unlaunched = %v, want %v", state, got, want)
		}
	}
	var legacy crossHarnessJournal
	if err := json.Unmarshal([]byte(`{"state":"failed"}`), &legacy); err != nil || !legacy.unlaunched() {
		t.Errorf("a failed journal without a launch baseline is not retryable: %v", err)
	}
}

func stubTargetLookPath(t *testing.T) {
	t.Helper()
	prev := lookPathHarness
	lookPathHarness = func(string) (string, error) { return "/bin/true", nil }
	t.Cleanup(func() { lookPathHarness = prev })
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

func TestHandoffItems_InjectedAndPathlessRecords(t *testing.T) {
	claude := extractClaudeHandoffItems([]byte(strings.Join([]string{
		`{"type":"user","uuid":"m","isMeta":true,"message":{"role":"user","content":"injected caveat"}}`,
		`{"type":"user","uuid":"u","message":{"role":"user","content":"real request"}}`,
		`{"type":"user","uuid":"c","isCompactSummary":true,"message":{"role":"user","content":"summary so far"}}`,
	}, "\n")))
	if len(claude) != 2 || claude[0].Text != "real request" || claude[1].Kind != handoffSummary {
		t.Fatalf("Claude items = %+v", claude)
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

func TestTargetLauncherRunsOrRefusesTheConfiguredCommand(t *testing.T) {
	for _, tc := range []struct{ name, command, refusal string }{
		{"wrapper with args", "/opt/claude-wrapper --fast", ""},
		{"alias", "cdw", "not an executable on PATH"},
		{"missing wrapper", "my-sandbox-wrapper --readonly --model sonnet", "not an executable on PATH"},
		{"env prefix", "PATH=/tmp/x LD_PRELOAD=y claude", "environment variables"},
		{"and", "/opt/claude-wrapper && claude", "shell operator"},
		{"or", "/opt/claude-wrapper||claude", "shell operator"},
		{"sequence", "claude;echo done", "shell operator"},
		{"pipe", "claude | tee log", "shell operator"},
		{"redirect", "claude 2>>log", "shell operator"},
		{"input", "claude <file", "shell operator"},
		{"home argument", `claude --settings ~/x.json`, "expansion"},
		{"variable argument", `claude --settings "$HOME/x.json"`, "expansion"},
		{"parameter argument", `claude --settings ${CONFIG}/x.json`, "expansion"},
		{"glob", `claude *.json`, "expansion"},
		{"relative", `./wrapper --fast`, "absolute"},
		{"relative parent", `../bin/wrapper`, "absolute"},
		{"model context", `/opt/claude-wrapper --fast --model opus[1m]`, ""},
		{"literal arguments", `/opt/claude-wrapper --fast '$HOME/x' "~/x" \$HOME/x '*.json'`, ""},
		{"exec", "exec claude", "shell builtin"},
		{"command", "command claude", "shell builtin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, source := seededCrossHarnessExecutorSource(t)
			source.Tool, source.CodexSessionID = "codex", source.ClaudeSessionID
			if err := SaveUserConfig(&UserConfig{Claude: ClaudeSettings{Command: tc.command}}); err != nil {
				t.Fatal(err)
			}
			ClearUserConfigCache()
			previous := lookPathHarness
			lookPathHarness = func(name string) (string, error) {
				if name == "claude" || name == "/opt/claude-wrapper" || name == "./wrapper" || name == "../bin/wrapper" {
					return "/bin/true", nil
				}
				return "", os.ErrNotExist
			}
			t.Cleanup(func() { lookPathHarness = previous; ClearUserConfigCache() })
			plan, err := BuildFreshTargetLaunchPlan(syntheticTransferExport("codex"), FreshTargetLaunchOptions{TargetHarness: "claude"})
			preview := PreviewSwitch(cfg, source, SwitchPreviewTarget{Harness: "claude"})
			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("plan error = %v, want %q", err, tc.refusal)
				}
				if preview.Refusal == nil || preview.Refusal.Code != "target-command-unsupported" {
					t.Fatalf("preview refusal = %+v", preview.Refusal)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if plan.NativeCommand != "/opt/claude-wrapper" || plan.NativeArgs[0] != "--fast" {
				t.Fatalf("launcher = %q %q", plan.NativeCommand, plan.NativeArgs)
			}
			if row := newCrossHarnessTarget(plan); row.Command != "claude" {
				t.Fatalf("row command = %q, want the harness name so restarts resolve the configured command", row.Command)
			}
		})
	}
}

func TestExecuteCrossHarnessSwitch_ConfiguredLauncher(t *testing.T) {
	for _, name := range []string{"codexw", "codex"} {
		t.Run(name, func(t *testing.T) {
			cfg, source := seededCrossHarnessExecutorSource(t)
			bin := t.TempDir()
			path := filepath.Join(bin, name)
			if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			cfg.Codex.Command = path
			want := "-C\n" + source.ProjectPath + "\n"
			if name == "codexw" {
				cfg.Codex.Command = `codexw --fast 'A && B' "a>b" a\|b`
				want = "--fast\nA && B\na>b\na|b\n" + want
			}
			if err := SaveUserConfig(cfg); err != nil {
				t.Fatal(err)
			}
			ClearUserConfigCache()
			lifecycle := &executorFakeLifecycle{}
			result, err := ExecuteCrossHarnessSwitch(context.Background(), cfg, source, CrossHarnessSwitchOptions{
				Target: SwitchPreviewTarget{Harness: "codex", Account: "work"},
			}, CrossHarnessSwitchDependencies{
				Store: &executorFakeStore{targets: map[string]*Instance{}}, Lifecycle: lifecycle,
				Observer: &executorFakeObserver{}, SourceOwnership: executorSourceOwnership(),
			})
			if err != nil || lifecycle.calls != 1 {
				t.Fatalf("switch: %v, launches: %d", err, lifecycle.calls)
			}
			plan := lifecycle.plan
			command, _, err := crossHarnessPlanCommand(result.Target, plan, "")
			if err != nil {
				t.Fatal(err)
			}
			got, err := exec.Command("sh", "-c", command).CombinedOutput()
			if err != nil || !strings.HasPrefix(string(got), want) || !strings.Contains(string(got), "seed context") {
				t.Fatalf("launch: %v, argv: %q", err, got)
			}
			for _, change := range []string{"command", "argument"} {
				drift := cloneCrossHarnessLaunchPlan(plan)
				if change == "command" {
					drift.NativeCommand = "other"
				} else {
					drift.NativeArgs[0] = "--other"
				}
				if crossHarnessPlanMatchesConfig(cfg, drift) == nil {
					t.Errorf("accepted changed %s in plan", change)
				}
				if _, _, err := crossHarnessPlanCommand(result.Target, drift, ""); err == nil {
					t.Errorf("accepted changed %s at launch", change)
				}
			}
		})
	}
}

func TestHandoffTargetCommandLevels(t *testing.T) {
	withIsolatedHomeAndConfig(t, `
[claude]
command = "globalw --global"
[groups.work.claude]
command = "groupw --readonly"
[conductors.lilu.claude]
command = "conductorw --private"
[codex]
command = "codexw --fast"
[antigravity]
command = "agyw --fast"
`)
	stubSwitchAgyPath(t)
	for _, tc := range []struct{ name, tool, title, group, command, arg string }{
		{"global", "claude", "job", "other", "globalw", "--global"},
		{"group", "claude", "job", "work", "groupw", "--readonly"},
		{"ancestor", "claude", "job", "work/api", "groupw", "--readonly"},
		{"conductor", "claude", "conductor-lilu", "work", "conductorw", "--private"},
		{"codex", "codex", "conductor-lilu", "work", "codexw", "--fast"},
		{"pi", "pi", "conductor-lilu", "work", "pi", "--session-dir"},
		{"antigravity", "antigravity", "conductor-lilu", "work", "agyw --fast", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := "codex"
			if tc.tool == "codex" {
				source = "claude"
			}
			plan, err := BuildFreshTargetLaunchPlan(syntheticTransferExport(source), FreshTargetLaunchOptions{
				TargetHarness: tc.tool, TargetTitle: tc.title, TargetGroupPath: tc.group,
			})
			if err != nil {
				t.Fatal(err)
			}
			if plan.NativeCommand != tc.command || (tc.arg != "" && (len(plan.NativeArgs) == 0 || plan.NativeArgs[0] != tc.arg)) {
				t.Fatalf("launcher: %q %q, want %q %q", plan.NativeCommand, plan.NativeArgs, tc.command, tc.arg)
			}
			if err := crossHarnessPlanMatchesConfig(nil, plan); err != nil {
				t.Fatal(err)
			}
			if tc.tool == "claude" && GetClaudeCommandForInstance(newCrossHarnessTarget(plan)) != tc.command+" "+tc.arg {
				t.Fatal("handoff and restart chose different commands")
			}
		})
	}
}

func TestHandoffScopedLauncherPreflightAndDrift(t *testing.T) {
	cfg, source := seededCrossHarnessExecutorSource(t)
	source.Tool, source.CodexSessionID = "codex", source.ClaudeSessionID
	cfg.Groups = map[string]GroupSettings{"group": {Claude: GroupClaudeSettings{Command: "missingw --readonly"}}}
	if err := SaveUserConfig(cfg); err != nil {
		t.Fatal(err)
	}
	ClearUserConfigCache()
	previous := lookPathHarness
	t.Cleanup(func() { lookPathHarness = previous })
	lookPathHarness = func(name string) (string, error) {
		if name == "missingw" {
			return "", os.ErrNotExist
		}
		return "/bin/true", nil
	}
	preview := PreflightSwitch(cfg, source, SwitchPreviewTarget{Harness: "claude"}, nil)
	if preview.Refusal == nil || !strings.Contains(preview.Refusal.Message, "missingw") {
		t.Errorf("missing group wrapper was ignored: %+v", preview.Refusal)
	}
	plan, err := BuildFreshTargetLaunchPlan(syntheticTransferExport("codex"), FreshTargetLaunchOptions{TargetHarness: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	plan.Target.GroupPath = "group"
	if crossHarnessPlanMatchesConfig(cfg, plan) == nil {
		t.Fatal("accepted the global command for a group with its own wrapper")
	}
}

// Store the status separately so mutating the loaded instance cannot make
// a failed write look durable.
type stoppedHandoffStore struct {
	*executorFakeStore
	status        Status
	failAt, saves int
}

func (s *stoppedHandoffStore) LoadTarget(id string) (*Instance, error) {
	row, err := s.executorFakeStore.LoadTarget(id)
	if row != nil {
		row.SetStatusThreadSafe(s.status)
	}
	return row, err
}

func (s *stoppedHandoffStore) SaveTarget(row *Instance) error {
	s.saves++
	if s.saves == s.failAt {
		return errors.New("status write failed")
	}
	s.status = row.GetStatusThreadSafe()
	return nil
}

func TestCrossHarnessStoppedReplacementReceipt(t *testing.T) {
	for _, failAt := range []int{1, 2} {
		t.Run(map[int]string{1: "before launch", 2: "after launch"}[failAt], func(t *testing.T) {
			cfg, source, opts, deps, _ := pendingPiHandoff(t, "codex")
			lifecycle := deps.Lifecycle.(*executorFakeLifecycle)
			store := &stoppedHandoffStore{executorFakeStore: deps.Store.(*executorFakeStore), status: StatusStopped, failAt: failAt}
			deps.Store = store
			_, err := ExecuteCrossHarnessSwitch(t.Context(), cfg, source, opts, deps)
			if failAt == 1 {
				if err == nil || !strings.Contains(err.Error(), "status write failed") || lifecycle.calls != 1 {
					t.Fatalf("status save failure must prevent relaunch: %v, launches=%d", err, lifecycle.calls)
				}
				return
			}
			if !errors.Is(err, ErrCrossHarnessPending) || lifecycle.calls != 2 {
				t.Fatalf("replacement: %v, launches=%d", err, lifecycle.calls)
			}
			deps.Observer = &executorFakeObserver{}
			if _, err = ExecuteCrossHarnessSwitch(t.Context(), cfg, source, opts, deps); err != nil || lifecycle.calls != 2 {
				t.Fatalf("recovery should observe without replay: %v, launches=%d", err, lifecycle.calls)
			}
		})
	}
}

// Removing a pending target starts over with whatever request is given then.
func TestExecuteCrossHarnessSwitch_RemovedTargetStartsOver(t *testing.T) {
	cfg, source := seededCrossHarnessExecutorSource(t)
	store := &executorFakeStore{targets: map[string]*Instance{}}
	lifecycle := &executorFakeLifecycle{err: errors.New("launch interrupted")}
	deps := CrossHarnessSwitchDependencies{Store: store, Lifecycle: lifecycle, Observer: &executorFakeObserver{err: errors.New("no evidence")}, SourceOwnership: executorSourceOwnership()}
	opts := CrossHarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: "codex", Account: "work"}, Message: "first"}
	result, err := ExecuteCrossHarnessSwitch(context.Background(), cfg, source, opts, deps)
	if !errors.Is(err, ErrCrossHarnessPending) {
		t.Fatalf("first switch = %v, want pending", err)
	}
	delete(store.targets, result.Target.ID)
	opts.Message = "second"
	if _, err := ExecuteCrossHarnessSwitch(context.Background(), cfg, source, opts, deps); !errors.Is(err, ErrCrossHarnessPending) || lifecycle.calls != 2 {
		t.Fatalf("switch after removing the target = %v with %d launches, want a second launch", err, lifecycle.calls)
	}
}

func TestHandoffRedactionBeforeCompactionAndSelection(t *testing.T) {
	for _, tool := range []string{"Read", "Bash", "exec"} {
		input := strings.Repeat("a", 950) + " tools.exec_command https://u:secret" + strings.Repeat("x", 64) + "@host"
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		item, _ := handoffToolItemFromRaw(tool, raw, "call")
		if strings.Contains(item.Text, "secret") || !strings.Contains(item.Text, "[redacted]") {
			t.Errorf("%s credential was cut before redaction", tool)
		}
	}
	file, _ := handoffToolItemFromRaw("Edit", json.RawMessage(`{"file_path":"src/ghp_12345678901234567890/index.go"}`), "edit")
	items, _ := prepareHandoffItems([]handoffItem{*file})
	if len(items) != 1 || len(items[0].Files) != 1 || items[0].Files[0] != "src/[redacted]/index.go" {
		t.Fatalf("unscrubbed file path: %+v", items)
	}
}

func TestHandoffLatestCommandOutranksLaterRead(t *testing.T) {
	items := []handoffItem{
		{ID: "1", Kind: handoffUser, Text: "fix auth"},
		{ID: "2", Kind: handoffCommand, Text: "go test ./auth"},
		{ID: "3", Kind: handoffAssistant, Text: strings.Repeat("x", 245)},
		{ID: "4", Kind: handoffTool, Name: "read", Text: "auth.go"},
		{ID: "5", Kind: handoffUser, Text: "status?"},
		{ID: "6", Kind: handoffAssistant, Text: "checking"},
	}
	payload, _, err := renderPortableHandoffWithOptions(items, PortableHandoffOptions{MaxBytes: 500})
	if err != nil || !strings.Contains(payload, "go test ./auth") {
		t.Fatalf("lost latest command: %v\n%s", err, payload)
	}
}

func TestCrossHarnessRemovedCompletedTargetUsesCurrentSource(t *testing.T) {
	cfg, source := seededCrossHarnessExecutorSource(t)
	store := &executorFakeStore{targets: map[string]*Instance{}}
	lifecycle := &executorFakeLifecycle{}
	deps := CrossHarnessSwitchDependencies{Store: store, Lifecycle: lifecycle, Observer: &executorFakeObserver{}, SourceOwnership: executorSourceOwnership()}
	opts := CrossHarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: "codex", Account: "work"}}
	first, err := ExecuteCrossHarnessSwitch(t.Context(), cfg, source, opts, deps)
	if err != nil || !first.TargetReady {
		t.Fatalf("initial switch: %v", err)
	}
	if _, err := ExecuteCrossHarnessSwitch(t.Context(), cfg, source, opts, deps); err != nil || lifecycle.calls != 1 {
		t.Fatalf("completed target relaunched: %v (%d calls)", err, lifecycle.calls)
	}
	delete(store.targets, first.Target.ID)
	source.SetArchivedAtThreadSafe(time.Time{})
	if err := os.WriteFile(lifecycle.plan.SourceArtifact.Path, []byte(`{"sessionId":"`+source.ClaudeSessionID+`","type":"user","message":{"role":"user","content":"new context"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ExecuteCrossHarnessSwitch(t.Context(), cfg, source, opts, deps); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(lifecycle.plan.PayloadPath)
	if err != nil || lifecycle.calls != 2 || !strings.Contains(string(data), "new context") {
		t.Fatalf("replacement did not get current context: calls=%d err=%v", lifecycle.calls, err)
	}
}

func pendingPiHandoff(t *testing.T, harness string) (*UserConfig, *Instance, CrossHarnessSwitchOptions, CrossHarnessSwitchDependencies, string) {
	t.Helper()
	cfg, source := seededCrossHarnessExecutorSource(t)
	source.Tool, source.Account, source.ClaudeSessionID = "pi", "", ""
	dir := filepath.Join(os.Getenv("HOME"), ".pi", "agent-deck", source.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"session","id":"pi-one"}`+"\n"+`{"type":"message","message":{"role":"user","content":"from Pi"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	deps := CrossHarnessSwitchDependencies{Store: &executorFakeStore{targets: map[string]*Instance{}}, Lifecycle: &executorFakeLifecycle{}, SourceOwnership: executorSourceOwnership()}
	opts := CrossHarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: harness}}
	if _, err := ExecuteCrossHarnessSwitch(t.Context(), cfg, source, opts, deps); !errors.Is(err, ErrCrossHarnessPending) {
		t.Fatalf("initial switch: %v", err)
	}
	return cfg, source, opts, deps, path
}

func TestCrossHarnessRemovedClaudeGetsNewSession(t *testing.T) {
	cfg, source, opts, deps, _ := pendingPiHandoff(t, "claude")
	lifecycle := deps.Lifecycle.(*executorFakeLifecycle)
	store := deps.Store.(*executorFakeStore)
	old := lifecycle.plan.Target
	target := store.targets[old.InstanceID]
	path := filepath.Join(GetClaudeConfigDirForInstance(target), "projects", ConvertToClaudeDirName(target.EffectiveWorkingDir()), old.SessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	transcript := `{"sessionId":"` + old.SessionID + `","type":"user","message":{"role":"user","content":"keep"}}`
	if err := os.WriteFile(path, []byte(transcript), 0o600); err != nil {
		t.Fatal(err)
	}
	target.SetStatusThreadSafe(StatusStopped)
	opts.Message = "replacement request"
	if _, err := ExecuteCrossHarnessSwitch(t.Context(), cfg, source, opts, deps); err == nil || !strings.Contains(err.Error(), "continuation request differs") {
		t.Fatalf("changed request on retained target: %v", err)
	}
	delete(store.targets, old.InstanceID)
	if _, err := ExecuteCrossHarnessSwitch(t.Context(), cfg, source, opts, deps); !errors.Is(err, ErrCrossHarnessPending) {
		t.Fatalf("removed Claude target: %v", err)
	}
	next := lifecycle.plan.Target.SessionID
	if lifecycle.calls != 2 || !IsBareClaudeSessionUUID(next) || next == old.SessionID || lifecycle.plan.NativeArgs[len(lifecycle.plan.NativeArgs)-1] != next {
		t.Fatalf("replacement identity: %+v", lifecycle.plan.Target)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != transcript {
		t.Fatalf("old transcript changed: %v", err)
	}
}

func TestCrossHarnessPiRecoversWithoutReadableHeader(t *testing.T) {
	for _, scenario := range []string{"missing", "ambiguous"} {
		t.Run(scenario, func(t *testing.T) {
			cfg, source, opts, deps, path := pendingPiHandoff(t, "codex")
			if scenario == "missing" {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(filepath.Join(filepath.Dir(path), "other.jsonl"), []byte(`{"type":"session","id":"pi-two","cwd":"`+source.ProjectPath+`"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			plan := deps.Lifecycle.(*executorFakeLifecycle).plan
			row := deps.Store.(*executorFakeStore).targets[plan.Target.InstanceID]
			snapshot := SnapshotSwitchSource(source, []*Instance{source, row}, false, false)
			preview := PreviewSwitchWithOptions(cfg, source, opts.Target, SwitchPreviewOptions{}, &snapshot)
			if preview.Refusal != nil || preview.SourceSessionID != "pi-one" || preview.LaunchPlan == nil || preview.LaunchPlan.PayloadSHA256 != plan.PayloadSHA256 {
				t.Fatalf("preview did not recover Pi identity and payload: %+v", preview.Refusal)
			}
			deps.Observer = &executorFakeObserver{}
			result, err := ExecuteCrossHarnessSwitch(t.Context(), cfg, source, opts, deps)
			if err != nil || !result.TargetReady || deps.Lifecycle.(*executorFakeLifecycle).calls != 1 {
				t.Fatalf("recover Pi source: %v", err)
			}
		})
	}
}

func TestCrossHarnessPiRefusesAmbiguousJournals(t *testing.T) {
	cfg, source, opts, deps, path := pendingPiHandoff(t, "codex")
	if err := os.WriteFile(path, []byte(`{"type":"session","id":"pi-two"}`+"\n"+`{"type":"message","message":{"role":"user","content":"other"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ExecuteCrossHarnessSwitch(t.Context(), cfg, source, opts, deps); !errors.Is(err, ErrCrossHarnessPending) {
		t.Fatalf("second conversation: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := ExecuteCrossHarnessSwitch(t.Context(), cfg, source, opts, deps); err == nil || !strings.Contains(err.Error(), "ambiguous Pi switch journals") {
		t.Fatalf("expected ambiguous recovery refusal: %v", err)
	}
	if deps.Lifecycle.(*executorFakeLifecycle).calls != 2 {
		t.Fatal("ambiguous recovery launched another target")
	}
}

func TestPiRecoveryNamesUnreadableJournal(t *testing.T) {
	cfg, source, opts, deps, path := pendingPiHandoff(t, "codex")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	journal, err := crossHarnessJournalPath(deps.Lifecycle.(*executorFakeLifecycle).plan)
	if err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(filepath.Dir(journal), "other.json")
	if err := os.WriteFile(bad, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ExecuteCrossHarnessSwitch(t.Context(), cfg, source, opts, deps); err == nil || !strings.Contains(err.Error(), bad) {
		t.Fatalf("unidentified broken journal: %v", err)
	}
}

func TestHandoffLauncherHomePrefix(t *testing.T) {
	cfg, _ := seededCrossHarnessExecutorSource(t)
	bin := filepath.Join(os.Getenv("HOME"), "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(bin, "codexw")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, command := range []string{`~/bin/codexw`, `$HOME/bin/codexw`, `"${HOME}/bin/codexw"`} {
		cfg.Codex.Command = command + ` '$HOME/foo'`
		if err := SaveUserConfig(cfg); err != nil {
			t.Fatal(err)
		}
		ClearUserConfigCache()
		launcher, err := resolveTargetHarnessLauncher(FreshTargetIdentity{Tool: "codex"})
		if err != nil || launcher.command != path || len(launcher.args) != 1 || launcher.args[0] != "$HOME/foo" {
			t.Fatalf("launcher %q: %+v, %v", command, launcher, err)
		}
	}
}
