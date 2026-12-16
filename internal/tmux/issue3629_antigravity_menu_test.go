package tmux

import "testing"

// Review of PR #3629, S5: a menu cue ("Rendering mode", the trust question)
// in prose, with no composer drawn below it, is not an open menu. A real
// menu has a selected option row and at least one more option.
func TestIssue3629AntigravityMenuNeedsMenuStructure(t *testing.T) {
	for _, tt := range []struct {
		name, pane string
		open       bool
	}{
		{"rendering mode in a reply", "  > how does it draw?\n\n  The rendering mode is inline.\n  more text\n", false},
		{"rendering mode is the last row", "  The Rendering mode setting is under /settings.\n", false},
		{"trust question in a reply, then a shell", "  Trust this folder? is what agy asks first.\n$ \n", false},
		{"rendering menu", "Select a rendering mode\n> Default\n  Alternate\n", true},
		{"color scheme menu", "Select a color scheme\n> Dark\n  Light\n", true},
		{"trust menu", "  Do you trust the contents of this project?\n  > 1. Yes, trust this folder\n    2. No, exit\n", true},
		{"sign-in menu", "  Select login method:\n  > 1. Google OAuth\n    2. Use a Google Cloud project\n", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := AntigravityMenuOpen(tt.pane); got != tt.open {
				t.Fatalf("AntigravityMenuOpen = %v, want %v", got, tt.open)
			}
			want := SubstateNone
			if tt.open {
				want = SubstateInteractiveMenu
			}
			if got := ClassifyAntigravitySubstate(tt.pane); got != want {
				t.Fatalf("ClassifyAntigravitySubstate = %q, want %q", got, want)
			}
		})
	}
}

// The submitted-prompt digest ignores whitespace, so it matches agy's
// wrapped and indented echo of the prompt, and holds no prompt text.
func TestIssue3629SubmittedPromptDigest(t *testing.T) {
	p := NewSubmittedPrompt("Do the task.\r\n\nThen\treport.")
	if !p.Matches(StripAllSpace("  Do the\n  task.   Then report.")) {
		t.Fatal("digest does not match a rewrapped echo")
	}
	if p.Matches(StripAllSpace("Do the task. Then report!")) {
		t.Fatal("digest matches different text")
	}
	got, ok := decodeSubmittedPrompt("")
	if ok {
		t.Fatalf("empty option decoded as %+v", got)
	}
}
