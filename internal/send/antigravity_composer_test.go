package send

import (
	"os"
	"strings"
	"testing"
)

const antigravityTestRule = "────────────────────\n"

// An idle Antigravity (agy 1.6.1 and 1.6.3) hides "? for shortcuts" while its
// composer holds text, so the Enter of every message was withheld.
func TestAntigravityDraftFooter(t *testing.T) {
	const status = "                    auto · Gemini Neon · high"
	pane := func(composer, under string) string {
		return "banner\n esc to dismiss\n" + antigravityTestRule + "> " + composer + "\n" + antigravityTestRule + under
	}
	idle := pane("Auto mode: edits & safe commands auto-approved (shift+tab to cycle)", "? for shortcuts"+status+"  \n")
	message := "Harmless test, no tools please.\nline 2 of it\n> a quoted last line"
	own := newOwnText(GateAntigravity, trimmedLines(idle), nil, message)
	if !ComposerAtInput(GateAntigravity, idle) {
		t.Fatal("control: the idle pane is not ready")
	}
	whole := strings.ReplaceAll(message, "\n", "\n  ")
	for name, composer := range map[string]string{
		"wrapped":      "Harmless test, no tools\n  please.\n  line 2 of it\n  > a quoted last line",
		"whole":        whole,
		"folded paste": "[Pasted text #1 +3 lines]",
		"folded row":   "[Pasted text #12 65 chars]",
	} {
		if !composerAtInput(GateAntigravity, pane(composer, status+"\n"), nil, own) {
			t.Errorf("%s: the Enter of our own text is withheld", name)
		}
		if ComposerAtInput(GateAntigravity, pane(composer, status+"\n")) {
			t.Errorf("%s: a draft that is not ours reads as ready", name)
		}
	}
	for name, p := range map[string]string{
		"a fold of 4 lines":        pane("[Pasted text #1 +4 lines]", status+"\n"),
		"a fold of 66 characters":  pane("[Pasted text #1 66 chars]", status+"\n"),
		"still drawing":            pane("Harmless test, no tools please.", status+"\n"),
		"their draft before ours":  pane("wait "+whole, status+"\n"),
		"their draft after ours":   pane(whole+" and", status+"\n"),
		"their draft, then a fold": pane("wait [Pasted text #1 +3 lines]", status+"\n"),
		"a fold, then their draft": pane("[Pasted text #1 +3 lines]\n  and", status+"\n"),
		"two folds":                pane("[Pasted text #1 +3 lines][Pasted text #2 +3 lines]", status+"\n"),
		"someone else's text":      pane("rm -rf build", status+"\n"),
		"one option":               pane("Auto", status+"\n"),
		"menu in the frame":        pane("\nChoose:\n> Yes\n  No", status+"\n"),
		"whole, then a menu":       pane(whole+"\nTrust this folder?\n> Yes\n  No", status+"\n"),
		"whole, menu for a status": pane(whole, "> Yes\n  No\n"),
		"whole, menu under it":     pane(whole, status+"\n> Yes\n  No\n"),
		"choice bar for a status":  pane(whole, "                    ● Allow once · ○ Deny\n"),
		"other status":             pane(whole, "                    auto · Other Model · high\n"),
		"no footer":                pane(whole, ""),
		"empty composer":           pane("", status+"\n"),
	} {
		if composerAtInput(GateAntigravity, p, nil, own) {
			t.Errorf("%s: gets the Enter", name)
		}
	}
	// A message of control characters only leaves nothing to compare.
	if composerAtInput(GateAntigravity, pane("Auto", status+"\n"), nil, newOwnText(GateAntigravity, trimmedLines(idle), nil, "\x1b[0m ")) {
		t.Error("an option gets the Enter of a message without text")
	}
	// A one-option picker whose label starts the message.
	auto := newOwnText(GateAntigravity, trimmedLines(idle), nil, "Automate the build")
	if composerAtInput(GateAntigravity, pane("Auto", status+"\n"), nil, auto) {
		t.Error("an option that starts our message gets the Enter")
	}
}

// The same on recorded screens of agy 1.6.3.
func TestAntigravityRecordedScreens(t *testing.T) {
	screen := func(name string) string {
		b, err := os.ReadFile("testdata/antigravity-1.6.3/" + name + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	const message = "say direct1-end"
	own := newOwnText(GateAntigravity, trimmedLines(screen("rest")), nil, message)
	if !ComposerAtInput(GateAntigravity, screen("rest")) {
		t.Error("the idle screen takes no text")
	}
	if ComposerAtInput(GateAntigravity, screen("own-text")) {
		t.Error("a person's draft on the screen takes text")
	}
	if !composerAtInput(GateAntigravity, screen("own-text"), nil, own) {
		t.Error("our own text gets no Enter")
	}
	if composerAtInput(GateAntigravity, screen("own-text"), nil, newOwnText(GateAntigravity, trimmedLines(screen("rest")), nil, "end")) {
		t.Error("a person's draft gets the Enter of another message")
	}
	if !antigravityTextWaiting(trimmedLines(screen("own-text"))) || antigravityTextWaiting(trimmedLines(screen("rest"))) || antigravityTextWaiting(trimmedLines(screen("question"))) {
		t.Error("text waiting in the box is not told apart from an empty box and a question")
	}
	for _, name := range []string{"question", "sub-agent-box"} {
		if composerAtInput(GateAntigravity, screen(name), nil, own) || ComposerAtInput(GateAntigravity, screen(name)) {
			t.Errorf("%s: takes our keys", name)
		}
	}
}
