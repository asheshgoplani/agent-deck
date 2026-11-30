package session

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"al.essio.dev/pkg/shellescape"
)

// Spawn diagnostics (the spawn-failure record, the lifecycle log and the
// ownership receipt) are written to disk and shown by `session show`. They must
// never carry the text of the user's prompt. StartWithMessage already redacted
// a prompt embedded for codex/antigravity/deepseek, but the Claude startup
// query and a replayed DeepSeek headless task reached these files verbatim.

// promptRedactionQuery has spaces and an apostrophe, so it is shell-quoted
// (and re-escaped by every bash -c wrapper) rather than appearing bare.
const promptRedactionQuery = "don't share the zebra launch plan"

// promptRedactionMarker is a fragment of the prompt that survives any level of
// shell quoting, so finding it means the prompt leaked.
const promptRedactionMarker = "zebra launch plan"

func assertNoPromptText(t *testing.T, where, got string) {
	t.Helper()
	if strings.Contains(got, promptRedactionMarker) {
		t.Errorf("%s carries the prompt text:\n%s", where, got)
	}
}

func startPathsForPromptRedaction() map[string]func(*Instance) error {
	return map[string]func(*Instance) error{
		"Start":            (*Instance).Start,
		"StartWithMessage": func(i *Instance) error { return i.StartWithMessage("reply pong") },
	}
}

// A Claude start whose tmux spawn fails (the project directory is gone) writes
// a tmux_start_failed record. The startup query must not be in it.
func TestSpawnDiagnostics_StartupQueryRedactedFromTmuxStartFailure(t *testing.T) {
	skipIfNoTmuxBinary(t)
	for name, start := range startPathsForPromptRedaction() {
		t.Run(name, func(t *testing.T) {
			home := isolatedHomeDir(t)
			installClaudeHooks(t, home)
			inst := newGuardInstance(t, home)
			inst.ID = "prompt-redact-tmuxfail"
			inst.StartupQuery = promptRedactionQuery
			t.Cleanup(func() { clearSpawnFailureRecord(inst.ID) })
			if err := os.RemoveAll(inst.ProjectPath); err != nil {
				t.Fatal(err)
			}
			if err := start(inst); err == nil || !strings.Contains(err.Error(), "failed to start tmux session") {
				_ = inst.Kill()
				t.Fatalf("precondition: the spawn must fail at tmux, got %v", err)
			}
			rec := inst.SpawnFailure()
			if rec == nil {
				t.Fatal("precondition: no spawn-failure record was written")
			}
			if rec.Reason != "tmux_start_failed" {
				t.Fatalf("precondition: Reason = %q, want tmux_start_failed", rec.Reason)
			}
			assertNoPromptText(t, "spawn-failure record command", rec.Command)
			assertNoPromptText(t, "spawn-failure record output", rec.DyingOutput)
			assertNoPromptText(t, "spawn-failure display", rec.FormatForDisplay())
			assertNoPromptText(t, "lifecycle log", readLifecycleLog(t))
			if !strings.Contains(rec.Command, "[prompt redacted]") {
				t.Errorf("record command does not mark the redacted prompt:\n%s", rec.Command)
			}
			if !strings.Contains(rec.Command, "--session-id") {
				t.Errorf("redaction dropped the rest of the command:\n%s", rec.Command)
			}
		})
	}
}

// A Claude pane that dies right after spawning is captured by the fast-death
// watcher, and the ownership receipt is claimed at spawn. Neither may carry the
// startup query. The wrapper keeps the real claude binary out of the test: the
// agent command becomes sh's ignored positional arguments.
func TestSpawnDiagnostics_StartupQueryRedactedFromFastDeathAndReceipt(t *testing.T) {
	skipIfNoTmuxBinary(t)
	// No message: a pane that dies at once never shows the composer a
	// post-start send waits for.
	for name, start := range map[string]func(*Instance) error{
		"Start":            (*Instance).Start,
		"StartWithMessage": func(i *Instance) error { return i.StartWithMessage("") },
	} {
		t.Run(name, func(t *testing.T) {
			home := isolatedHomeDir(t)
			installClaudeHooks(t, home)
			inst := newGuardInstance(t, home)
			inst.ID = "prompt-redact-fastdeath-" + strings.ToLower(name)
			inst.StartupQuery = promptRedactionQuery
			inst.Wrapper = "sh -c 'echo prompt-redact-dying; sleep 1; exit 7' {command}"
			t.Cleanup(func() { clearSpawnFailureRecord(inst.ID) })
			if err := start(inst); err != nil {
				t.Fatalf("start: %v", err)
			}
			defer func() { _ = inst.Kill() }()

			if receipt, err := ownershipStore().Load(inst.ID); err == nil && receipt != nil {
				assertNoPromptText(t, "ownership receipt command", receipt.Command)
			}

			var rec *SpawnFailureRecord
			deadline := time.Now().Add(10 * time.Second)
			for time.Now().Before(deadline) {
				if rec = inst.SpawnFailure(); rec != nil && rec.Reason == "spawn_died_fast" {
					break
				}
				time.Sleep(150 * time.Millisecond)
			}
			if rec == nil || rec.Reason != "spawn_died_fast" {
				t.Fatalf("precondition: no spawn_died_fast record within the deadline, got %+v", rec)
			}
			assertNoPromptText(t, "fast-death record command", rec.Command)
			assertNoPromptText(t, "fast-death display", rec.FormatForDisplay())
			if !strings.Contains(rec.Command, "[prompt redacted]") {
				t.Errorf("record command does not mark the redacted prompt:\n%s", rec.Command)
			}
		})
	}
}

