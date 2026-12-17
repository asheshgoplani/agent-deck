package send

import (
	"regexp"
	"strings"
	"testing"
	"time"
)

// The fixtures below are the VERBATIM bytes captured from a live Claude Code
// 2.1.212 session (agent-deck v1.9.73) via `tmux capture-pane -p -e` while
// reproducing the ghost-submit bug on 2026-07-19. Keep them byte-exact —
// they are the regression evidence for this class of defect.
const (
	// Composer holding Claude's dim autosuggestion (the ghost).
	fixtureGhostComposer = "\x1b[39m❯ \x1b[2mNow reply with exactly the word: pineapple\x1b[0m"

	// Composer holding a real operator draft — no dim attribute anywhere.
	fixtureRealDraftComposer = "\x1b[39m❯ REALDRAFT typed by a human"

	// Composer with nothing in it.
	fixtureEmptyComposer = "\x1b[39m❯ "

	// An ALREADY-SUBMITTED message line (scrollback history), rendered in
	// bright white on a highlight background. Must never read as dim.
	fixtureSubmittedHistory = "\x1b[38;5;239m\x1b[48;5;237m❯ \x1b[38;5;231mNow reply with exactly the word: mango\x1b[39m"
)

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)

func stripANSI(s string) string { return ansiRe.ReplaceAllString(s, "") }

// pane wraps composer lines in the surrounding pane furniture.
func pane(composerLines ...string) string {
	div := "\x1b[38;5;244m" + strings.Repeat("─", 40) + "\x1b[39m"
	return "some prior output\n" + fixtureSubmittedHistory + "\n" + div + "\n" +
		strings.Join(composerLines, "\n") + "\n" + div + "\n  auto mode on\n"
}

func TestComposerBodyIsSuggestion_DimGhostIsDetected(t *testing.T) {
	if !ComposerBodyIsSuggestion(pane(fixtureGhostComposer)) {
		t.Fatal("dim autosuggestion must be detected as a suggestion")
	}
}

func TestComposerBodyIsSuggestion_RealDraftIsNotASuggestion(t *testing.T) {
	if ComposerBodyIsSuggestion(pane(fixtureRealDraftComposer)) {
		t.Fatal("a real operator draft must NOT be classified as a suggestion")
	}
}

func TestComposerBodyIsSuggestion_EmptyComposer(t *testing.T) {
	if ComposerBodyIsSuggestion(pane(fixtureEmptyComposer)) {
		t.Fatal("empty composer must not be classified as a suggestion")
	}
}

// The composer is the LAST marker line; a dim-rendered line earlier in the
// scrollback must not leak into the classification.
func TestComposerBodyIsSuggestion_UsesLastMarkerLine(t *testing.T) {
	stale := "\x1b[39m❯ \x1b[2mstale suggestion from earlier\x1b[0m"
	if ComposerBodyIsSuggestion(pane(stale, fixtureRealDraftComposer)) {
		t.Fatal("classification must use the last marker line, not stale scrollback")
	}
}

// Regression: SGR 38;5;N is an extended-colour introducer. Colour index 2
// must not be mistaken for the dim attribute.
func TestComposerBodyIsSuggestion_ExtendedColourIndexTwoIsNotDim(t *testing.T) {
	line := "\x1b[39m❯ \x1b[38;5;2mgreen but genuinely typed"
	if ComposerBodyIsSuggestion(pane(line)) {
		t.Fatal("38;5;2 is colour index 2, not the dim attribute")
	}
}

// Regression: truecolour 38;2;R;G;B likewise consumes its own parameters.
func TestComposerBodyIsSuggestion_TrueColourIsNotDim(t *testing.T) {
	line := "\x1b[39m❯ \x1b[38;2;10;20;30mtruecolour typed text"
	if ComposerBodyIsSuggestion(pane(line)) {
		t.Fatal("38;2;R;G;B is truecolour, not the dim attribute")
	}
}

func TestComposerBodyIsSuggestion_DimResetBeforeBodyIsNotASuggestion(t *testing.T) {
	line := "\x1b[2m\x1b[22m❯ text after dim was reset"
	if ComposerBodyIsSuggestion(pane(line)) {
		t.Fatal("SGR 22 resets dim; body must read as real input")
	}
}

