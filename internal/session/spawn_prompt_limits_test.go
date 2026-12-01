package session

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// The prompt check reads every line of a pane snapshot or an error string in
// several forms, and a prompt is turned into every run of its letters. Its work
// grows with the size of both. Past a size it can afford to check, the text
// (or command) is replaced with a fixed placeholder: it is never kept
// unchecked, and the check never runs on unbounded input.

// promptLimitsBound is a generous wall-clock bound for one capped sink call.
// The capped path only measures its input, so it finishes in milliseconds;
// the bound only catches a check that runs over the whole input.
const promptLimitsBound = 20 * time.Second

// hugePromptEchoText is a text of about size bytes and many short lines, most
// of which echo the prompt one way or another.
func hugePromptEchoText(size int) string {
	var b strings.Builder
	for n := 0; b.Len() < size; n++ {
		switch n % 4 {
		case 0:
			fmt.Fprintf(&b, "echo %d: %s\n", n, promptRedactionQuery)
		case 1:
			fmt.Fprintf(&b, "\x1b[3%dm%s\x1b[0m\n", n%7, strings.ToUpper(promptRedactionMarker))
		case 2:
			fmt.Fprintf(&b, "arg: %q\n", promptRedactionQuery)
		default:
			fmt.Fprintf(&b, "line %d\n", n)
		}
	}
	return b.String()
}

// hugePrompt is a prompt of about size bytes that carries the marker.
func hugePrompt(size int) string {
	var b strings.Builder
	b.WriteString(promptRedactionQuery)
	for n := 0; b.Len() < size; n++ {
		fmt.Fprintf(&b, " then step %d of the %s", n, promptRedactionMarker)
	}
	return b.String()
}

func timeSinkCall(t *testing.T, what string, call func()) {
	t.Helper()
	start := time.Now()
	call()
	if took := time.Since(start); took > promptLimitsBound {
		t.Errorf("%s took %s, over the %s bound", what, took, promptLimitsBound)
	}
}

// A failure record whose error text is several MB long, over many lines, must
// not be checked line by line: it is replaced with the placeholder, and neither
// the record, its display nor the lifecycle log carries the prompt.
func TestSpawnDiagnostics_HugeErrorTextIsWithheldWhole(t *testing.T) {
	withTempHome(t)
	inst := &Instance{ID: "prompt-redact-huge-error", Title: "t", Tool: "claude", StartupQuery: promptRedactionQuery}
	t.Cleanup(func() { clearSpawnFailureRecord(inst.ID) })
	huge := hugePromptEchoText(6 << 20)
	if n := strings.Count(huge, "\n"); n < 100000 {
		t.Fatalf("precondition: the fixture has only %d lines", n)
	}
	command := "claude --print " + promptRedactionQuery

	for name, record := range map[string]func(){
		"prepare failure":    func() { inst.recordPrepareFailure(command, errors.New(huge)) },
		"tmux start failure": func() { inst.recordTmuxStartFailure(command, errors.New(huge)) },
	} {
		t.Run(name, func(t *testing.T) {
			timeSinkCall(t, name, record)
			rec := inst.SpawnFailure()
			if rec == nil {
				t.Fatal("precondition: no record written")
			}
			assertNoPromptText(t, "record output", rec.DyingOutput)
			assertNoPromptText(t, "record command", rec.Command)
			assertNoPromptText(t, "display", rec.FormatForDisplay())
			assertNoPromptText(t, "lifecycle log", readLifecycleLog(t))
			if !strings.Contains(rec.DyingOutput, "withheld: too large to check") {
				t.Errorf("record output is not the too-large placeholder (%d bytes): %.200q", len(rec.DyingOutput), rec.DyingOutput)
			}
			if len(rec.DyingOutput) > 200 {
				t.Errorf("record output keeps %d bytes of the unchecked text", len(rec.DyingOutput))
			}
		})
	}
}