// A plain Start() of a DeepSeek headless session replays its recorded task as
// a positional argument. That replay is the user's prompt and must not reach
// the spawn-failure record.
func TestSpawnDiagnostics_DeepSeekReplayedTaskRedactedFromTmuxStartFailure(t *testing.T) {
	skipIfNoTmuxBinary(t)
	fake := fakeDshPath(t)
	isolatedHomeDir(t)
	workspace := filepath.Join(t.TempDir(), "gone")
	t.Setenv("DSH_HOME", "")
	withConfig(t, &UserConfig{DeepSeek: DeepSeekSettings{
		Command:   fake,
		ConfigDir: filepath.Join(t.TempDir(), ".dsh"),
		Profile:   "headless",
	}})

	inst := NewInstanceWithTool("deepseek-prompt-redact", workspace, "deepseek")
	inst.DeepSeekTask = promptRedactionQuery
	t.Cleanup(func() { clearSpawnFailureRecord(inst.ID) })

	if err := inst.Start(); err == nil || !strings.Contains(err.Error(), "failed to start tmux session") {
		_ = inst.Kill()
		t.Fatalf("precondition: the spawn must fail at tmux, got %v", err)
	}
	rec := inst.SpawnFailure()
	if rec == nil {
		t.Fatal("precondition: no spawn-failure record was written")
	}
	assertNoPromptText(t, "spawn-failure record command", rec.Command)
	assertNoPromptText(t, "lifecycle log", readLifecycleLog(t))
	if !strings.Contains(rec.Command, "[prompt redacted]") {
		t.Errorf("record command does not mark the redacted prompt:\n%s", rec.Command)
	}
}

// The redaction must not depend on how a wrapper quotes the command: a wrapper
// may put {command} inside double quotes (escaped with \ " $ `), splice it
// right before a redirect, or add arguments after it, and a query may start
// with a dash. The record, its display and the lifecycle log must still not
// carry the query, and the rest of the command must stay readable.
func TestSpawnDiagnostics_StartupQueryRedactedUnderAnyWrapper(t *testing.T) {
	skipIfNoTmuxBinary(t)
	cases := []struct{ name, wrapper, query string }{
		{"double-quoted wrapper", `bash -lc "{command}"`, promptRedactionQuery},
		{"double-quoted wrapper, shell characters", `bash -lc "{command}"`, "cost of $HOME \"quoted\" `zebra launch plan` \\ end"},
		{"redirect right after the command", `{command}>/dev/null`, promptRedactionQuery},
		{"arguments after the command, dash query", `nice {command} --x`, "-v zebra launch plan"},
		{"single word", `bash -lc "{command}"`, "zebra launch plan"},
	}
	for _, c := range cases {
		for name, start := range startPathsForPromptRedaction() {
			t.Run(c.name+"/"+name, func(t *testing.T) {
				home := isolatedHomeDir(t)
				installClaudeHooks(t, home)
				inst := newGuardInstance(t, home)
				inst.ID = "prompt-redact-wrapper"
				inst.Wrapper = c.wrapper
				inst.StartupQuery = c.query
				t.Cleanup(func() { clearSpawnFailureRecord(inst.ID) })
				if err := os.RemoveAll(inst.ProjectPath); err != nil {
					t.Fatal(err)
				}
				if err := start(inst); err == nil || !strings.Contains(err.Error(), "failed to start tmux session") {
					_ = inst.Kill()
					t.Fatalf("precondition: the spawn must fail at tmux, got %v", err)
				}
				rec := inst.SpawnFailure()
				if rec == nil || rec.Reason != "tmux_start_failed" {
					t.Fatalf("precondition: want a tmux_start_failed record, got %+v", rec)
				}
				assertNoPromptText(t, "spawn-failure record command", rec.Command)
				assertNoPromptText(t, "spawn-failure record output", rec.DyingOutput)
				assertNoPromptText(t, "spawn-failure display", rec.FormatForDisplay())
				assertNoPromptText(t, "lifecycle log", readLifecycleLog(t))
				if !strings.Contains(rec.Command, "[prompt redacted]") || !strings.Contains(rec.Command, "--session-id") {
					t.Errorf("record command should keep the command and mark the prompt:\n%s", rec.Command)
				}
			})
		}
	}
}

