package send

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Border-shaped lines that are not Claude's composer must never stand in for
// it. Claude draws both composer rules at column 0 across the pane, with the
// prompt line first inside and only its footer below; transcript output is
// prefixed ("⏺ ", "  ⎿  ") or indented, so it cannot draw either rule. Each
// pane below holds a frame drawn with agent-output indentation where no
// empty composer is: the guard must refuse (no_prompt, or dialog_open under a
// picker) before typing.

const (
	fakeFrameRule = "──────────────────────────────────────────────────────────────"
	indentedFrame = "  ──────────\n  ❯ \n  ──────────"
)

var fakeFramePanes = []struct {
	name string
	raw  string
}{
	{
		// A question picker without its hint line, agent output under it.
		"picker with a frame printed under it",
		"⏺ Bash(rm -rf build)\n" + fakeFrameRule + "\n ☐ Approach\n\nWhich approach should I take?\n\n" +
			"❯ 1. Rewrite\n  2. Incremental\n  3. Type something.\n" + fakeFrameRule + "\n  4. Chat about this\n" + indentedFrame + "\n",
	},
	{
		"output only, a frame printed in it",
		"⏺ Working on it.\n  ⎿  step one\n" + indentedFrame + "\n     step two\n\n⏺ Next I will check the logs.\n",
	},
	{
		// The operator's draft sits in the real box; a second frame is
		// drawn under its footer.
		"busy draft with a frame under the composer",
		"⏺ Running the lanes.\n\n✻ Incubating… (6s · ↓ 51 tokens)\n" + fakeFrameRule + "\n❯ half typed operator note\n" +
			fakeFrameRule + "\n" + indentedFrame + "\n  40k | ~/proj | Opus 5.5\n  ⏵⏵ bypass permissions on · esc to interrupt\n",
	},
	{
		// The operator typed a separator and an indented "❯" line into a
		// multi-line draft.
		"draft holding rule rows",
		"⏺ All 42 tests pass.\n\n" + fakeFrameRule + "\n❯ notes for later\n" + indentedFrame + "\n" + fakeFrameRule + "\n  ? for shortcuts\n",
	},
}

func TestComposerReadiness_RefusesBorderLinesThatAreNotTheComposer(t *testing.T) {
	for _, tc := range fakeFramePanes {
		t.Run(tc.name, func(t *testing.T) {
			for name, r := range map[string]ComposerReadiness{
				"ComposerEmptyWhileBusy": ComposerEmptyWhileBusy(tc.raw),
				"ClaudeComposerReady":    ClaudeComposerReady(tc.raw),
			} {
				if r.Ready {
					t.Errorf("%s: ready on a pane with no empty composer: %+v", name, r)
				}
			}
			if r := ComposerEmptyWhileBusy(tc.raw); r.Code != ComposerCodeNoPrompt && r.Code != ComposerCodeDialog {
				t.Errorf("ComposerEmptyWhileBusy code = %q, want %q (or %q under a picker)", r.Code, ComposerCodeNoPrompt, ComposerCodeDialog)
			}
			// The draft guard (every send, guarded or not) must not see an
			// empty box either.
			if composerProvenanceFree(tc.raw, tmux.StripANSI, ComposerDraft) {
				t.Errorf("draft guard would type: ComposerDraft reads an empty composer")
			}
		})
	}
}

// The frame rules must not cost a real composer anything: output above it
// that is shaped like a border, a frame printed in the transcript, and the
// session-name top borders all still read as the empty box they are.
func TestComposerReadiness_RealComposerUnderBorderShapedOutput(t *testing.T) {
	footer := "\n  40k | ~/proj | Opus 5.5\n  ⏵⏵ bypass permissions on · esc to interrupt\n"
	above := "⏺ Here is the plan:\n  ──────────\n  ❯ \n  ──────────\n⏺ see the table below… ─\n\n✻ Incubating… (6s · ↓ 51 tokens)\n"
	for _, top := range []string{
		fakeFrameRule,
		"──────────────────────────────────────────────── my-session ─",
		titleFilledTop,
	} {
		raw := above + top + "\n\x1b[39m❯ \n" + fakeFrameRule + footer
		if r := ComposerEmptyWhileBusy(raw); !r.Ready {
			t.Errorf("top %q: got %+v, want ready", strings.TrimSpace(tmux.StripANSI(top)), r)
		}
		if !composerProvenanceFree(raw, tmux.StripANSI, ComposerDraft) {
			t.Errorf("top %q: draft guard refuses an empty composer", strings.TrimSpace(tmux.StripANSI(top)))
		}
	}
}
