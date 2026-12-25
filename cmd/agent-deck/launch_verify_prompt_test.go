package main

import (
	"bytes"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Tests for verifyPromptConsumedAfterLaunch — the v1.7.64 fix for:
//
//   agent-deck launch -m "prompt" --no-wait
//
// where claude at the welcome screen occasionally eats the initial Enter and
// leaves the prompt typed-but-not-submitted. Existing 1.2s verify budget on
// the launch path (launch_cmd.go:403-414) was too short to observe and
// recover from this race on cold starts.
//
// Contract (per internal task spec, April 2026):
//   1. After initial send-keys with -m, poll the pane for up to maxWait.
//      "Consumed" = composer has rendered AND the message text is no longer
//      visible in the composer input line.
//   2. Never type or press again: the prompt got its one Enter.
//   3. If still unconsumed, emit a stderr-style warning to the injected
//      writer and return (best-effort — do NOT fail the launch).
//
// All pane strings below are synthetic (no captured user data) per the
// sanitization rule.

const (
	// paneConsumed: composer rendered, input line empty → message was
	// submitted and claude is now at a clean prompt. This is the success
	// shape we poll for.
	paneConsumed = "some output above\n" +
		"─────────────────────────\n" +
		"❯\n" +
		"─────────────────────────\n"

	// paneUnsent: composer rendered with message still typed in the input
	// line → Enter was never accepted.
	paneUnsentTemplate = "welcome to claude\n" +
		"─────────────────────────\n" +
		"❯ %s\n" +
		"─────────────────────────\n"

	// paneWelcomeNoComposer: pre-TUI, no composer region visible at all →
	// must NOT be classified as consumed (prompt could still be pending).
	paneWelcomeNoComposer = "Claude is loading...\n"
)

func paneUnsent(msg string) string {
	return strings.Replace(paneUnsentTemplate, "%s", msg, 1)
}

func TestVerifyPromptConsumedAfterLaunch_ConsumedFirstPoll_NoRetry_NoWarning(t *testing.T) {
	// First capture already shows an empty composer → consumed on first poll.
	// No retry send-keys should fire. No warning.
	mock := &mockSendRetryTarget{
		panes: []string{paneConsumed},
	}
	var warn bytes.Buffer

	verifyPromptConsumedAfterLaunch(mock, "do the thing", 50*time.Millisecond, time.Millisecond, &warn)

	if got := atomic.LoadInt32(&mock.sendKeysCalls); got != 0 {
		t.Fatalf("SendKeysAndEnter retry count: got %d, want 0 (prompt already consumed)", got)
	}
	if warn.Len() != 0 {
		t.Fatalf("unexpected warning written: %q", warn.String())
	}
}

func TestVerifyPromptConsumedAfterLaunch_Unsent_NoRetry_WarningEmitted(t *testing.T) {
	// Pane always shows prompt unconsumed. Expect: nothing typed again, a
	// warning written to the injected writer and a non-fatal return.
	msg := "launch stuck prompt"
	mock := &mockSendRetryTarget{
		panes: []string{paneUnsent(msg)}, // mock stays on last pane indefinitely
	}
	var warn bytes.Buffer

	verifyPromptConsumedAfterLaunch(mock, msg, 10*time.Millisecond, time.Millisecond, &warn)

	if got := atomic.LoadInt32(&mock.sendKeysCalls); got != 0 {
		t.Fatalf("SendKeysAndEnter retry count: got %d, want 0", got)
	}
	if warn.Len() == 0 {
		t.Fatalf("expected warning on a no-op, got empty stderr writer")
	}
	if !strings.Contains(strings.ToLower(warn.String()), "prompt") {
		t.Fatalf("warning should mention the prompt; got %q", warn.String())
	}
}

func TestVerifyPromptConsumedAfterLaunch_WelcomeScreenNoComposer_NotConsumed_WarningEmitted(t *testing.T) {
	// No composer has rendered yet (welcome/loading screen). "Not unsent"
	// must NOT mean "consumed" — we require the composer to be present AND
	// empty. So this scenario should fall through to the warning, not
	// short-circuit as success.
	mock := &mockSendRetryTarget{
		panes: []string{paneWelcomeNoComposer},
	}
	var warn bytes.Buffer

	verifyPromptConsumedAfterLaunch(mock, "ignored", 5*time.Millisecond, time.Millisecond, &warn)

	if got := atomic.LoadInt32(&mock.sendKeysCalls); got != 0 {
		t.Fatalf("nothing may be typed again; SendKeysAndEnter calls=%d want=0", got)
	}
	if warn.Len() == 0 {
		t.Fatalf("expected warning when composer never rendered")
	}
}

func TestVerifyPromptConsumedAfterLaunch_RespectsWallTimeBudget(t *testing.T) {
	// Poll windows must honour maxWait. With a 30ms budget per window and
	// an always-unsent pane, total wall time should be bounded by roughly
	// maxWait. Anything approaching the production 10s
	// default inside a test means the budget enforcement is broken.
	msg := "budget guard"
	mock := &mockSendRetryTarget{
		panes: []string{paneUnsent(msg)},
	}
	var warn bytes.Buffer

	start := time.Now()
	verifyPromptConsumedAfterLaunch(mock, msg, 30*time.Millisecond, time.Millisecond, &warn)
	elapsed := time.Since(start)

	if elapsed > 500*time.Millisecond {
		t.Fatalf("verify took %v, expected <500ms with 30ms budgets (unbounded poll bug)", elapsed)
	}
}

// Issue #1777: the retry types the prompt and presses Enter, so it submits
// whatever the composer holds at that moment. Foreign content parked there —
// a materialized Claude autosuggestion, an operator draft — must never be
// submitted with our prompt appended.
func TestVerifyPromptConsumedAfterLaunch_ForeignComposerContent_NoRetry_WarningEmitted(t *testing.T) {
	foreign := "some output above\n" +
		"─────────────────────────\n" +
		"\x1b[39m❯ archive every error session and upgrade the fleet\n" +
		"─────────────────────────\n"
	mock := &mockSendRetryTarget{panes: []string{foreign}}
	var warn bytes.Buffer

	verifyPromptConsumedAfterLaunch(mock, "explain this code", 10*time.Millisecond, time.Millisecond, &warn)

	if got := atomic.LoadInt32(&mock.sendKeysCalls); got != 0 {
		t.Fatalf("retry must be withheld while unattributable content sits in the composer, got %d sends", got)
	}
	if warn.Len() == 0 {
		t.Fatal("the withheld retry must be surfaced as a warning")
	}
}

// Which tools `launch --no-wait -m` runs the prompt-consumed check for:
// Claude and Codex (the two composers the check can read) keep it, tools
// without such a composer skip it.
func TestLaunchPromptCheckApplies_ByTool(t *testing.T) {
	for _, tc := range []struct {
		tool string
		want bool
	}{
		{"claude", true},
		{"codex", true},
		{"shell", false},
		{"bash", false},
		{"gemini", false},
		{"opencode", false},
		{"pi", false},
		{"some-custom-cli", false},
		{"", false},
	} {
		if got := launchPromptCheckApplies(tc.tool); got != tc.want {
			t.Errorf("launchPromptCheckApplies(%q) = %v, want %v", tc.tool, got, tc.want)
		}
	}
}