func TestComposerDraft_GhostYieldsNoDraft(t *testing.T) {
	draft, visible := ComposerDraft(pane(fixtureGhostComposer), stripANSI)
	if !visible {
		t.Fatal("expected the composer to be visible")
	}
	if draft != "" {
		t.Fatalf("autosuggestion must yield an empty draft, got %q", draft)
	}
}

func TestComposerDraft_RealDraftPreserved(t *testing.T) {
	draft, visible := ComposerDraft(pane(fixtureRealDraftComposer), stripANSI)
	if !visible {
		t.Fatal("expected the composer to be visible")
	}
	if draft != "REALDRAFT typed by a human" {
		t.Fatalf("real operator draft must be preserved verbatim, got %q", draft)
	}
}

func TestComposerHasDraft_DimVsReal(t *testing.T) {
	if ComposerHasDraft(pane(fixtureGhostComposer), stripANSI) {
		t.Fatal("autosuggestion must not report a draft")
	}
	if !ComposerHasDraft(pane(fixtureRealDraftComposer), stripANSI) {
		t.Fatal("real draft must report a draft")
	}
}

// THE regression test for the reported bug: with only a dim autosuggestion in
// the composer, the guard must pass straight through — no hold, no Ctrl+C, and
// crucially no SavedDraft, because SavedDraft is what executeSend later types
// back into the composer as real committable text.
func TestGuardComposerDraft_IgnoresDimAutosuggestion(t *testing.T) {
	target := &fakeGuardTarget{captures: []string{pane(fixtureGhostComposer)}}
	res := GuardComposerDraft(target, ComposerGuardOptions{
		HoldWait: time.Second, PollInterval: time.Millisecond, ClearWait: time.Millisecond,
		Strip: stripANSI,
	})
	if res.SavedDraft != "" {
		t.Fatalf("autosuggestion must never be saved as a draft (it would be retyped as real text), got %q", res.SavedDraft)
	}
	if res.DraftCleared || res.ClearFailed {
		t.Fatalf("autosuggestion must not trigger the clear path, got %+v", res)
	}
	if target.ctrlCCalls != 0 {
		t.Fatalf("must not Ctrl+C for an autosuggestion, got %d calls", target.ctrlCCalls)
	}
	if target.captureCalls != 1 {
		t.Fatalf("expected a single capture, got %d", target.captureCalls)
	}
}

// The #1409 protection must survive intact: a real draft carrying ANSI colour
// is still held, then refused without modification.
func TestGuardComposerDraft_StillGuardsRealDraftWithANSI(t *testing.T) {
	target := &fakeGuardTarget{captures: []string{pane(fixtureRealDraftComposer)}, clearOnCtrlC: true}
	res := GuardComposerDraft(target, ComposerGuardOptions{HoldWait: time.Millisecond, PollInterval: time.Millisecond, Strip: stripANSI})
	if !res.Refused || res.SavedDraft != "" || res.DraftCleared || target.ctrlCCalls != 0 {
		t.Fatalf("real draft must remain untouched: %+v, interrupts=%d", res, target.ctrlCCalls)
	}
}

// ---------------------------------------------------------------------------
// Issue #1777 — the inverse gap: suggestions that render normal-coloured, and
// suggestions rendered grey instead of dim. Composer lines below mirror the
// reporter's `tmux capture-pane -e -p` evidence.
// ---------------------------------------------------------------------------

const (
	// Suggestion rendered bright-black (SGR 90) instead of dim — a Claude
	// build / terminal profile rendering the ghost in grey defeats a
	// dim-only check.
	fixtureGreyBrightBlackComposer = "\x1b[39m❯ \x1b[90mupgrade agent-deck on carrollton and archive the five error sessions\x1b[0m"

	// Same ghost via 256-colour grey (colour index 8, bright black).
	fixtureGrey256Composer = "\x1b[39m❯ \x1b[38;5;8mprune the stale cluster\x1b[0m"

	// A suggestion that MATERIALIZED as real, normal-coloured (\e[39m)
	// unsubmitted input — the #1777 defect case. Colour alone cannot prove
	// this is not an operator draft, so it must be treated as one for
	// guard purposes but must NEVER be submitted by a bare Enter.
	fixtureMaterializedComposer = "\x1b[39m❯ wrap up the session — anything left uncommitted?"
)

