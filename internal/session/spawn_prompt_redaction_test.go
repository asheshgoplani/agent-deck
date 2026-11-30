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

// The redaction must hold however many shell wrappers sit around the prompt:
// the launch-shell, user-wrapper and exit-tracking layers each re-quote the
// command, with either quote-escape style.
func TestSpawnDiagnostics_PrepareFailureRedactsWrappedStartupQuery(t *testing.T) {
	withTempHome(t)
	inst := &Instance{ID: "prompt-redact-prepare", Title: "t", Tool: "claude", StartupQuery: promptRedactionQuery}
	t.Cleanup(func() { clearSpawnFailureRecord(inst.ID) })

	agent := `exec claude --session-id "abc" ` + shellescape.Quote(promptRedactionQuery)
	bashDashC := "bash -c " + shellescape.Quote(agent)
	backslashStyle := "sh -c '" + strings.ReplaceAll(bashDashC, "'", `'\''`) + "'"
	for name, command := range map[string]string{
		"bare":                     agent,
		"one bash -c layer":        bashDashC,
		"two layers, mixed styles": "bash -c " + shellescape.Quote(backslashStyle),
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(command, promptRedactionMarker) {
				t.Fatalf("precondition: fixture lost the prompt: %s", command)
			}
			inst.recordPrepareFailure(command, errors.New("sandbox image pull failed"))
			rec := inst.SpawnFailure()
			if rec == nil {
				t.Fatal("precondition: no record written")
			}
			assertNoPromptText(t, "prepare-failure record command", rec.Command)
			if !strings.Contains(rec.Command, "--session-id") {
				t.Errorf("redaction dropped the rest of the command:\n%s", rec.Command)
			}
		})
	}
}

// A one-word query that also names part of the command must not leave the
// command unreadable: only the positional argument is replaced.
func TestSpawnDiagnostics_ShortStartupQueryRedactsOnlyThePrompt(t *testing.T) {
	withTempHome(t)
	for _, c := range []struct{ query, command, want string }{
		{"pong", `exec claude --session-id "abc" pong`, `exec claude --session-id "abc" '[prompt redacted]'`},
		{"exec", `exec claude --session-id "abc" exec`, `exec claude --session-id "abc" '[prompt redacted]'`},
	} {
		inst := &Instance{ID: "prompt-redact-short-" + c.query, Title: "t", Tool: "claude", StartupQuery: c.query}
		t.Cleanup(func() { clearSpawnFailureRecord(inst.ID) })
		inst.recordPrepareFailure(c.command, errors.New("boom"))
		rec := inst.SpawnFailure()
		if rec == nil {
			t.Fatalf("%s: precondition: no record written", c.query)
		}
		if rec.Command != c.want {
			t.Errorf("%s: record command = %q, want %q", c.query, rec.Command, c.want)
		}
	}
}
