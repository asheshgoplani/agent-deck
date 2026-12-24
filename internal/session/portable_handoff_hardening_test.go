package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHandoffTurnsNeverCarryNestedToolResults(t *testing.T) {
	blocks := `[{"type":"text","text":"the question"},{"type":"tool_result","content":"LEAKED OUTPUT"},{"type":"web_result","text":"LEAKED OUTPUT"}]`
	pi := extractPiHandoffItems([]byte(`{"type":"message","id":"u","message":{"role":"user","content":` + blocks + `}}`))
	generic := newHandoffStreamParser()
	parseGenericJSONL([]byte(`{"role":"user","content":`+blocks+`}`), generic)
	for name, items := range map[string][]handoffItem{"pi": pi, "generic": generic.items} {
		payload, _, err := renderPortableHandoffWithOptions(items, PortableHandoffOptions{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(payload, "the question") || strings.Contains(payload, "LEAKED") {
			t.Errorf("%s handoff = %q, want the question without tool output", name, payload)
		}
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	db := filepath.Join(filepath.Dir(openCodeStorageDir(home)), "opencode.db")
	writeSQLiteTestDB(t, db,
		`CREATE TABLE session_v2 (id TEXT PRIMARY KEY)`,
		`CREATE TABLE session_message (id TEXT, session_id TEXT, type TEXT, seq INTEGER, time_created INTEGER, data TEXT)`,
		`INSERT INTO session_v2 VALUES ('ses_1')`,
		`INSERT INTO session_message VALUES ('m1', 'ses_1', 'user', 1, 1, '{"content":`+blocks+`}')`,
	)
	// opencode2 stores its sessions the same way.
	inst := &Instance{ID: "oc", Title: "oc", ProjectPath: t.TempDir(), Tool: "opencode2", OpenCodeSessionID: "ses_1"}
	payload := string(exportFixture(t, inst, ContextExportOptions{}).Payload)
	if !strings.Contains(payload, "the question") || strings.Contains(payload, "LEAKED") {
		t.Errorf("OpenCode handoff = %q, want the question without tool output", payload)
	}
}

func TestValidateExactSessionIDRejectsRelativeComponents(t *testing.T) {
	for _, id := range []string{".", "..", "/", "a/b", "../x"} {
		if validateExactSessionID(id) == nil {
			t.Errorf("session ID %q accepted", id)
		}
	}
	if _, _, _, err := exactOMPSessionFile(&Instance{ID: "..", Tool: "omp"}); err == nil || !strings.Contains(err.Error(), "invalid omp instance ID") {
		t.Errorf("omp instance ID .. = %v, want it refused", err)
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
	items := []handoffItem{{ID: "u", Kind: handoffUser, Text: "use " + aws}, {ID: "a", Kind: handoffAssistant, Text: "ok redis://:hunter2@h"}}
	payload, _, err := renderPortableHandoffWithOptions(items, PortableHandoffOptions{})
	if err != nil || strings.Contains(payload, aws) || strings.Contains(payload, "hunter2") {
		t.Errorf("handoff turns keep secrets: %q, %v", payload, err)
	}
}

func crushFixture(t *testing.T, dir string, extra ...string) string {
	t.Helper()
	path := filepath.Join(dir, "crush.db")
	writeSQLiteTestDB(t, path, append([]string{
		`CREATE TABLE sessions (id TEXT PRIMARY KEY, parent_session_id TEXT, updated_at INTEGER)`,
		`CREATE TABLE messages (session_id TEXT, role TEXT, parts TEXT)`,
		`INSERT INTO sessions VALUES ('s1', NULL, 1700000100)`,
		`INSERT INTO messages VALUES ('s1', 'user', '[{"type":"text","data":{"text":"stored question"}}]')`,
	}, extra...)...)
	return path
}

func TestHandoffReadersRefuseSymlinkedParents(t *testing.T) {
	outside := t.TempDir()
	crushFixture(t, outside)
	inst := &Instance{ID: "c", Title: "c", Tool: "crush", ProjectPath: t.TempDir()}
	if err := os.Symlink(outside, filepath.Join(inst.ProjectPath, ".crush")); err != nil {
		t.Fatal(err)
	}
	if _, err := exportCrushContext(inst, "s1", 0, "", false); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("Crush read through a symlinked .crush: %v", err)
	}
	root := t.TempDir()
	artifact := filepath.Join(t.TempDir(), "session")
	if err := os.MkdirAll(artifact, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artifact, "context.jsonl"), []byte(`{"role":"user","content":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(artifact), filepath.Join(root, "sessions", "project")); err != nil {
		t.Fatal(err)
	}
	if dir, err := findExactSessionDir(root, "session", []string{"context.jsonl"}); err == nil || errors.Is(err, errNoExactContextArtifact) {
		t.Errorf("session directory through a symlink = %q, %v; want a refusal", dir, err)
	}
	// The configured root itself may be a link.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if db, err := openHandoffSQLite(link, filepath.Join(link, "crush.db")); err != nil {
		t.Errorf("symlinked root refused: %v", err)
	} else {
		_ = db.Close()
	}
}

func TestHandoffStoreReadIsBoundedAndLeavesNoTrace(t *testing.T) {
	inst := &Instance{ID: "c", Title: "c", Tool: "crush", ProjectPath: t.TempDir()}
	dir := filepath.Join(inst.ProjectPath, ".crush")
	crushFixture(t, dir, `PRAGMA journal_mode=WAL`)
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Lstat(filepath.Join(dir, "crush.db"+suffix)); err == nil {
			t.Fatalf("fixture kept its %s file", suffix)
		}
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	export, err := exportCrushContext(inst, "s1", 0, "", false)
	if err != nil || !strings.Contains(string(export.Payload), "stored question") {
		t.Fatalf("read of an idle WAL store in a read-only directory: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Errorf("read left side files: %v, %v", entries, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Turns that a running harness has only in its write-ahead log count too.
	live, err := sql.Open("sqlite", filepath.Join(dir, "crush.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	if _, err := live.Exec(`INSERT INTO messages VALUES ('s1', 'user', '[{"type":"text","data":{"text":"live question"}}]')`); err != nil {
		t.Fatal(err)
	}
	if export, err = exportCrushContext(inst, "s1", 0, "", false); err != nil || !strings.Contains(string(export.Payload), "live question") {
		t.Errorf("read beside a live writer missed its latest turn: %v", err)
	}
	if _, err := live.Exec(`INSERT INTO messages VALUES ('s1', 'user', zeroblob(?))`, maxReadableContextArtifactBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, err := exportCrushContext(inst, "s1", 0, "", false); err == nil || !strings.Contains(err.Error(), "safety limit") {
		t.Errorf("oversized conversation = %v, want the size limit", err)
	}
}

func TestHandoffRootsFromEnvironment(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("KIMI_SHARE_DIR", "relative/kimi")
	t.Setenv("CURSOR_DATA_DIR", "relative/cursor")
	for _, root := range append(candidateKimiRoots(), cursorProjectDataRoots()...) {
		if !filepath.IsAbs(root) {
			t.Errorf("relative root %q accepted", root)
		}
	}
	// Glob characters in a configured root are part of its name.
	root := filepath.Join(home, "k[1]*")
	dir := filepath.Join(root, "sessions", "p", "id")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "context.jsonl"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := findExactSessionDir(root, "id", []string{"context.jsonl"}); err != nil || got != dir {
		t.Errorf("session under %q = %q, %v", root, got, err)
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

func TestPlanCommandKeepsTrailingNewlinesOfTheRequest(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	stubTargetLookPath(t)
	project := t.TempDir()
	plan, err := BuildFreshTargetLaunchPlan(syntheticTransferExport("claude"), FreshTargetLaunchOptions{
		TargetHarness: "gemini", TargetProjectPath: project, CurrentPrompt: "do it\n\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := string(plan.Prompt)
	script := filepath.Join(home, "harness.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nfor last; do :; done\nprintf %s \"$last\" > \""+home+"/got\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	plan.NativeCommand, plan.NativeArgs = script, nil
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

func TestExecuteCrossHarnessSwitch_StoppedTargetStartsOver(t *testing.T) {
	cfg, source := seededCrossHarnessExecutorSource(t)
	stubTargetLookPath(t)
	store := &executorFakeStore{targets: map[string]*Instance{}}
	lifecycle := &executorFakeLifecycle{err: errors.New("composer never became ready")}
	deps := CrossHarnessSwitchDependencies{Store: store, Lifecycle: lifecycle, Observer: &executorFakeObserver{}, SourceOwnership: executorSourceOwnership()}
	opts := CrossHarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: "crush"}}
	result, err := ExecuteCrossHarnessSwitch(context.Background(), cfg, source, opts, deps)
	if !errors.Is(err, ErrCrossHarnessPending) || !strings.Contains(err.Error(), "session stop "+result.Target.ID) || !strings.Contains(err.Error(), source.ID) || !strings.Contains(err.Error(), "composer never became ready") {
		t.Fatalf("first switch: %v, want pending with the way to start over", err)
	}
	store.targets[result.Target.ID].SetStatusThreadSafe(StatusStopped)
	lifecycle.err = nil
	opts.Message = "a different request"
	result, err = ExecuteCrossHarnessSwitch(context.Background(), cfg, source, opts, deps)
	if err != nil || !result.TargetReady || lifecycle.calls != 2 {
		t.Fatalf("switch after stopping the target = %+v, %v (launches %d), want ready after a second launch", result, err, lifecycle.calls)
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

func TestObserveTargetWaitsForSetupMenus(t *testing.T) {
	now := time.Now()
	target := &Instance{ID: "t", Tool: "gemini", ProjectPath: "/p"}
	for _, waiting := range []bool{true, false} {
		reader := CrossHarnessTargetEvidenceReader{
			ReadHookStatus: func(string) (*HookStatus, time.Time, error) { return nil, time.Time{}, fmt.Errorf("none") },
			ProcessAlive:   func(*Instance) (bool, error) { return true, nil },
			AwaitingSetup:  func(*Instance) bool { return waiting },
		}
		_, ready := observeCrossHarnessEvidence(now, target, FreshTargetIdentity{InstanceID: "t", Tool: "gemini"}, now.Add(-time.Second), reader)
		if ready == waiting {
			t.Errorf("ready = %v with a setup menu open = %v", ready, waiting)
		}
	}
}