func TestComposerBodyIsSuggestion_GreyBrightBlackIsDetected(t *testing.T) {
	if !ComposerBodyIsSuggestion(pane(fixtureGreyBrightBlackComposer)) {
		t.Fatal("SGR 90 (bright-black) autosuggestion must be detected as a suggestion")
	}
}

func TestComposerBodyIsSuggestion_Grey256IsDetected(t *testing.T) {
	if !ComposerBodyIsSuggestion(pane(fixtureGrey256Composer)) {
		t.Fatal("38;5;8 (256-colour grey) autosuggestion must be detected as a suggestion")
	}
}

// Grey reset back to the default foreground before the body means the body is
// real input, not a ghost.
func TestComposerBodyIsSuggestion_GreyResetBeforeBodyIsNotASuggestion(t *testing.T) {
	line := "\x1b[90m❯ \x1b[39mreal typed text after grey marker"
	if ComposerBodyIsSuggestion(pane(line)) {
		t.Fatal("SGR 39 resets the foreground; body must read as real input")
	}
}

// A non-grey 256-colour foreground must not be classified as a ghost.
func TestComposerBodyIsSuggestion_NonGrey256IsNotASuggestion(t *testing.T) {
	line := "\x1b[39m❯ \x1b[38;5;231mbright white typed text"
	if ComposerBodyIsSuggestion(pane(line)) {
		t.Fatal("38;5;231 is bright white, not the suggestion grey")
	}
}

func TestComposerDraft_GreyGhostsYieldNoDraft(t *testing.T) {
	for _, fixture := range []string{fixtureGreyBrightBlackComposer, fixtureGrey256Composer} {
		draft, visible := ComposerDraft(pane(fixture), stripANSI)
		if !visible {
			t.Fatal("expected the composer to be visible")
		}
		if draft != "" {
			t.Fatalf("grey autosuggestion must yield an empty draft, got %q", draft)
		}
	}
}

// Grey ghosts must pass straight through the guard exactly like dim ones:
// no SavedDraft (it would be retyped back as real committable text).
func TestGuardComposerDraft_IgnoresGreyAutosuggestion(t *testing.T) {
	target := &fakeGuardTarget{captures: []string{pane(fixtureGreyBrightBlackComposer)}}
	res := GuardComposerDraft(target, ComposerGuardOptions{
		HoldWait: time.Second, PollInterval: time.Millisecond, ClearWait: time.Millisecond,
		Strip: stripANSI,
	})
	if res.SavedDraft != "" {
		t.Fatalf("grey autosuggestion must never be saved as a draft, got %q", res.SavedDraft)
	}
	if target.ctrlCCalls != 0 {
		t.Fatalf("must not Ctrl+C for a grey autosuggestion, got %d calls", target.ctrlCCalls)
	}
}

// The #1777 capture race: the hold-bound sample catches the suggestion in the
// sub-frame where its text is painted but the dim SGR has not landed, so it
// reads as an operator draft. The guard must re-capture before saving; the
// settled capture shows the dim attribute and nothing may be saved — a saved
// "draft" here is what executeSend later types back as real, normal-coloured
// stranded text that a bare Enter would submit.
func TestGuardComposerDraft_MidRenderSuggestionIsNotSaved(t *testing.T) {
	target := &fakeGuardTarget{captures: []string{
		pane(fixtureMaterializedComposer), // mid-render: no dim SGR yet
		pane("\x1b[39m❯ \x1b[2mwrap up the session — anything left uncommitted?\x1b[0m"),
	}}
	res := GuardComposerDraft(target, ComposerGuardOptions{
		HoldWait: 0, PollInterval: time.Millisecond, ClearWait: time.Millisecond,
		Strip: stripANSI,
	})
	if res.SavedDraft != "" {
		t.Fatalf("mid-render suggestion must not be saved (it would be restored as real text), got %q", res.SavedDraft)
	}
	if target.ctrlCCalls != 0 {
		t.Fatalf("must not Ctrl+C when the re-capture reclassifies the content, got %d calls", target.ctrlCCalls)
	}
	if target.captureCalls != 2 {
		t.Fatalf("expected the save step to re-capture (2 captures), got %d", target.captureCalls)
	}
}

