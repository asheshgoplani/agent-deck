package tmux

// Issue #3463: Codex opened on its "Hooks need review" startup dialog read as
// plain "waiting" with no substate, exactly like a Codex session that had
// finished its turn, so nothing showed the session was blocked on the
// operator. The dialog's footer is the compact key-hint row
// "enter confirm · esc skip", which codexInteractiveMenuMarkers did not know.
//
// The frames under testdata/issue3463 are real `tmux capture-pane -p -e`
// captures of Codex CLI 0.162.1 started in a throwaway HOME (paths replaced):
// the hooks-review dialog at 120 and 60 columns, the hooks browser and the
// per-hook review page it opens, and the other startup dialogs drawn with the
// same footer style (update prompt, folder trust) or before the composer
// exists at all (sign-in).

import (
	"os"
	"path/filepath"
	"testing"
)

func issue3463Frame(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "issue3463", name+".txt"))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return StripANSI(string(b))
}

// issue3463ReportedPane is the dialog as the issue reports it (Codex 0.172.0).
const issue3463ReportedPane = "  Hooks need review\n" +
	"  1 hook is new or changed.\n" +
	"  Hooks can run outside the sandbox after you trust them.\n" +
	"\n" +
	"› 1. Review hooks\n" +
	"  2. Trust all and continue\n" +
	"  3. Continue without trusting (hooks won't run)\n" +
	"\n" +
	"  enter confirm · esc skip\n"

func TestIssue3463_CodexStartupDialogsAreInteractiveMenus(t *testing.T) {
	frames := map[string]string{"reported 0.172.0 hooks review": issue3463ReportedPane}
	for _, name := range []string{
		"codex-0.162.1-hooks-review-w120",
		"codex-0.162.1-hooks-review-w60",
		"codex-0.162.1-hooks-browser-w120",
		"codex-0.162.1-hooks-event-w120",
		"codex-0.162.1-update-w120",
		"codex-0.162.1-trust-dir-w120",
		"codex-0.162.1-login-w120",
	} {
		frames[name] = issue3463Frame(t, name)
	}
	for name, pane := range frames {
		t.Run(name, func(t *testing.T) {
			if got := NewPromptDetector("codex").ClassifySubstate(pane); got != SubstateInteractiveMenu {
				t.Fatalf("substate=%q, want %q", got, SubstateInteractiveMenu)
			}
		})
	}
}

// The footers count only as the dialog's own key-hint row. A reply or a
// composer draft that mentions them inside a sentence, and the idle
// composer's own hint row, are not a dialog.
func TestIssue3463_CodexDialogFooterInProseIsNotAMenu(t *testing.T) {
	idle, err := os.ReadFile(filepath.Join("testdata", "pane_status", "codex-idle.txt"))
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"idle composer": string(idle),
		"idle composer with hint row": "• Worked for 2m 3s\n\n› Ask Codex to do anything\n\n" +
			"  test-model default · /home/user/project\n  ← for agents · ? for shortcuts      ⚠ 1 warning · f2 to view\n",
		"reply quoting footer": "• The dialog footer reads enter confirm · esc skip and then t trust · esc back.\n" +
			"  Press enter to continue once you are done.\n\n› Ask Codex to do anything\n\n  test-model default · /home/user/project\n",
		"draft quoting footer": "• Done.\n\n› why does it say enter continue · esc skip\n\n  test-model default · /home/user/project\n",
	}
	for name, pane := range cases {
		t.Run(name, func(t *testing.T) {
			if got := NewPromptDetector("codex").ClassifySubstate(pane); got == SubstateInteractiveMenu {
				t.Fatalf("substate=%q for a pane with no open dialog", got)
			}
		})
	}
}