// A prompt of several MB is too large to check text against: the command and
// the error text that carry it are replaced with placeholders.
func TestSpawnDiagnostics_HugePromptWithholdsCommandAndError(t *testing.T) {
	withTempHome(t)
	prompt := hugePrompt(3 << 20)
	inst := &Instance{ID: "prompt-redact-huge-prompt", Title: "t", Tool: "claude", StartupQuery: prompt}
	t.Cleanup(func() { clearSpawnFailureRecord(inst.ID) })
	// The prompt in the middle of the command, so the last-argument rule does
	// not take it out on its own.
	command := "claude --append " + strings.ReplaceAll(prompt, " ", "_") + " --print " + prompt + " --verbose"
	errText := "tmux failed:\nwhile running " + prompt + "\ndone"

	for name, record := range map[string]func(){
		"prepare failure":    func() { inst.recordPrepareFailure(command, errors.New(errText)) },
		"tmux start failure": func() { inst.recordTmuxStartFailure(command, errors.New(errText)) },
	} {
		t.Run(name, func(t *testing.T) {
			timeSinkCall(t, name, record)
			rec := inst.SpawnFailure()
			if rec == nil {
				t.Fatal("precondition: no record written")
			}
			assertNoPromptText(t, "record output", rec.DyingOutput)
			assertNoPromptText(t, "record command", rec.Command)
			assertNoPromptText(t, "display", rec.FormatForDisplay())
			assertNoPromptText(t, "lifecycle log", readLifecycleLog(t))
			if !strings.Contains(rec.DyingOutput, "withheld: too large to check") {
				t.Errorf("record output is not the too-large placeholder: %.200q", rec.DyingOutput)
			}
			if !strings.Contains(rec.Command, "withheld: too large to check") {
				t.Errorf("record command is not the too-large placeholder: %.200q", rec.Command)
			}
		})
	}
}

// The fast-death watcher stores the redacted pane snapshot as the record's
// dying output. A snapshot too large to check (several MB, or far more lines
// than a pane shows) is replaced with the pane placeholder, and so is any
// snapshot when the prompt is too large to check against.
func TestSpawnDiagnostics_HugePaneSnapshotIsWithheldWhole(t *testing.T) {
	const placeholder = "[pane output withheld: too large to check]"
	manyLines := strings.Repeat("ok\n", 200000)
	cases := []struct {
		name, snapshot, prompt string
	}{
		{"several MB, many lines", hugePromptEchoText(5 << 20), promptRedactionQuery},
		{"many short lines", manyLines + "echo " + promptRedactionQuery + "\n" + manyLines, promptRedactionQuery},
		{"huge prompt", "starting\necho " + promptRedactionQuery + "\nbye", hugePrompt(2 << 20)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			timeSinkCall(t, "pane snapshot redaction", func() {
				got = redactSpawnPromptPaneOutput(tc.snapshot, []string{tc.prompt})
			})
			if got != placeholder {
				t.Errorf("stored snapshot is not the pane placeholder (%d bytes): %.200q", len(got), got)
			}
		})
	}
	// A snapshot of ordinary size is still checked line by line.
	small := "starting\necho " + promptRedactionQuery + "\nbye"
	got := redactSpawnPromptPaneOutput(small, []string{promptRedactionQuery})
	if want := "starting\n" + spawnPromptWithheldLine + "\nbye"; got != want {
		t.Errorf("small snapshot: got %q, want %q", got, want)
	}
}