// Reconfirmation must preserve a real draft that remains in the composer.
func TestGuardComposerDraft_ReconfirmStillPreservesRealDraft(t *testing.T) {
	target := &fakeGuardTarget{captures: []string{pane(fixtureRealDraftComposer)}, clearOnCtrlC: true}
	res := GuardComposerDraft(target, ComposerGuardOptions{HoldWait: time.Millisecond, PollInterval: time.Millisecond, Strip: stripANSI})
	if !res.Refused || res.SavedDraft != "" || res.DraftCleared || target.ctrlCCalls != 0 {
		t.Fatalf("real draft must remain untouched: %+v, interrupts=%d", res, target.ctrlCCalls)
	}
}

// Issue #3643: Claude Code's light theme paints the prompt suggestion in
// 256-colour grey 38;5;240 (capture-pane -e from Claude Code 2.1.348/2.1.351).
// Grey is classified by colour band, not by one index.
func TestComposerBodyIsSuggestion_Issue3643_GreyBands(t *testing.T) {
	suggestion := []struct{ name, sgr string }{
		{"light theme capture 240", "\x1b[38;5;240m"},
		{"ramp low edge 238", "\x1b[38;5;238m"},
		{"ramp 244", "\x1b[38;5;244m"},
		{"ramp high edge 246", "\x1b[38;5;246m"},
		{"truecolour grey 88", "\x1b[38;2;88;88;88m"},
		{"truecolour slight tint", "\x1b[38;2;100;104;100m"},
	}
	for _, c := range suggestion {
		t.Run("suggestion/"+c.name, func(t *testing.T) {
			line := "\x1b[39m❯ " + c.sgr + "yes, mark it ready for review\x1b[39m"
			if !ComposerBodyIsSuggestion(pane(line)) {
				t.Fatalf("%q must read as a suggestion", c.sgr)
			}
		})
	}
	draft := []struct{ name, sgr string }{
		{"default fg", "\x1b[39m"},
		{"bright white 231", "\x1b[38;5;231m"},
		{"ramp 232 near black", "\x1b[38;5;232m"},
		{"ramp 237", "\x1b[38;5;237m"},
		{"ramp 247", "\x1b[38;5;247m"},
		{"ramp 250 light text", "\x1b[38;5;250m"},
		{"ramp 255 near white", "\x1b[38;5;255m"},
		{"cube red 196", "\x1b[38;5;196m"},
		{"truecolour near black", "\x1b[38;2;10;20;30m"},
		{"truecolour light 220", "\x1b[38;2;220;220;220m"},
		{"truecolour saturated mid", "\x1b[38;2;99;168;248m"},
		{"truecolour tinted mid", "\x1b[38;2;100;130;100m"},
	}
	for _, c := range draft {
		t.Run("draft/"+c.name, func(t *testing.T) {
			line := "\x1b[39m❯ " + c.sgr + "typed by a person\x1b[39m"
			if ComposerBodyIsSuggestion(pane(line)) {
				t.Fatalf("%q must stay an operator draft", c.sgr)
			}
		})
	}
}

// A draft whose FIRST run is mid-grey (a paste/image chip, a styled token)
// but which continues in normal colour is a draft: only a body where every
// visible cell is suggestion-grey or dim is a suggestion.
func TestComposerBodyIsSuggestion_Issue3643_GreyFirstRunThenPlainIsADraft(t *testing.T) {
	const e = "\x1b"
	bodies := []struct{ name, body string }{
		{"grey240 first cell, rest plain", e + "[38;5;240mf" + e + "[39mix the login bug"},
		{"grey240 paste chip then text", e + "[38;5;240m[Pasted text #1 +3 lines]" + e + "[39m please fix this"},
		{"grey244 image chip then text", e + "[38;5;244m[Image #1]" + e + "[39m what is this"},
		{"rgb grey chip then text", e + "[38;2;136;136;136m[Image #1]" + e + "[39m what is this"},
		{"bright-black first cell, rest plain", e + "[38;5;8mf" + e + "[39mix the login bug"},
		{"90 chip then text", e + "[90m[Image #1]" + e + "[39m what is this"},
		{"dim first cell, rest plain", e + "[2mf" + e + "[22mix the login bug"},
	}
	for _, marker := range []string{"❯ ", "› "} {
		for _, b := range bodies {
			t.Run(marker+b.name, func(t *testing.T) {
				if ComposerBodyIsSuggestion(pane(e + "[39m" + marker + b.body)) {
					t.Fatalf("%q must stay an operator draft", b.body)
				}
			})
		}
	}
}
