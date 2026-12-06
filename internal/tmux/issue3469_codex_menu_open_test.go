package tmux

import "testing"

// PR #3469 review F6: a footer counts only when it is the whole last row. A
// last row that carries a footer plus other words (a hint row Codex never
// draws under a dialog, a status row quoting it) is not a dialog.
func TestIssue3469_FooterMustBeWholeLastRow(t *testing.T) {
	for _, row := range []string{
		"  note: enter confirm · esc skip",
		"  enter continue · esc skip to keep going",
		"  › t trust · esc back was the old footer",
		"  please press enter to continue",
	} {
		pane := "• Done.\n\n› Ask Codex to do anything\n\n" + row + "\n"
		if got := NewPromptDetector("codex").ClassifySubstate(pane); got == SubstateInteractiveMenu {
			t.Errorf("last row %q read as a dialog footer", row)
		}
	}
}
