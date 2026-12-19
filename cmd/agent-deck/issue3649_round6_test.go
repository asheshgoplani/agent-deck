package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Sixth review round of PR #3649: 48 composers rendered by a private tmux at
// 52 columns: colour carried from the row above, foreground numbers that
// look like background parameters, a status line under a partly visible
// composer, Codex rows wrapped to column 0. Drafts must block; the idle
// controls must clear; "observe" layouts are logged only. cl-carry-ghost
// (a suggestion whose grey starts on the rule above, with no reset on the
// prompt row) holds: that is the fail-closed side and logged only, as is
// cx-carry-reset, a Codex placeholder in light-theme grey (Codex draws its
// placeholder dim; outside a Claude frame grey clears only where the
// mainline reader agrees).
func TestIssue3649_Round6RenderedLayouts(t *testing.T) {
	paths, err := filepath.Glob("testdata/issue3649/round6/*.ansi")
	if err != nil || len(paths) != 48 {
		t.Fatalf("fixture count %d (%v)", len(paths), err)
	}
	for _, p := range paths {
		name := strings.TrimSuffix(filepath.Base(p), ".ansi")
		t.Run(name, func(t *testing.T) {
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			raw := string(b)
			tool := "claude"
			opts := send.ComposerGuardOptions{Strip: tmux.StripANSI, FullBody: send.ClaudeComposerFullBody, Draft: send.ComposerDraft}
			if strings.HasPrefix(name, "cx-") {
				tool = "codex"
				opts.Draft = send.CodexComposerDraft
				opts.FullBody = nil
			}
			g := send.GuardComposerDraft(&mockSendRetryTarget{panes: []string{raw}}, opts)
			d, vis := opts.Draft(raw, tmux.StripANSI)
			want := "block"
			switch name {
			case "cl-stack-history", "cl-carry-reset", "cl-ghost-normal", "cl-hint-control":
				want = "clear"
			case "cl-ghost-indented", "cl-hint-indented", "cl-hint-mixed", "cx-wrap-uniform", "cl-carry-ghost", "cx-carry-reset":
				want = "observe"
			}
			for _, require := range []bool{false, true} {
				m := &mockSendRetryTarget{panes: []string{raw}, sendKeysErr: errors.New("mock typing boundary")}
				res, _ := executeSend(m, tool, "review example", false, sendExecTuning{requireInputPrompt: require})
				t.Logf("%s %s %t %d %t %t %t %t %t %s %q", name, want, require, m.sendKeysCalls, g.Refused, g.ComposerEmpty, g.SuggestionShown, g.ComposerPasteMarkerFree, vis, res.delivery, d)
				if want == "block" && (m.sendKeysCalls > 0 || !g.Refused) {
					t.Error("draft did not block")
				}
				if want == "clear" && g.Refused {
					t.Error("idle guard refused")
				}
			}
		})
	}
}
