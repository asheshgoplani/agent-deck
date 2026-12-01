package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"al.essio.dev/pkg/shellescape"
	"golang.org/x/text/unicode/norm"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/procowner"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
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
			if !strings.Contains(rec.Command, spawnPromptCutMarker) {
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
			if !strings.Contains(rec.Command, spawnPromptCutMarker) {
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
	if !strings.Contains(rec.Command, spawnPromptCutMarker) {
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
				if !strings.Contains(rec.Command, spawnPromptCutMarker) || !strings.Contains(rec.Command, "--session-id") {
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

// A short query that also names a word of the command is replaced as the last
// argument and cut wherever else it stands as a word (that text is the
// prompt's text too), and every other word of the command stays.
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
			if !strings.HasSuffix(rec.Command, " "+spawnPromptRedactedMarker) {
				t.Errorf("the prompt is not the redacted word:\n%s", rec.Command)
			}
			if !strings.Contains(rec.Command, "claude") || !strings.Contains(rec.Command, "--session-id") {
				t.Errorf("redaction changed the rest of the command:\n%s", rec.Command)
			}
			asWord := regexp.MustCompile(`(^|[^\pL\pN])` + regexp.QuoteMeta(query) + `($|[^\pL\pN])`)
			if rest := strings.ReplaceAll(rec.Command, spawnPromptCutMarker, ""); asWord.MatchString(rest) {
				t.Errorf("the query still stands as a word in the command:\n%s", rec.Command)
			}
		})
	}
}

// foldRunes cuts s into lines of at most width runes, as a terminal or a TUI
// composer wraps an echoed prompt.
func foldRunes(s string, width int) []string {
	runes := []rune(s)
	var lines []string
	for len(runes) > width {
		lines = append(lines, string(runes[:width]))
		runes = runes[width:]
	}
	return append(lines, string(runes))
}

// A tool may echo its prompt wrapped across lines, upper-cased or with
// punctuation around its words. Error text and pane output are persisted in
// the spawn-failure record and the lifecycle log, so no piece of such an echo
// may reach them, while the lines around it must stay.
func TestSpawnDiagnostics_WrappedPromptEchoIsWithheld(t *testing.T) {
	withTempHome(t)
	const (
		cjkPrompt   = "東京の倉庫にある在庫を全部来週の月曜日までに大阪へ移して"
		shortWords  = "my pin is 123 ok do it now so we can go to the bar at 5 pm"
		tokenPrompt = "fetch https://example.invalid/ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789abcdefghijklmnopqrstuvwxyz and sum it"
	)
	cases := []struct {
		name, prompt string
		echo         []string
	}{
		{"folded at 11 columns", promptRedactionQuery, foldRunes(promptRedactionQuery, 11)},
		{"CJK prompt folded at 7 runes", cjkPrompt, foldRunes(cjkPrompt, 7)},
		{"short words folded at 12 columns", shortWords, foldRunes(shortWords, 12)},
		{"long token folded at 40 columns", tokenPrompt, foldRunes(tokenPrompt, 40)},
		{"upper-cased echo", promptRedactionQuery, []string{"> " + strings.ToUpper(promptRedactionQuery)}},
		{"punctuation around the words", promptRedactionQuery, []string{"> don't, share: the ZEBRA launch-plan!"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inst := &Instance{ID: "prompt-redact-wrapped", Title: "t", Tool: "claude", StartupQuery: tc.prompt}
			t.Cleanup(func() { clearSpawnFailureRecord(inst.ID) })
			errText := "wrapper failed before start\n" + strings.Join(tc.echo, "\n") + "\nexit status 7"
			for sink, record := range map[string]func(){
				"prepare": func() { inst.recordPrepareFailure("bash -c true", errors.New(errText)) },
				"tmux":    func() { inst.recordTmuxStartFailure("bash -c true", errors.New(errText)) },
			} {
				record()
				rec := inst.SpawnFailure()
				if rec == nil {
					t.Fatalf("%s: precondition: no record written", sink)
				}
				persisted := rec.DyingOutput + "\n" + rec.FormatForDisplay() + "\n" + readLifecycleLog(t)
				for _, line := range tc.echo {
					if piece := strings.TrimSpace(line); piece != "" && strings.Contains(persisted, piece) {
						t.Errorf("%s: a piece of the echoed prompt %q was persisted:\n%s", sink, piece, rec.DyingOutput)
					}
				}
				for _, keep := range []string{"wrapper failed before start", "exit status 7"} {
					if !strings.Contains(rec.DyingOutput, keep) {
						t.Errorf("%s: the unrelated line %q was withheld:\n%s", sink, keep, rec.DyingOutput)
					}
				}
			}
		})
	}
}

