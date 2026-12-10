package tmux

import (
	"os"
	"path/filepath"
	"testing"
)

// Issue #3483, pane half: CodexPaneAtComposer must be true only for a bare
// Codex composer. A pending approval, picker, dialog, banner or a working
// turn must never read as at-composer, since the session layer turns this
// verdict (plus a task_complete in the rollout) into idle-at-empty-prompt.
func TestCodexPaneAtComposer(t *testing.T) {
	readFixture := func(rel string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("testdata", rel))
		if err != nil {
			t.Fatal(err)
		}
		return StripANSI(string(b))
	}
	cases := []struct {
		name string
		pane string
		want bool
	}{
		{"captured finished turn at composer", readFixture("pane_status/codex-idle.txt"), true},
		{"composer with placeholder", "• Done.\n› Ask Codex to do anything\n  gpt-5.6 · ~/work", true},
		{"working turn with queued input", readFixture("pane_status/codex-queued.txt"), false},
		{"working status line", "• Working (12s • esc to interrupt)\n› Ask Codex to do anything\n  gpt-5.6 · ~/work", false},
		{"approval picker (0.167)", "  Would you like to run the following command?\n\n  $ touch /etc/probe\n\n› 1. Yes, proceed (y)\n  2. Yes, and don't ask again for commands that start with `touch /etc/probe` (p)\n  3. No, and tell Codex what to do differently (esc)\n\n  Press enter to confirm or esc to cancel\n", false},
		{"approval rows under an unknown footer", "  Would you like to make the following edits?\n\n› 1. Yes, proceed (y)\n  2. No, and tell Codex what to do differently (esc)\n\n  some future footer\n", false},
		{"model picker", auditCodexModelPickerPane, false},
		{"usage-limit banner", "■ You've hit your usage limit. Upgrade to Pro (https://chatgpt.com/explore/pro), or try again at Oct 10th, 2026 8:03 AM.\n› Ask Codex to do anything\n  gpt-5.6 · ~/work", false},
		{"auth banner", "■ Your access token could not be refreshed. Please run `codex login` again.\n› Ask Codex to do anything\n  gpt-5.6 · ~/work", false},
		{"no composer drawn", "• Booting MCP server: github\n", false},
		{"background terminal in the footer", "• Done.\n› Ask Codex to do anything\n  gpt-5.6 · ~/work · 1 background terminal running", false},
		{"background terminal row", "• Done.\n  2 background terminals running · /ps to view\n› Ask Codex to do anything\n  gpt-5.6 · ~/work", false},
	}
	entries, err := os.ReadDir(filepath.Join("testdata", "issue3463"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		cases = append(cases, struct {
			name string
			pane string
			want bool
		}{"startup dialog " + e.Name(), readFixture(filepath.Join("issue3463", e.Name())), false})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := CodexPaneAtComposer(tc.pane); got != tc.want {
				t.Fatalf("CodexPaneAtComposer = %v, want %v\npane:\n%s", got, tc.want, tc.pane)
			}
		})
	}
	// The pane verdict alone never changes ClassifySubstate: idle comes only
	// from the session layer, with the rollout.
	if got := NewPromptDetector("codex").ClassifySubstate(readFixture("pane_status/codex-idle.txt")); got != SubstateNone {
		t.Fatalf("ClassifySubstate(codex idle pane) = %q, want none", got)
	}
}
