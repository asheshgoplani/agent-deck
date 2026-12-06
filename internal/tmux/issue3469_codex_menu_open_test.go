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
		if CodexMenuOpen(pane) {
			t.Errorf("last row %q read as a dialog footer", row)
		}
	}
}

// PR #3469 review F4: CodexMenuOpen reads the menu directly, so a usage-limit
// banner (which outranks the menu in the substate) does not hide a picker.
func TestIssue3469_CodexMenuOpenIgnoresBannerPriority(t *testing.T) {
	pane := "■ You've hit your usage limit. To continue using Codex, start a free\n" +
		"trial of Plus today (https://chatgpt.com/explore/plus), or try again at Oct 10th, 2026 8:03 AM.\n" +
		"› Ask Codex to do anything\n" +
		auditCodexModelPickerPane + "\n"
	if got := NewPromptDetector("codex").ClassifySubstate(pane); got != SubstateUsageLimit {
		t.Fatalf("premise: substate=%q, want %q (banner outranks the menu)", got, SubstateUsageLimit)
	}
	if !CodexMenuOpen(pane) {
		t.Fatal("model picker under a usage-limit banner not read as an open menu")
	}
	if CodexMenuOpen("› Ask Codex to do anything\n  gpt-5.6 · ~/work") {
		t.Fatal("plain composer read as an open menu")
	}
}