// A launch message shares common words with ordinary error lines. Those lines
// are the reason the diagnostic exists and must not be withheld for sharing a
// single word with the prompt.
func TestSpawnDiagnostics_UnrelatedErrorLinesSurvive(t *testing.T) {
	withTempHome(t)
	const message = "Investigate why the claude command fails with a permission error, check the config file and report what you found. Do not push."
	inst := &Instance{ID: "prompt-redact-overredact", Title: "t", Tool: "claude", StartupQuery: message}
	t.Cleanup(func() { clearSpawnFailureRecord(inst.ID) })
	lines := []string{
		"No such file or directory",
		"Error: EACCES: permission denied, open '/srv/app/settings.json'",
		"/bin/sh: 1: helper: Permission denied",
		"error: could not read config",
	}
	inst.recordPrepareFailure("bash -c true", errors.New(strings.Join(lines, "\n")))
	rec := inst.SpawnFailure()
	if rec == nil {
		t.Fatal("precondition: no record written")
	}
	for _, line := range lines {
		if !strings.Contains(rec.DyingOutput, line) {
			t.Errorf("the unrelated line %q was withheld:\n%s", line, rec.DyingOutput)
		}
	}
}

// A command that carries the prompt both as the last argument and earlier (an
// option value) must not keep the earlier copy once the last one is cut out.
func TestSpawnDiagnostics_PromptEarlierInCommandIsWithheld(t *testing.T) {
	withTempHome(t)
	inst := &Instance{ID: "prompt-redact-twice", Title: "t", Tool: "claude", StartupQuery: promptRedactionQuery}
	t.Cleanup(func() { clearSpawnFailureRecord(inst.ID) })
	quoted := shellescape.Quote(promptRedactionQuery)
	command := `exec claude --append-system-prompt ` + quoted + ` --session-id "abc" ` + quoted
	inst.recordPrepareFailure(command, errors.New("wrapper failed"))
	rec := inst.SpawnFailure()
	if rec == nil {
		t.Fatal("precondition: no prepare_failed record written")
	}
	assertNoPromptText(t, "prepare-failure record command", rec.Command)
	inst.recordTmuxStartFailure(command, errors.New("tmux failed"))
	rec = inst.SpawnFailure()
	if rec == nil {
		t.Fatal("precondition: no tmux_start_failed record written")
	}
	assertNoPromptText(t, "tmux-failure record command", rec.Command)
	assertNoPromptText(t, "lifecycle log", readLifecycleLog(t))
}

// A pane that prints the end of its last argument folded at 3 columns, as a
// narrow terminal wraps an echoed prompt, dies at once. Read with the line
// breaks and punctuation taken out, the record, its display and the lifecycle
// log must not spell the prompt.
func TestSpawnDiagnostics_FastDeathWrappedPaneOutputRedactsPrompt(t *testing.T) {
	skipIfNoTmuxBinary(t)
	home := isolatedHomeDir(t)
	installClaudeHooks(t, home)
	inst := newGuardInstance(t, home)
	inst.ID = "prompt-redact-pane-wrapped"
	inst.StartupQuery = promptRedactionQuery
	inst.Wrapper = `sh -c 'echo prompt-redact-dying; for a; do last=$a; done; printf "%s\n" "$last" | tail -c 60 | fold -w 3; sleep 1; exit 7' sh {command}`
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
	lettersOnly := func(s string) string {
		return strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' {
				return r
			}
			return -1
		}, strings.ToLower(s))
	}
	for where, got := range map[string]string{
		"fast-death record output": rec.DyingOutput,
		"fast-death display":       rec.FormatForDisplay(),
		"lifecycle log":            readLifecycleLog(t),
	} {
		if strings.Contains(lettersOnly(got), "zebralaunchplan") {
			t.Errorf("%s spells the wrapped prompt:\n%s", where, got)
		}
	}
}

// promptRedactionMessage is a StartWithMessage prompt. It carries the marker,
// so finding the marker after a failed start means the message leaked.
const promptRedactionMessage = "relay the zebra launch plan to the ops team"

