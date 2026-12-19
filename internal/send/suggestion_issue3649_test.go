package send

import (
	"os"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Regression tests for the PR #3649 review (issue #3643 rework). The guard
// must fail closed: a composer is a suggestion only when the WHOLE input box
// has a recognized suggestion shape. Every layout below is an operator draft
// that an earlier revision read as an empty composer, letting an automated
// send type into it.

const (
	review3649Grey   = "\x1b[38;5;240m"
	review3649Normal = "\x1b[39m"
	review3649Paste  = "[Pasted text #1 +3 lines]"
	review3649Image  = "[Image #1]"
	review3649Cursor = "\x1b[7m \x1b[0m"
	review3649Dim    = "\x1b[2m"
	review3649Inv    = "\x1b[7m"
)

// review3649Drafts are composer bodies (after "❯ ") that hold operator
// input. Rows after the first are continuation rows inside the input box.
var review3649Drafts = []struct{ name, body string }{
	{"chip-same-row", review3649Grey + review3649Paste + review3649Normal + " please check 界" + review3649Cursor},
	{"chip-next-row", review3649Grey + review3649Paste + review3649Normal + "\n  please check 界" + review3649Cursor},
	{"chip-blank-row", review3649Grey + review3649Paste + review3649Normal + "\n\n  please check 界" + review3649Cursor},
	{"image-next-row", "\x1b[38;2;136;136;136m" + review3649Image + review3649Normal + "\n  please check 界" + review3649Cursor},
	{"grey-next-row-plain-no-reset", review3649Grey + "suggested words\x1b[0m\n  typed"},
	{"chip-alone", review3649Grey + review3649Paste + review3649Normal + review3649Cursor},
	{"truncated-chip-alone", review3649Grey + "[...Truncated text #1 +200 lines...]" + review3649Normal},
	{"lowercase-image-alone", review3649Dim + "[image 640x480 PNG]\x1b[0m"},
	{"image-alone", review3649Grey + review3649Image + review3649Normal + review3649Cursor},
	{"chip-alone-no-cursor", review3649Grey + review3649Paste + review3649Normal},
	{"wide-first-then-chip", "界 " + review3649Grey + review3649Paste + review3649Normal + review3649Cursor},
	{"inverse-first-then-chip", review3649Inv + "a\x1b[0m " + review3649Grey + review3649Image + review3649Normal},
	{"inverse-first-then-grey-text", review3649Inv + "a\x1b[0m " + review3649Grey + "bcdef" + review3649Normal},
	{"plain-first-gap-grey-text", "a " + review3649Grey + "bcdef" + review3649Normal},
	{"middle-cursor", review3649Grey + "fo" + review3649Normal + review3649Inv + "o\x1b[0m" + review3649Grey + "bar" + review3649Normal},
	{"grey-text-end-cursor", review3649Grey + "typed 界" + review3649Normal + review3649Cursor},
	{"dim-text-end-cursor", review3649Dim + "typed 界\x1b[22m" + review3649Normal + review3649Cursor},
	{"mixed-grey-dim-end-cursor", review3649Grey + "a" + review3649Normal + review3649Dim + "界\x1b[22m" + review3649Cursor},
	{"cursor-before-grey-text", review3649Cursor + review3649Grey + "typed" + review3649Normal},
	{"inverse-short", review3649Inv + "y\x1b[0m" + review3649Grey + "e" + review3649Normal},
	{"native-short", "y" + review3649Grey + "e" + review3649Normal},
	{"native-sigil", "/" + review3649Grey + "compact" + review3649Normal},
	{"inverse-sigil", review3649Inv + "/\x1b[0m" + review3649Grey + "compact" + review3649Normal},
	{"dim-with-plain-tail", review3649Dim + "yes\x1b[22m, check"},
	{"dim-with-plain-wide-tail", review3649Dim + "yes\x1b[22m界"},
	{"plain", "please check 界" + review3649Cursor},
}

// review3649Suggestions are the suggestion renderings that must keep
// clearing the guard, light theme (#3643) included.
var review3649Suggestions = []struct{ name, row string }{
	{"dim", fixtureGhostComposer},
	{"bright-black", fixtureGreyBrightBlackComposer},
	{"grey-256-8", fixtureGrey256Composer},
	{"2295-focused", fixture2295GhostFocused},
	{"2295-native", fixture2295GhostNative},
	{"2295-unfocused", fixture2295GhostUnfocused},
	{"light-theme-3643", "❯ " + review3649Grey + "yes, mark it ready for review" + review3649Normal},
	{"dim-reset", "❯ " + review3649Dim + "add a subtract function\x1b[0m"},
	{"dim-markdown-images", "❯ " + review3649Dim + "add [images] to the docs page\x1b[0m"},
	{"focused-truecolor-grey", "❯ \x1b[7mR\x1b[0m\x1b[38;2;128;128;128mun the release checklist\x1b[0m"},
	{"wrapped-grey", "❯ " + review3649Grey + "yes, mark it ready for review and then\n  check the release notes" + review3649Normal},
}

func review3649Guard(raw string) (ComposerGuardResult, *scriptedGuardTarget) {
	p := &scriptedGuardTarget{captures: []string{raw}}
	return GuardComposerDraft(p, ComposerGuardOptions{Strip: tmux.StripANSI, FullBody: ClaudeComposerFullBody}), p
}

func TestIssue3649_DraftLayoutsBlockTheGuard(t *testing.T) {
	for _, tc := range review3649Drafts {
		t.Run(tc.name, func(t *testing.T) {
			raw := pane("❯ " + tc.body)
			if ComposerBodyIsSuggestion(raw) {
				t.Errorf("draft read as a suggestion")
			}
			if body, ok := ClaudeComposerFullBody(raw, tmux.StripANSI); ok && FullBodyEmpty(body) {
				t.Errorf("full body read as empty: %q", body)
			}
			g, _ := review3649Guard(raw)
			if !g.Refused || g.ComposerEmpty || g.SuggestionShown {
				t.Errorf("guard must refuse a draft: %+v", g)
			}
			if strings.Contains(tc.body, review3649Paste) && g.ComposerPasteMarkerFree {
				t.Errorf("paste-marker evidence lost: %+v", g)
			}
		})
	}
}

func TestIssue3649_SuggestionsStillClear(t *testing.T) {
	for _, tc := range review3649Suggestions {
		t.Run(tc.name, func(t *testing.T) {
			raw := pane(tc.row)
			if !ComposerBodyIsSuggestion(raw) {
				t.Fatalf("suggestion not recognized")
			}
			g, _ := review3649Guard(raw)
			if g.Refused || !g.SuggestionShown || !g.ComposerEmpty {
				t.Errorf("suggestion must clear the guard: %+v", g)
			}
		})
	}
}

// A real 27-column tmux pane wrapped a grey paste chip and plain text onto
// two rows. The plain continuation row must block.
func TestIssue3649_WrappedTmuxCaptureBlocks(t *testing.T) {
	b, err := os.ReadFile("testdata/issue3649_wrapped_chip.ansi")
	if err != nil {
		t.Fatal(err)
	}
	raw := string(b)
	text, ok := CurrentComposerPrompt(tmux.StripANSI(raw))
	if !ok || !strings.Contains(text, "please check 界") {
		t.Fatalf("unreadable test pane %q", text)
	}
	g, _ := review3649Guard(raw)
	if !g.Refused || g.ComposerEmpty || g.ComposerPasteMarkerFree {
		t.Errorf("a visible paste marker and plain continuation must block typing: %+v", g)
	}
}

func TestIssue3649_CodexContinuationRowsAreDecided(t *testing.T) {
	const footer = "\n\n  gpt-6 · project\n"
	const twoRowFooter = "\n\n  \x1b[38;5;223mGPT-6.1-Sol low Fast\x1b[39m · ~/work/proj\n  \x1b[1m←\x1b[0m for agents · \x1b[1m?\x1b[0m for shortcuts\n"
	for _, tc := range []struct {
		name, raw string
		draft     bool
	}{
		{"chip-then-draft-row", "› " + review3649Grey + review3649Paste + review3649Normal + "\n  operator draft" + footer, true},
		{"chip-alone", "› " + review3649Grey + review3649Paste + review3649Normal + footer, true},
		{"dim-placeholder", "› " + review3649Dim + "Ask Codex to do anything\x1b[0m" + footer, false},
		{"dim-suggestion", "› " + review3649Dim + "Explain this codebase\x1b[0m" + footer, false},
		{"plain-placeholder", "› Ask Codex to do anything" + footer, false},
		{"placeholder-then-row", "› Ask Codex to do anything\n  operator draft" + footer, true},
		{"chip-blank-row-then-draft", "› " + review3649Grey + review3649Paste + review3649Normal + "\n\n  operator draft" + footer, true},
		{"dim-placeholder-three-row-footer", "› " + review3649Dim + "Ask Codex to do anything\x1b[0m" + twoRowFooter + "  ⚠ 3 warnings · f2 to view\n", false},
		{"draft-dot-row-before-one-row-footer", "› " + review3649Grey + "token\x1b[0m\n\n  keep · my draft\n  gpt-6 · project\n", true},
		{"draft-row-before-two-row-footer-no-gap", "› " + review3649Grey + "token\x1b[0m\n\n  keep · my draft\n  gpt-6 · project\n  ← for agents · ? for shortcuts\n", true},
		{"dim-placeholder-two-row-footer", "› " + review3649Dim + "Ask Codex to do anything\x1b[0m" + twoRowFooter, false},
		{"dim-suggestion-two-row-footer", "› " + review3649Dim + "Explain this codebase\x1b[0m" + twoRowFooter, false},
		{"chip-then-draft-two-row-footer", "› " + review3649Grey + review3649Paste + review3649Normal + "\n  operator draft" + twoRowFooter, true},
		{"dim-footer-without-blank-row", "› " + review3649Dim + "Explain this codebase\x1b[0m\n  gpt-6 · project\n", false},
		{"dim-then-typed-row-footer-without-blank-row", "› " + review3649Dim + "Explain this codebase\x1b[0m\n  typed row\n  gpt-6 · project\n", true},
		{"chip-blank-row-typed-footer-without-blank-row", "› " + review3649Grey + review3649Paste + review3649Normal + "\n\n  typed row\n  gpt-6 · project\n", true},
		{"dim-blank-row-three-trailing-rows", "› " + review3649Dim + "Explain this codebase\x1b[0m\n\n  typed row" + twoRowFooter, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			draft, visible := CodexComposerDraft(tc.raw, tmux.StripANSI)
			if !visible {
				t.Fatal("composer not visible")
			}
			if (draft != "") != tc.draft {
				t.Errorf("draft=%q, want draft=%v", draft, tc.draft)
			}
		})
	}
}
