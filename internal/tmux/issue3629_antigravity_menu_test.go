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
		{"prose with choices", "Rendering mode is a setting\n> how to fix it?\nYes it can change\n", false},
		{"quoted question", "Trust this folder?\n> unrelated text\nNo\n", false},
		{"rendering menu", "Select a rendering mode\n> Default\n  Alternate\n", true},
		{"color scheme menu", "Select a color scheme\n> Dark\n  Light\n", true},
		{"trust path", "Trust this folder?\n/tmp/project\n> Yes\n  No\n", true},
		{"trust labels", "Trust this folder?\n> Yes, I trust this folder\n  No, exit\n", true},
		{"trust hint", "Trust this folder?\n> Yes\n  No\nEsc to cancel\n", true},
		{"login navigation", "Select login method:\n> 1. OAuth\n  2. Token\n↑/↓ to navigate\n", true},
		{"trust menu", "  Do you trust the contents of this project?\n  > 1. Yes, trust this folder\n    2. No, exit\n", true},
		{"sign-in menu", "  Select login method:\n  > 1. Google OAuth\n    2. Use a Google Cloud project\n", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			want := SubstateNone
			if tt.open {
				want = SubstateInteractiveMenu
			}
			if got := NewPromptDetector("antigravity").ClassifySubstate(tt.pane); got != want {
				t.Fatalf("ClassifySubstate = %q, want %q", got, want)
			}
		})
	}
}

func TestAntigravityPublishedTrustMenu(t *testing.T) {
	const pane = "Accessing workspace:\n\n/tmp/project\n\nDo you trust the contents of this project?\n\nAntigravity CLI requires permission to read, edit, and execute files here.\n\n> Yes, I trust this folder\n  No, exit\n\n  ↑/↓ Navigate · enter Confirm\n"
	for _, footer := range []string{"", " Gemini 3.5 Flash (High)\n", " Claude Sonnet 4.5\n", " GPT-OSS 120B\n"} {
		frame := pane + footer
		if !AntigravityMenuOpen(frame) {
			t.Error("send gate missed trust menu")
		}
		if got := NewPromptDetector("antigravity").ClassifySubstate(frame); got != SubstateInteractiveMenu {
			t.Errorf("trust substate = %q for %q", got, footer)
		}
	}
}