// A StartWithMessage whose tmux start fails with an error that quotes the
// message: the error text is the record's output and the lifecycle reason, so
// it must be redacted with the message as well as the startup query. The
// project directory is named after the message and removed, and the tmux
// start error names that directory.
func TestSpawnDiagnostics_StartWithMessageTmuxFailureErrorWithholdsMessage(t *testing.T) {
	skipIfNoTmuxBinary(t)
	home := isolatedHomeDir(t)
	installClaudeHooks(t, home)
	projectPath := filepath.Join(home, promptRedactionMessage)
	if err := os.MkdirAll(projectPath, 0o755); err != nil {
		t.Fatal(err)
	}
	inst := NewInstanceWithTool("guard-test", projectPath, "claude")
	inst.ClaudeSessionID = ""
	inst.ID = "prompt-redact-msg-tmuxfail"
	t.Cleanup(func() { clearSpawnFailureRecord(inst.ID) })
	if err := os.RemoveAll(projectPath); err != nil {
		t.Fatal(err)
	}

	err := inst.StartWithMessage(promptRedactionMessage)
	if err == nil {
		_ = inst.Kill()
		t.Fatal("precondition: the spawn must fail at tmux")
	}
	if !strings.Contains(err.Error(), "failed to start tmux session") || !errorWithheldPromptLine(err) {
		t.Fatalf("precondition: the tmux start error must quote the message, got %v", err)
	}
	assertNoPromptText(t, "returned error", err.Error())
	rec := inst.SpawnFailure()
	if rec == nil || rec.Reason != "tmux_start_failed" {
		t.Fatalf("precondition: no tmux_start_failed record, got %+v", rec)
	}
	assertNoPromptText(t, "tmux-failure record command", rec.Command)
	assertNoPromptText(t, "tmux-failure record output", rec.DyingOutput)
	assertNoPromptText(t, "tmux-failure display", rec.FormatForDisplay())
	assertNoPromptText(t, "lifecycle log", readLifecycleLog(t))
	if !strings.Contains(rec.DyingOutput, spawnPromptWithheldLine) {
		t.Errorf("record output does not mark the withheld error line:\n%s", rec.DyingOutput)
	}
}

// A StartWithMessage on a sandboxed session whose container setup fails with
// output that quotes the message (a stub docker, first on PATH, fails the image
// pull that way). The prepare_failed record and the lifecycle log must not
// carry the message.
func TestSpawnDiagnostics_StartWithMessagePrepareFailureErrorWithholdsMessage(t *testing.T) {
	home := isolatedHomeDir(t)
	installClaudeHooks(t, home)
	bin := t.TempDir()
	stub := "#!/bin/sh\n" +
		"case \"$1\" in\n" +
		"info) echo 27.0.0; exit 0 ;;\n" +
		"pull) echo \"pull failed while asked to " + promptRedactionMessage + "\" >&2; exit 1 ;;\n" +
		"*) exit 1 ;;\n" +
		"esac\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	inst := newGuardInstance(t, home)
	inst.ID = "prompt-redact-msg-prepfail"
	inst.Sandbox = &SandboxConfig{Enabled: true, Image: "example/prompt-redact:latest"}
	t.Cleanup(func() { clearSpawnFailureRecord(inst.ID) })

	err := inst.StartWithMessage(promptRedactionMessage)
	if err == nil {
		_ = inst.Kill()
		t.Fatal("precondition: the sandbox setup must fail")
	}
	if !errorWithheldPromptLine(err) {
		t.Fatalf("precondition: the prepare error must quote the message, got %v", err)
	}
	assertNoPromptText(t, "returned error", err.Error())
	rec := inst.SpawnFailure()
	if rec == nil || rec.Reason != "prepare_failed" {
		t.Fatalf("precondition: no prepare_failed record, got %+v", rec)
	}
	assertNoPromptText(t, "prepare-failure record command", rec.Command)
	assertNoPromptText(t, "prepare-failure record output", rec.DyingOutput)
	assertNoPromptText(t, "prepare-failure display", rec.FormatForDisplay())
	assertNoPromptText(t, "lifecycle log", readLifecycleLog(t))
	if !strings.Contains(rec.DyingOutput, spawnPromptWithheldLine) {
		t.Errorf("record output does not mark the withheld error line:\n%s", rec.DyingOutput)
	}
}

