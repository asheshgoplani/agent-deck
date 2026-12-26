package send

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

func overlayScreen(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("testdata/overlays/" + name + ".ansi")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// A dialog of OpenCode is seen by its panel also when its head has no close
// label, before the first key and before Enter. The same screens without a
// dialog have no such panel.
func TestOpenCodeDialogWithoutAKnownHead(t *testing.T) {
	label := regexp.MustCompile(`esc/enter|esc`)
	for _, name := range []string{"opencode-100-help", "opencode-80-palette", "opencode-100-sessions", "opencode-home-status"} {
		screen := label.ReplaceAllString(overlayScreen(t, name), "xyz")
		if tmux.OpenCodeDialogOpen(tmux.StripANSI(screen)) {
			t.Fatalf("%s: the head still names the dialog", name)
		}
		pane := &boxPane{before: screen, after: screen}
		if err := sendTo(pane, GateOpenCode, "hello there"); !errors.Is(err, ErrInputBoundary) || len(pane.sent) != 0 {
			t.Errorf("%s: sent %q, error %v", name, pane.sent, err)
		}
		pane = &boxPane{before: overlayScreen(t, "opencode-100-start"), after: screen}
		if err := sendTo(pane, GateOpenCode, "hello there"); !errors.Is(err, ErrInputBoundary) || len(pane.sent) != 1 {
			t.Errorf("%s before Enter: sent %q, error %v", name, pane.sent, err)
		}
	}
	for _, name := range []string{"opencode-100-start", "opencode-100-rest"} {
		if screen := overlayScreen(t, name); openCodeDialog(screen) {
			t.Errorf("%s: a dialog without one", name)
		}
	}
}

// A panel above an intact box that is no dialog of OpenCode's own is judged
// like one at the input surface; the same rows in the conversation are not.
func TestPanelAboveTheInputBox(t *testing.T) {
	for _, tool := range []string{"opencode", "gemini", "copilot"} {
		raw, err := os.ReadFile("testdata/input_boxes/" + tool + "-80-rest.txt")
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(raw), "\n")
		box, ok := findInputBox(tool, trimmedLines(string(raw)))
		if !ok || box.top < 9 {
			t.Fatalf("%s: box %v at %d", tool, ok, box.top)
		}
		for indent, keys := range map[int]int{24: 0, 2: 2} {
			screen := append([]string(nil), lines...)
			for i, row := range []string{"Run this command?", "> 1. Yes", "  2. No, cancel"} {
				screen[box.top-8+i] = strings.Repeat(" ", indent) + row
			}
			pane := &boxPane{before: strings.Join(screen, "\n"), after: strings.Join(screen, "\n")}
			_ = sendTo(pane, tool, "1")
			if len(pane.sent) > 0 != (keys > 0) {
				t.Errorf("%s, panel at column %d: sent %q", tool, indent, pane.sent)
			}
		}
	}
}

// Rows below the box beyond its footer are a list for our own command or file
// only when one of them names it: a mail address in the text opens nothing.
func TestRowsBelowTheBoxNeedOurWord(t *testing.T) {
	rows := []string{"  notes.txt", "  other.txt", "  third.txt", "  more"}
	for message, want := range map[string]bool{
		"read @notes.txt": true, "/notes": true, "read @absent.txt": false, "ask me@notes.txt.example about it": false, "notes": false, "@": false,
	} {
		own := &ownText{text: message, want: squash(message)}
		if got := own.listed(rows); got != want {
			t.Errorf("%q: %v, want %v", message, got, want)
		}
	}
}

// Gemini counts a folded paste in UTF-16 units and a line break at the end as
// a line.
func TestFoldMarkerCountsLikeTheProgram(t *testing.T) {
	has := func(text, marker string) bool {
		for _, m := range linesOrChars(text) {
			if m == marker {
				return true
			}
		}
		return false
	}
	if text := strings.Repeat("a", 600) + "\ndone 🚀"; !has(text, "608 chars") || has(text, "607 chars") {
		t.Errorf("emoji: %q", linesOrChars(text))
	}
	if text := strings.Repeat("x\n", 6); !has(text, "7 lines") || !has(text, "6 lines") {
		t.Errorf("line break at the end: %q", linesOrChars(text))
	}
}

// slowPane shows the typed text only at its n-th look after the first key.
type slowPane struct {
	boxPane
	looks, late int
	start       func() string // the screen before the first key; nil: before
}

func (p *slowPane) CapturePaneFresh() (string, error) {
	if len(p.sent) == 0 {
		if p.start != nil {
			return p.start(), nil
		}
		return p.before, nil
	}
	if p.looks++; p.looks <= p.late {
		return p.before, nil
	}
	return p.after, nil
}

func (p *slowPane) SendKeysAndEnterChecked(keys string, _ func() (string, error), check tmux.PostPasteCheck) error {
	return p.boxPane.SendKeysAndEnterChecked(keys, p.CapturePaneFresh, check)
}

// A program that draws the typed text late still gets its Enter: the table's
// programs are waited for longer than a shell.
func TestInputBoxWaitsForALateText(t *testing.T) {
	raw, err := os.ReadFile("testdata/input_boxes/opencode-80-rest.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer func(d time.Duration) { EchoWait = d }(EchoWait)
	EchoWait = time.Millisecond
	pane := &slowPane{boxPane: boxPane{before: string(raw), after: fillOpenCodeBox(t, string(raw), []string{"hello there"})}, late: 5}
	if err := Gated(pane, GateOpenCode).SendKeysAndEnter("hello there"); err != nil || len(pane.sent) != 2 {
		t.Errorf("late text: sent %q, error %v", pane.sent, err)
	}
}

// The screen is looked at once more right before Enter: a dialog that opens
// after the look that saw our text in the box still gets no Enter. A text that
// never shows gets none either, and the error says so.
func TestInputBoxLastLookBeforeEnter(t *testing.T) {
	read := func(name string) string {
		raw, err := os.ReadFile("testdata/input_boxes/" + name + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	rest := read("opencode-80-rest")
	typed := fillOpenCodeBox(t, rest, []string{"hello there"})
	pane := &slowPane{boxPane: boxPane{before: typed, after: read("opencode-own-dialog")}, late: 1}
	gated := Gated(pane, GateOpenCode).SetEchoWait(time.Millisecond)
	pane.start = func() string { return rest }
	if err := gated.SendKeysAndEnter("hello there"); !errors.Is(err, ErrInputBoundary) || len(pane.sent) != 1 || pane.looks != 2 {
		t.Errorf("dialog after the look: sent %q, looks %d, error %v", pane.sent, pane.looks, err)
	}
	never := &boxPane{before: rest, after: rest}
	if err := sendTo(never, GateOpenCode, "hello there"); err == nil || len(never.sent) != 1 || !strings.Contains(err.Error(), "typed, not confirmed") {
		t.Errorf("a text that never shows: sent %q, error %v", never.sent, err)
	}
}

// The coloured diff that OpenCode leaves on the screen after it changed a file
// is no dialog, at every width where a block of it is as wide as one.
func TestADiffIsNoDialog(t *testing.T) {
	files, err := filepath.Glob("testdata/diffs/*.ansi")
	if err != nil || len(files) < 6 {
		t.Fatalf("%d screens, %v", len(files), err)
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		pane := &boxPane{before: string(raw), after: string(raw)}
		if err := sendTo(pane, GateOpenCode, "hello there"); len(pane.sent) == 0 {
			t.Errorf("%s: refused: %v", filepath.Base(f), err)
		}
	}
}