// A pane that prints its own arguments, as a tool echoing its startup prompt
// would, dies at once. The captured pane output (DyingOutput) is persisted in
// the record, the display and the log; it must not carry the prompt either.
func TestSpawnDiagnostics_FastDeathPaneOutputRedactsPrompt(t *testing.T) {
	skipIfNoTmuxBinary(t)
	home := isolatedHomeDir(t)
	installClaudeHooks(t, home)
	inst := newGuardInstance(t, home)
	inst.ID = "prompt-redact-pane-output"
	inst.StartupQuery = promptRedactionQuery
	inst.Wrapper = `sh -c 'echo prompt-redact-dying; for a; do echo "arg: $a"; done; sleep 1; exit 7' sh {command}`
	t.Cleanup(func() { clearSpawnFailureRecord(inst.ID) })
	if err := inst.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer func() { _ = inst.Kill() }()

	var rec *SpawnFailureRecord
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if rec = inst.SpawnFailure(); rec != nil && rec.Reason == "spawn_died_fast" {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if rec == nil || rec.Reason != "spawn_died_fast" {
		t.Fatalf("precondition: no spawn_died_fast record within the deadline, got %+v", rec)
	}
	if !strings.Contains(rec.DyingOutput, "prompt-redact-dying") {
		t.Fatalf("precondition: the pane output was not captured:\n%s", rec.DyingOutput)
	}
	assertNoPromptText(t, "fast-death record output", rec.DyingOutput)
	assertNoPromptText(t, "fast-death record command", rec.Command)
	assertNoPromptText(t, "fast-death display", rec.FormatForDisplay())
	assertNoPromptText(t, "lifecycle log", readLifecycleLog(t))
}

// The diagnostic sinks are the last line of defence: whatever path hands them
// a command or an error that still carries the prompt, in any quoting, the
// prompt must not reach the record or the lifecycle log.
func TestSpawnDiagnostics_SinksWithholdPromptInAnyQuoting(t *testing.T) {
	withTempHome(t)
	inst := &Instance{ID: "prompt-redact-sink", Title: "t", Tool: "claude", StartupQuery: promptRedactionQuery}
	t.Cleanup(func() { clearSpawnFailureRecord(inst.ID) })

	agent := `exec claude --session-id "abc" ` + shellescape.Quote(promptRedactionQuery)
	doubleQuoted := `bash -lc "` + doubleQuoteEscaper.Replace(agent) + `"`
	backslashStyle := "sh -c '" + strings.ReplaceAll(agent, "'", `'\''`) + "'"
	for name, command := range map[string]string{
		"bare":              agent,
		"double-quoted":     "bash -c " + shellescape.Quote(doubleQuoted),
		"backslash style":   backslashStyle,
		"redirect after it": agent + ">/dev/null",
		"inside a subshell": "(" + agent + ")",
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(command, promptRedactionMarker) {
				t.Fatalf("precondition: fixture lost the prompt: %s", command)
			}
			inst.recordPrepareFailure(command, errors.New("wrapper failed near "+command))
			rec := inst.SpawnFailure()
			if rec == nil {
				t.Fatal("precondition: no prepare_failed record written")
			}
			assertNoPromptText(t, "prepare-failure record command", rec.Command)
			assertNoPromptText(t, "prepare-failure record output", rec.DyingOutput)

			inst.recordTmuxStartFailure(command, errors.New("tmux failed: "+command))
			rec = inst.SpawnFailure()
			if rec == nil {
				t.Fatal("precondition: no tmux_start_failed record written")
			}
			assertNoPromptText(t, "tmux-failure record command", rec.Command)
			assertNoPromptText(t, "tmux-failure record output", rec.DyingOutput)
			assertNoPromptText(t, "lifecycle log", readLifecycleLog(t))
		})
	}
}

// A short query that also names a word of the command is replaced only where
// it stands as the prompt: the rest of the command stays as it was.
func TestSpawnDiagnostics_ShortStartupQueryRedactsOnlyThePrompt(t *testing.T) {
	skipIfNoTmuxBinary(t)
	for _, query := range []string{"exec", "x"} {
		t.Run(query, func(t *testing.T) {
			home := isolatedHomeDir(t)
			installClaudeHooks(t, home)
			inst := newGuardInstance(t, home)
			inst.ID = "prompt-redact-short"
			inst.StartupQuery = query
			t.Cleanup(func() { clearSpawnFailureRecord(inst.ID) })
			if err := os.RemoveAll(inst.ProjectPath); err != nil {
				t.Fatal(err)
			}
			if err := inst.Start(); err == nil {
				_ = inst.Kill()
				t.Fatal("precondition: the spawn must fail at tmux")
			}
			rec := inst.SpawnFailure()
			if rec == nil {
				t.Fatal("precondition: no record written")
			}
			if !strings.HasSuffix(rec.Command, ` '[prompt redacted]'`) {
				t.Errorf("the prompt is not the redacted word:\n%s", rec.Command)
			}
			if !strings.Contains(rec.Command, "exec ") || !strings.Contains(rec.Command, "--session-id") {
				t.Errorf("redaction changed the rest of the command:\n%s", rec.Command)
			}
		})
	}
}