// A StartWithMessage whose pane pid cannot be read, while the session is
// there, writes an unverified-spawn ownership receipt whose note is the probe
// error. When that error quotes the message, neither the receipt nor the
// lifecycle log may carry it. Codex takes the message as its last argument, so
// the start does not wait to type it.
func TestSpawnDiagnostics_StartWithMessageOwnershipErrorWithholdsMessage(t *testing.T) {
	skipIfNoTmuxBinary(t)
	home := isolatedHomeDir(t)
	prevPanePID, prevProbe := ownershipPanePID, ownershipSessionProbe
	ownershipPanePID = func(*tmux.Session) (int, error) {
		return 0, errors.New("list-panes failed near " + promptRedactionMessage)
	}
	ownershipSessionProbe = func(*tmux.Session) (bool, error) { return true, nil }
	t.Cleanup(func() { ownershipPanePID, ownershipSessionProbe = prevPanePID, prevProbe })

	projectPath := filepath.Join(home, "codex-project")
	if err := os.MkdirAll(projectPath, 0o755); err != nil {
		t.Fatal(err)
	}
	inst := NewInstanceWithTool("prompt-redact-msg-owner", projectPath, "codex")
	inst.ID = "prompt-redact-msg-owner"
	inst.Command = "codex"
	inst.Wrapper = "sh -c 'sleep 30' sh {command}"
	t.Cleanup(func() {
		_ = inst.Kill()
		_ = inst.AbandonOwnership()
		clearSpawnFailureRecord(inst.ID)
	})

	if err := inst.StartWithMessage(promptRedactionMessage); err != nil {
		t.Fatalf("start: %v", err)
	}
	status := inst.OwnershipStatus()
	if status.LoadErr != nil {
		t.Fatalf("load receipt: %v", status.LoadErr)
	}
	if status.Receipt == nil || status.Receipt.State != procowner.StateUnverifiedSpawn {
		t.Fatalf("precondition: no unverified-spawn receipt, got %+v", status.Receipt)
	}
	if !strings.Contains(status.Receipt.Note, "pane pid unreadable while the session exists") {
		t.Fatalf("precondition: the receipt note is not the probe failure: %q", status.Receipt.Note)
	}
	assertNoPromptText(t, "ownership receipt note", status.Receipt.Note)
	if !strings.Contains(status.Receipt.Note, spawnPromptWithheldLine) {
		t.Errorf("receipt note does not mark the withheld error text: %q", status.Receipt.Note)
	}
	assertNoPromptText(t, "ownership receipt command", status.Receipt.Command)
	assertNoPromptText(t, "lifecycle log", readLifecycleLog(t))
}

// errorWithheldPromptLine reports whether err's text has a line withheld for
// the prompt: the precondition that the failure quoted the prompt. The raw
// error is not reachable through the redacted error's chain, so the withheld
// marker is what shows the redaction ran on a prompt-carrying error.
func errorWithheldPromptLine(err error) bool {
	return err != nil && strings.Contains(err.Error(), spawnPromptWithheldLine)
}

// captureDebugLog points every component logger (the session layer's and the
// tmux package's) at a debug.log in a temp dir for the test and returns a
// reader for it.
func captureDebugLog(t *testing.T) func() string {
	t.Helper()
	dir := t.TempDir()
	logging.Shutdown()
	logging.Init(logging.Config{Debug: true, LogDir: dir, Level: "debug", Format: "json"})
	t.Cleanup(func() { logging.Shutdown(); logging.Init(logging.Config{}) })
	return func() string {
		data, err := os.ReadFile(filepath.Join(dir, "debug.log"))
		if err != nil && !os.IsNotExist(err) {
			t.Fatalf("read debug log: %v", err)
		}
		return string(data)
	}
}

