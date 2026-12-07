package send

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Issue #3463: a launch kickoff (`launch --message-file`) waits in
// WaitForAgentReady before it types the message and presses Enter. Codex's
// startup dialogs draw their selected option as "› 1. ...", which the codex
// prompt check alone reads as the "› " composer, so the kickoff and its Enter
// could land on the dialog: Enter picks "Review hooks" on hooks review,
// "Trust and continue" on folder trust and "Update now" on the update prompt.
// While such a dialog is up (substate interactive-menu) the session is not
// ready, on both the startup-window probe and the waiting/idle path.
func TestIssue3463_CodexStartupDialogIsNotReady(t *testing.T) {
	for _, name := range []string{
		"codex-0.162.1-hooks-review-w120",
		"codex-0.162.1-hooks-browser-w120",
		"codex-0.162.1-update-w120",
		"codex-0.162.1-trust-dir-w120",
	} {
		raw, err := os.ReadFile(filepath.Join("..", "tmux", "testdata", "issue3463", name+".txt"))
		if err != nil {
			t.Fatalf("read fixture %s: %v", name, err)
		}
		pane := string(raw)
		for _, statuses := range [][]string{{"starting"}, {"active", "waiting"}, {"idle"}} {
			t.Run(name+"/"+statuses[len(statuses)-1], func(t *testing.T) {
				t.Parallel()
				mock := &mockReadyChecker{statuses: statuses, pane: pane}
				if err := WaitForAgentReady(mock, "codex", 4*time.Second, PromptGates{CodexPrompt: true}); err == nil {
					t.Fatal("a Codex startup dialog counted as a ready composer")
				}
			})
		}
	}
}
