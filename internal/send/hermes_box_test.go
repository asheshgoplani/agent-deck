package send

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Screens of the real Hermes 0.21.7. The Enter goes out when its box holds our
// message and nothing else; a box with a text in it gets none of ours.
func TestHermesGetsTheEnterForOurTextOnly(t *testing.T) {
	read := func(name string) string {
		raw, err := os.ReadFile("testdata/hermes_box/" + name + ".ansi")
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	rest := read("ready")
	box := func(text string) string {
		at := strings.LastIndex(rest, "❯")
		end := at + strings.Index(rest[at:], "\n")
		return rest[:at] + "❯ " + text + rest[end:]
	}
	raw42, err := os.ReadFile("../tmux/testdata/hermes_hold/width-42-rest.txt")
	if err != nil {
		t.Fatal(err)
	}
	narrow := string(raw42)
	below := func(text string) string {
		at := strings.LastIndex(narrow, "❯")
		return narrow[:at] + "❯ " + text + "\n"
	}
	// The row of the prompt without it, and rows more of the same.
	blank := func(text string, more int) string {
		at := strings.LastIndex(rest, "❯")
		end := at + strings.Index(rest[at:], "\n")
		return rest[:strings.LastIndex(rest[:at], "\n")+1] + text + strings.Repeat("\n", more) + rest[end:]
	}
	long := strings.Repeat("please look at change 7 and say what it breaks ", 2)
	for i := 8; i <= 18; i++ {
		long += "please look at change " + string(rune('0'+i/10)) + string(rune('0'+i%10)) + " and say what it breaks "
	}
	long = strings.ReplaceAll(long, "change 0", "change ") + "please look endt90077a49a0b"
	for name, tc := range map[string]struct {
		before, after, message string
		keys                   int
	}{
		"our text":                  {rest, box("1"), "1", 2},
		"typed behind it":           {rest, box("1please run the tests"), "1", 1},
		"typed before it":           {rest, box("please 1"), "1", 1},
		"another text":              {rest, box("y"), "1", 1},
		"not drawn yet":             {rest, rest, "hello", 1},
		"half of it":                {rest, box("hel"), "hello", 1},
		"several lines":             {rest, read("stuck-lines"), "first line of it\nsecond line\n\nfourth line after a blank one\n", 2},
		"one line too much":         {rest, read("stuck-lines"), "first line of it\nsecond line", 1},
		"a long paste":              {rest, read("label"), strings.Repeat("a line\n", 9), 2},
		"longer than the box":       {rest, read("typed-900"), long, 2},
		"scrolled, not our text":    {rest, read("typed-900"), "hello", 1},
		"blank row":                 {rest, blank("", 0), "hello", 1},
		"blank row, one letter":     {rest, blank("", 0), "1", 1},
		"blank rows, long text":     {rest, blank("", 2), long, 1},
		"no prompt, not scrolled":   {rest, blank("  hello", 0), "hello", 1},
		"command, menu under it":    {rest, read("slash-menu"), "/help", 2},
		"at rest after a turn":      {read("after-turns"), box("go on"), "go on", 2},
		"somebody's text is there":  {box("a draft"), box("a draft"), "hello", 0},
		"a line in it":              {rest, box("look\n──────────\nhere"), "look\n──────────\nhere", 2},
		"a line at its end":         {rest, box("look here\n════════"), "look here\n════════", 2},
		"a line across the window":  {rest, box("look\n" + strings.Repeat("─", 80) + "\nhere"), "look\n" + strings.Repeat("─", 80) + "\nhere", 2},
		"other text under a line":   {rest, box("look\n──────────\nhere\nand push"), "look\n──────────\nhere", 1},
		"narrow, a line in it":      {below(""), below("look\n──────────\nhere"), "look\n──────────\nhere", 2},
		"narrow, a line at its end": {below(""), below("look here\n━━━━━━━━"), "look here\n━━━━━━━━", 2},
		"narrow, other text there":  {below(""), below("look\n──────────\nhere\nand push"), "look\n──────────\nhere", 1},
	} {
		pane := &boxPane{before: tc.before, after: tc.after}
		gated := Gated(pane, GateCustom).SetHermes().SetEchoWait(time.Millisecond)
		err := gated.SendKeysAndEnter(tc.message)
		if len(pane.sent) != tc.keys || (err == nil) != (tc.keys == 2) {
			t.Errorf("%s: sent %q, error %v; want %d batches", name, pane.sent, err, tc.keys)
		}
		// Text that was in the box before its Enter has arrived, also when the
		// conversation shows none of it; text still in the box has not gone out.
		sent := tc.keys == 2
		if gated.BoxHeldMessage() != sent || BoxStillHolds("hermes", tmux.StripANSI(tc.after), tc.message) != sent || BoxStillHolds("hermes", tmux.StripANSI(tc.before), tc.message) {
			t.Errorf("%s: noted before the Enter %v, held after it %v, held by the box before %v; want %v, %v, false", name, gated.BoxHeldMessage(),
				BoxStillHolds("hermes", tmux.StripANSI(tc.after), tc.message), BoxStillHolds("hermes", tmux.StripANSI(tc.before), tc.message), sent, sent)
		}
	}
}

// hermesLatePane is a Hermes that draws the text late: only the third look shows it.
type hermesLatePane struct {
	boxPane
	then         string // the screen from the look after that one on, "" for the same
	looks        int
	drawn, enter time.Time
}

func (p *hermesLatePane) CapturePaneFresh() (string, error) {
	if len(p.sent) == 0 {
		return p.before, nil
	}
	p.looks++
	switch {
	case p.looks < 3:
		return p.before, nil
	case p.looks == 3:
		p.drawn = time.Now()
	case p.then != "":
		return p.then, nil
	}
	return p.after, nil
}

func (p *hermesLatePane) SendKeysAndEnterChecked(keys string, capture func() (string, error), check tmux.PostPasteCheck) error {
	p.sent = append(p.sent, keys)
	if ok, err := check(capture()); !ok {
		return err
	}
	p.enter = time.Now()
	return nil
}

// Hermes takes an Enter within 50 ms of the last change of its box as a line
// break. A text that comes late gets its Enter after that, and none if the box
// holds something else or a question is open by then.
func TestHermesEnterWaitsForTheText(t *testing.T) {
	raw, err := os.ReadFile("testdata/hermes_box/ready.ansi")
	if err != nil {
		t.Fatal(err)
	}
	rest := string(raw)
	at := strings.LastIndex(rest, "❯")
	box := func(text string) string { return rest[:at] + "❯ " + text + rest[at+strings.Index(rest[at:], "\n"):] }
	question, err := os.ReadFile("../tmux/testdata/hermes_hold/width-80-question.txt")
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		then string
		sent bool
	}{
		"text stays":            {"", true},
		"somebody types behind": {box("hello there"), false},
		"a question opens":      {string(question), false},
	} {
		pane := &hermesLatePane{boxPane: boxPane{before: rest, after: box("hello")}, then: tc.then}
		err := Gated(pane, GateCustom).SetHermes().SendKeysAndEnter("hello")
		if pane.drawn.IsZero() || !pane.enter.IsZero() != tc.sent || (err == nil) != tc.sent {
			t.Errorf("%s: Enter pressed %v, error %v; want Enter %v", name, !pane.enter.IsZero(), err, tc.sent)
		}
		if wait := pane.enter.Sub(pane.drawn); tc.sent && wait < 100*time.Millisecond {
			t.Errorf("%s: Enter %v after the text was drawn, Hermes reads that as a line break", name, wait)
		}
	}
}
