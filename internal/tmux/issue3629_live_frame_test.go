package tmux

import "testing"

// Inline redraws may leave any number of previous frames on screen. Prepending
// those frames must never change the verdict for a fully drawn live frame.
func TestIssue3629LiveFrame(t *testing.T) {
	const rule = "────────────────\n"
	const box = rule + "> \n" + rule
	const ready = box + "  ? for shortcuts\n"
	const busy = box + "  esc to cancel            accept-edits · Gemini Pro\n"
	const answer = "  > how does it draw?\n\n  The rendering mode is inline.\n"
	const partial = "  Trust this folder?\n  > Yes\n"
	const trust = partial + "    No\n"
	const login = "  Select login method:\n"
	d := NewPromptDetector("antigravity")
	for _, tc := range []struct {
		name, pane string
		sub        Substate
		prompt     bool
	}{
		{"busy", answer + busy, SubstateNone, false},
		{"queued", answer + antigravityQueuedInFooterPane, SubstateNone, false},
		{"ready", answer + ready, SubstateIdleAtEmptyPrompt, true},
		{"draft", answer + rule + "> draft\n" + rule + "? for shortcuts\n", SubstateNone, true},
		{"new question", "  > Try again\n", SubstateNone, false},
		{"partial redraw", rule + "> \n", SubstateNone, false},
		{"prose", answer, SubstateNone, false},
		{"cue only", "Trust this folder?\n", SubstateNone, false},
		{"one option and hint", "Trust this folder?\n> Yes\nEnter to select\n", SubstateNone, false},
		{"indented hint", partial + "  Enter to select\n", SubstateNone, false},
		{"combined hints", partial + "    ↑/↓ to navigate · Enter to confirm · Esc to cancel\n", SubstateNone, false},
		{"cancel hint", partial + "  Esc to cancel\n", SubstateNone, false},
		{"trust and hint", trust + "  Enter to select\n", SubstateInteractiveMenu, false},
		{"trust", trust, SubstateInteractiveMenu, false},
		{"login first", login + "  > 1. Google OAuth\n    2. Use a Google Cloud project\n", SubstateInteractiveMenu, false},
		{"login second", login + "    1. Google OAuth\n  > 2. Use a Google Cloud project\n", SubstateInteractiveMenu, false},
		{"cursor", "Select a color scheme\n  Dark\n  ▶ Light\n", SubstateInteractiveMenu, false},
	} {
		for _, prefix := range []struct{ name, text string }{{"alone", ""}, {"after ready", ready}, {"after menu", ready + trust + busy}} {
			t.Run(tc.name+"/"+prefix.name, func(t *testing.T) {
				pane := prefix.text + tc.pane
				if got := d.ClassifySubstate(pane); got != tc.sub {
					t.Errorf("substate = %q, want %q", got, tc.sub)
				}
				if got := d.HasPrompt(pane); got != tc.prompt {
					t.Errorf("ready = %v, want %v", got, tc.prompt)
				}
			})
		}
	}
}