// A spawn whose tmux start fails logs the failure in the debug log: the tmux
// layer logs the refused working directory with its error, and on a restart
// the session layer logs the error (restart_start_failed). The project
// directory is named after the prompt and removed, so the error quotes the
// prompt, and these failure lines must not carry it.
func TestSpawnDiagnostics_TmuxStartFailureDebugLogWithholdsPrompt(t *testing.T) {
	skipIfNoTmuxBinary(t)
	for name, tc := range map[string]struct {
		query string
		run   func(*Instance) error
		want  string
	}{
		"Start":            {promptRedactionQuery, (*Instance).Start, "failed to start tmux session"},
		"StartWithMessage": {"", func(i *Instance) error { return i.StartWithMessage(promptRedactionMessage) }, "failed to start tmux session"},
		"Restart":          {promptRedactionQuery, (*Instance).Restart, "failed to restart tmux session"},
	} {
		t.Run(name, func(t *testing.T) {
			home := isolatedHomeDir(t)
			installClaudeHooks(t, home)
			dirName := promptRedactionQuery
			if tc.query == "" {
				dirName = promptRedactionMessage
			}
			projectPath := filepath.Join(home, dirName)
			if err := os.MkdirAll(projectPath, 0o755); err != nil {
				t.Fatal(err)
			}
			inst := NewInstanceWithTool("guard-test", projectPath, "claude")
			inst.ClaudeSessionID = ""
			inst.ID = "prompt-redact-debuglog-" + strings.ToLower(name)
			inst.StartupQuery = tc.query
			t.Cleanup(func() { clearSpawnFailureRecord(inst.ID) })
			if err := os.RemoveAll(projectPath); err != nil {
				t.Fatal(err)
			}
			readLog := captureDebugLog(t)

			err := tc.run(inst)
			if err == nil {
				_ = inst.Kill()
				t.Fatal("precondition: the spawn must fail at tmux")
			}
			if !strings.Contains(err.Error(), tc.want) || !errorWithheldPromptLine(err) {
				t.Fatalf("precondition: the tmux error must quote the prompt, got %v", err)
			}
			// Callers log the returned error and write it to switch journals.
			assertNoPromptText(t, "returned error", err.Error())
			got := readLog()
			if !strings.Contains(got, "tmux_start_refused_bad_workdir") {
				t.Fatalf("precondition: the tmux layer did not log the refused start:\n%s", got)
			}
			if name == "Restart" && !strings.Contains(got, "restart_start_failed") {
				t.Fatalf("precondition: restart_start_failed was not logged:\n%s", got)
			}
			// The project path itself is logged elsewhere as what it is; the
			// failure lines are the ones that quote the error.
			for _, line := range strings.Split(got, "\n") {
				if strings.Contains(line, "tmux_start_refused_bad_workdir") || strings.Contains(line, "restart_start_failed") {
					assertNoPromptText(t, "debug log failure line", line)
				}
			}
		})
	}
}

// A prompt echoed in escaped form (Go %q and %+q, JSON, URL encoding) has its
// line breaks and non-ASCII letters spelled as escapes, which put extra letters
// and digits between its words. The echo must still be withheld, and only the
// line it is on.
func TestSpawnDiagnostics_EscapedPromptEchoIsWithheld(t *testing.T) {
	const (
		shortLines = "deploy now\nto prod box\nand page bob"
		creds      = "user: bob\npass: hunter2\nhost: db1\nport: 5432"
		cjk        = "東京の倉庫にある在庫を全部来週の月曜日までに大阪へ移して"
	)
	jsonOf := func(s string) string {
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	cases := []struct {
		name, prompt, echo string
	}{
		{"Go %q, short lines", shortLines, fmt.Sprintf("tmux failed: %q", shortLines)},
		{"Go %q of the command", creds, fmt.Sprintf("exec failed: %q", "dsh "+creds)},
		{"Go %+q, CJK", cjk, fmt.Sprintf("tmux failed: %+q", cjk)},
		{"JSON", creds, "request body: " + jsonOf(creds)},
		{"URL query encoding", shortLines, "GET /run?task=" + url.QueryEscape(shortLines)},
		{"URL path encoding, CJK", cjk, "GET /run/" + url.PathEscape(cjk)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text := "wrapper failed before start\n" + tc.echo + "\nexit status 7"
			got := redactSpawnPromptError(errors.New(text), []string{tc.prompt}).Error()
			want := "wrapper failed before start\n" + spawnPromptWithheldLine + "\nexit status 7"
			if got != want {
				t.Errorf("escaped echo not withheld:\n got: %q\nwant: %q", got, want)
			}
		})
	}
}

