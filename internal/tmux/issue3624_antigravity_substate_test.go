package tmux

import "testing"

// Issue #3624: the antigravity arm of ClassifySubstate. Synthesized agy 1.5.x
// frames (see antigravity_queued_test.go for the shape).
func TestIssue3624AntigravityClassifySubstate(t *testing.T) {
	const rule = "────────────────────────────────────────────────────────────────────────────────\n"
	const footer = "  ? for shortcuts            accept-edits · Gemini Pro\n"
	composer := func(body string) string { return rule + body + "\n" + rule + footer }
	for _, tt := range []struct {
		name, pane string
		want       Substate
	}{
		{"empty composer after a reply", "  > Reply with BRAVO\n\n  BRAVO\n\n" + composer("> "), SubstateIdleAtEmptyPrompt},
		{"empty composer with NBSP after the marker", "  BRAVO\n" + composer("> "), SubstateIdleAtEmptyPrompt},
		{"empty composer, ANSI styled", "  BRAVO\n" + composer("\x1b[1m>\x1b[0m "), SubstateIdleAtEmptyPrompt},
		{"trust question quoted in a reply above the composer", "  > What does agy ask on first run?\n\n  It asks: Do you trust the contents of this project?\n\n" + composer("> "), SubstateIdleAtEmptyPrompt},
		{"typed draft", "  BRAVO\n" + composer("> next task"), SubstateNone},
		{"multi-line draft", "  BRAVO\n" + rule + "> first\n  second\n" + rule + footer, SubstateNone},
		{"running turn", "  Running tests\n" + rule + "> \n" + rule + "  esc to cancel   Gemini Pro\n", SubstateNone},
		{"queued follow-up", "  Running tests\n" + composer("> Press up to edit queued messages"), SubstateNone},
		{"workspace-trust menu", "  Do you trust the contents of this project?\n  > 1. Yes, trust this folder\n    2. No, exit\n", SubstateInteractiveMenu},
		{"trust menu under a stale composer", composer("> ") + "  Trust this folder?\n  > Yes\n    No\n", SubstateInteractiveMenu},
		{"sign-in menu", "  Select login method:\n  > 1. Google OAuth\n    2. Use a Google Cloud project\n", SubstateInteractiveMenu},
		{"no frame at all", "  starting agy...\n", SubstateNone},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := NewPromptDetector("antigravity").ClassifySubstate(StripANSI(tt.pane)); got != tt.want {
				t.Fatalf("ClassifySubstate = %q, want %q", got, tt.want)
			}
		})
	}
}