// The error a failed spawn returns, the log text made from it and the tmux
// layer's log hook all go through the same check, so all of them withhold
// text too large to check. The returned error must not hand the raw text back
// through its chain either, while errors.Is still answers for it.
func TestSpawnDiagnostics_HugeReturnedErrorAndHookAreWithheld(t *testing.T) {
	inst := NewInstanceWithTool("guard-test", t.TempDir(), "claude")
	inst.StartupQuery = promptRedactionQuery
	sentinel := errors.New("sentinel cause")
	huge := fmt.Errorf("start failed: %s: %w", hugePromptEchoText(4<<20), sentinel)

	var err error
	timeSinkCall(t, "returned error", func() { err = inst.spawnPromptError(huge) })
	if !strings.Contains(err.Error(), "withheld: too large to check") || len(err.Error()) > 200 {
		t.Errorf("returned error is not the placeholder: %.200q", err.Error())
	}
	if !errors.Is(err, sentinel) {
		t.Error("errors.Is no longer finds the cause of the returned error")
	}
	for e := errors.Unwrap(err); e != nil; e = errors.Unwrap(e) {
		assertNoPromptText(t, "unwrapped returned error", e.Error())
	}

	var text string
	timeSinkCall(t, "error log text", func() { text = inst.spawnPromptErrorText(huge) })
	if !strings.Contains(text, "withheld: too large to check") || len(text) > 200 {
		t.Errorf("error log text is not the placeholder: %.200q", text)
	}

	inst.armTmuxDiagnosticRedaction()
	if inst.tmuxSession == nil || inst.tmuxSession.DiagnosticRedactor == nil {
		t.Fatal("precondition: the tmux redaction hook was not armed")
	}
	timeSinkCall(t, "tmux hook", func() { text = inst.tmuxSession.DiagnosticRedactor(huge.Error()) })
	if !strings.Contains(text, "withheld: too large to check") || len(text) > 200 {
		t.Errorf("tmux hook text is not the placeholder: %.200q", text)
	}
}

// A redacted error of ordinary size must not give the raw, prompt-carrying
// error back through errors.Unwrap: a caller that prints the unwrapped cause
// would print the prompt.
func TestSpawnDiagnostics_RedactedErrorDoesNotUnwrapToPrompt(t *testing.T) {
	inst := NewInstanceWithTool("guard-test", t.TempDir(), "claude")
	inst.StartupQuery = promptRedactionQuery
	sentinel := errors.New("sentinel cause")
	raw := fmt.Errorf("tmux refused %q: %w", promptRedactionQuery, sentinel)

	err := inst.spawnPromptError(raw)
	if !strings.Contains(err.Error(), spawnPromptWithheldLine) {
		t.Fatalf("precondition: the error text was not redacted: %q", err.Error())
	}
	assertNoPromptText(t, "returned error", err.Error())
	assertNoPromptText(t, "returned error %+v", fmt.Sprintf("%+v", err))
	for e := errors.Unwrap(err); e != nil; e = errors.Unwrap(e) {
		assertNoPromptText(t, "unwrapped returned error", e.Error())
	}
	if !errors.Is(err, sentinel) {
		t.Error("errors.Is no longer finds the cause of the returned error")
	}
	wrapped := fmt.Errorf("failed to start tmux session: %w", err)
	for e := wrapped; e != nil; e = errors.Unwrap(e) {
		assertNoPromptText(t, "unwrapped wrapped error", e.Error())
	}
	if !errors.Is(wrapped, sentinel) {
		t.Error("errors.Is no longer finds the cause through a further wrap")
	}
}

// Cutting a prompt out of a command looks at every place it may start. A
// prompt that repeats one short word, in a command that repeats it many times,
// would make that cost grow with the product of their sizes, even below the
// size limits. The cut stops when its work budget runs out and the command is
// withheld instead.
func TestSpawnDiagnostics_CommandCutWorkIsBounded(t *testing.T) {
	prompt := strings.TrimSpace(strings.Repeat("ab ", 20000))
	command := "claude --print " + strings.TrimSpace(strings.Repeat("ab ", 80000)) + " --verbose"
	var got string
	timeSinkCall(t, "command redaction", func() {
		got = redactSpawnPromptCommand(command, []string{prompt})
	})
	if !strings.Contains(got, "withheld: too large to check") || len(got) > 200 {
		t.Errorf("command is not the too-large placeholder (%d bytes): %.200q", len(got), got)
	}
}