// A tool may number the rows of a wrapped echo, or put a letter in front of
// each, and may print the prompt decomposed (NFD) when it was typed composed.
// None of these may keep a piece of the prompt.
func TestSpawnDiagnostics_PrefixedAndDecomposedEchoesAreWithheld(t *testing.T) {
	const pw = "the password is hunter2 ok"
	const accented = "réessayé à côté: élève privé, dû à Noël"
	cases := []struct {
		name, prompt string
		echo         []string
	}{
		{"line numbers", pw, []string{"1 the passwo", "2 rd is hunt", "3 er2 ok"}},
		{"letter prefix", pw, []string{"a the passwo", "b rd is hunt", "c er2 ok"}},
		{"numbered gutter with a bar", pw, []string{"  9 | the passwo", " 10 | rd is hunt", " 11 | er2 ok"}},
		{"decomposed echo", accented, []string{"> " + norm.NFD.String(accented)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "decomposed echo" && norm.NFC.String(tc.prompt) != tc.prompt {
				t.Fatal("precondition: the prompt must be composed")
			}
			text := "wrapper failed before start\n" + strings.Join(tc.echo, "\n") + "\nexit status 7"
			got := redactSpawnPromptLines(text, []string{tc.prompt})
			want := []string{"wrapper failed before start"}
			for range tc.echo {
				want = append(want, spawnPromptWithheldLine)
			}
			want = append(want, "exit status 7")
			if got != strings.Join(want, "\n") {
				t.Errorf("echo not withheld:\n got: %q\nwant: %q", got, strings.Join(want, "\n"))
			}
		})
	}
}

// A short prompt anywhere in a command is cut out where it stands, also when
// it repeats after the last argument was cut, without taking the rest of the
// command with it.
func TestSpawnDiagnostics_ShortPromptsInCommandAreCut(t *testing.T) {
	cases := []struct {
		name, command, prompt string
		keep                  []string
	}{
		{"two letters inside bash -c", "bash -c 'tool pw'", "pw", []string{"bash -c", "tool"}},
		{"shell variables", "bash -c 'tool $A $B'", "$A $B", []string{"bash -c", "tool"}},
		{"repeated after the tail cut", "tool --note hunter2 hunter2", "hunter2", []string{"tool --note"}},
		{"word of the command, prompt not last", "exec claude --session-id abc --model opus", "claude", []string{"--session-id abc --model opus"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := redactSpawnPromptCommand(tc.command, []string{tc.prompt})
			bounded := regexp.MustCompile(`(^|[^\pL\pN])` + regexp.QuoteMeta(strings.Trim(tc.prompt, "$")) + `($|[^\pL\pN])`)
			if strings.Contains(got, tc.prompt) || bounded.MatchString(got) {
				t.Errorf("the prompt %q is still in the command: %q", tc.prompt, got)
			}
			if !strings.Contains(got, spawnPromptCutMarker) {
				t.Errorf("the cut is not marked: %q", got)
			}
			for _, k := range tc.keep {
				if !strings.Contains(got, k) {
					t.Errorf("the rest of the command (%q) was not kept: %q", k, got)
				}
			}
		})
	}
}

// A short message withholds only the lines where it stands as words, not every
// line whose letters happen to contain it.
func TestSpawnDiagnostics_ShortMessageKeepsUnrelatedLines(t *testing.T) {
	cases := []struct {
		prompt   string
		keep     []string
		withhold string
	}{
		{"ok", []string{"error: invalid token", "dns lookup failed"}, "ok"},
		{"fix", []string{"unknown prefix '--x'", "suffix missing"}, "sent: fix"},
	}
	for _, tc := range cases {
		t.Run(tc.prompt, func(t *testing.T) {
			text := strings.Join(append(append([]string{}, tc.keep...), tc.withhold), "\n")
			got := redactSpawnPromptLines(text, []string{tc.prompt})
			want := strings.Join(append(append([]string{}, tc.keep...), spawnPromptWithheldLine), "\n")
			if got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

// Pane snapshots are captured with their colours (capture-pane -e), and a
// tool may colour, link or retitle around each word it echoes. The escape
// sequences between the words must not hide the prompt from the matcher.
func TestSpawnDiagnostics_ColouredAndLinkedEchoesAreWithheld(t *testing.T) {
	const long = "the password is hunter2 ok"
	const short = "zebra plan"
	perWord := func(prompt string, wrap func(k int, w string) string) string {
		var parts []string
		for k, w := range strings.Fields(prompt) {
			parts = append(parts, wrap(k, w))
		}
		return strings.Join(parts, " ")
	}
	cases := []struct {
		name, prompt, echo string
	}{
		{"long prompt, one SGR colour per word", long, "> " + perWord(long, func(k int, w string) string {
			return fmt.Sprintf("\x1b[38;5;%dm%s\x1b[39m", 81+k, w)
		})},
		{"long prompt, bold and underline per word", long, perWord(long, func(k int, w string) string {
			if k%2 == 0 {
				return "\x1b[1m" + w + "\x1b[22m"
			}
			return "\x1b[4m" + w + "\x1b[24m"
		})},
		{"short prompt, coloured argument echo", short, "error: unexpected argument '\x1b[33mzebra plan\x1b[0m' found"},
		{"short prompt, one SGR colour per word", short, "sent: " + perWord(short, func(k int, w string) string {
			return fmt.Sprintf("\x1b[3%dm%s\x1b[0m", k+1, w)
		})},
		{"long prompt, OSC 8 link per word ended by ST", long, perWord(long, func(k int, w string) string {
			return fmt.Sprintf("\x1b]8;;https://h.invalid/%d\x1b\\%s\x1b]8;;\x1b\\", k, w)
		})},
		{"long prompt, OSC title between words ended by BEL", long, perWord(long, func(k int, w string) string {
			return "\x1b]2;tab\x07" + w
		})},
		{"short prompt, cursor and erase sequences", short, "\x1b[?25l\x1b[2Kzebra plan\x1b[?25h"},
		{"short prompt, 8-bit CSI", short, "\u009b33mzebra plan\u009b0m"},
		{"short prompt, escape spelled in text", short, `printf '\033[33mzebra plan\033[0m'`},
		{"short prompt, C0 shift codes", short, "\x0ezebra plan\x0f"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kept := "error: \x1b[31mconnection refused\x1b[0m"
			text := "wrapper failed before start\n" + kept + "\n" + tc.echo + "\nexit status 7"
			got := redactSpawnPromptLines(text, []string{tc.prompt})
			want := "wrapper failed before start\n" + kept + "\n" + spawnPromptWithheldLine + "\nexit status 7"
			if got != want {
				t.Errorf("echo not withheld:\n got: %q\nwant: %q", got, want)
			}
		})
	}
}

// terminalEscapesForTest matches the CSI and OSC sequences a tmux capture
// with -e can hold, so a test can read the text as the terminal shows it.
var terminalEscapesForTest = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(\x07|\x1b\\\\)")

// A tool that dies fast after echoing its prompt in colour, word by word: the
// real tmux capture (with -e) keeps the colour codes, and the record must
// still not spell the prompt, for a long prompt and a short one.
func TestSpawnDiagnostics_FastDeathColouredPaneOutputRedactsPrompt(t *testing.T) {
	skipIfNoTmuxBinary(t)
	cases := []struct {
		name, query, letters string
	}{
		{"long prompt", promptRedactionQuery, "zebralaunchplan"},
		{"short prompt", "zebra plan", "zebraplan"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := isolatedHomeDir(t)
			installClaudeHooks(t, home)
			inst := newGuardInstance(t, home)
			inst.ID = "prompt-redact-pane-coloured"
			inst.StartupQuery = tc.query
			inst.Wrapper = `sh -c 'set -f; printf "\033[32mprompt-redact-dying\033[0m\n"; n=1; for a; do for w in $a; do printf "\033[3%sm%s\033[0m " "$n" "$w"; n=$((n % 6 + 1)); done; done; echo; sleep 1; exit 7' sh {command}`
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
			if !strings.Contains(rec.DyingOutput, "prompt-redact-dying") || !strings.Contains(rec.DyingOutput, "\x1b[") {
				t.Fatalf("precondition: the pane output was not captured with its colours:\n%q", rec.DyingOutput)
			}
			lettersOnly := func(s string) string {
				s = terminalEscapesForTest.ReplaceAllString(s, "")
				return strings.Map(func(r rune) rune {
					if r >= 'a' && r <= 'z' {
						return r
					}
					return -1
				}, strings.ToLower(s))
			}
			for where, got := range map[string]string{
				"fast-death record output": rec.DyingOutput,
				"fast-death display":       rec.FormatForDisplay(),
				"lifecycle log":            readLifecycleLog(t),
			} {
				if strings.Contains(lettersOnly(got), tc.letters) {
					t.Errorf("%s spells the coloured prompt:\n%q", where, got)
				}
			}
		})
	}
}
