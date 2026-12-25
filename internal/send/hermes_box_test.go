package send

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Screens of the real Hermes 0.21.7. The Enter goes out when its box begins with
// our whole message, whatever stands behind it: the grey rest of an earlier
// message, a menu, or letters somebody typed in that moment, which go along. A
// box with a text in it before gets nothing.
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
	words := ""
	for i := range 98 {
		words += fmt.Sprintf("w%04d ", i)
	}
	for name, tc := range map[string]struct {
		before, after, message string
		keys                   int
	}{
		"our text":                        {rest, box("1"), "1", 2},
		"typed behind it":                 {rest, box("1please run the tests"), "1", 2},
		"typed before it":                 {rest, box("please 1"), "1", 1},
		"another text":                    {rest, box("y"), "1", 1},
		"not drawn yet":                   {rest, rest, "hello", 1},
		"half of it":                      {rest, box("hel"), "hello", 1},
		"several lines":                   {rest, read("stuck-lines"), "first line of it\nsecond line\n\nfourth line after a blank one\n", 2},
		"lines behind it":                 {rest, read("stuck-lines"), "first line of it\nsecond line", 2},
		"a long paste":                    {rest, read("label"), strings.Repeat("a line\n", 9), 2},
		"longer than the box":             {rest, read("typed-900"), long, 2},
		"scrolled, not our text":          {rest, read("typed-900"), "hello", 1},
		"blank row":                       {rest, blank("", 0), "hello", 1},
		"blank row, one letter":           {rest, blank("", 0), "1", 1},
		"blank rows, long text":           {rest, blank("", 2), long, 1},
		"no prompt, not scrolled":         {rest, blank("  hello", 0), "hello", 1},
		"command, menu under it":          {rest, read("slash-menu"), "/help", 2},
		"at rest after a turn":            {read("after-turns"), box("go on"), "go on", 2},
		"somebody's text is there":        {box("a draft"), box("a draft"), "hello", 0},
		"a line in it":                    {rest, box("look\n──────────\nhere"), "look\n──────────\nhere", 2},
		"a line at its end":               {rest, box("look here\n════════"), "look here\n════════", 2},
		"a line across the window":        {rest, box("look\n" + strings.Repeat("─", 80) + "\nhere"), "look\n" + strings.Repeat("─", 80) + "\nhere", 2},
		"other text under a line":         {rest, box("look\n──────────\nhere\nand push"), "look\n──────────\nhere", 2},
		"narrow, a line in it":            {below(""), below("look\n──────────\nhere"), "look\n──────────\nhere", 2},
		"narrow, a line at its end":       {below(""), below("look here\n━━━━━━━━"), "look here\n━━━━━━━━", 2},
		"narrow, other text there":        {below(""), below("look\n──────────\nhere\nand push"), "look\n──────────\nhere", 2},
		"grey rest of an earlier message": {rest, read("grey-rest"), "please go on", 2},
		"the same without colours":        {rest, tmux.StripANSI(read("grey-rest")), "please go on", 2},
		"grey rest of a command":          {rest, read("grey-rest-command"), "/tools", 2},
		"narrow, menu under a text":       {below(""), read("menu-42"), "ask @", 2},
		"scrolled, grey rest":             {rest, read("scrolled-grey-rest"), words + "\nplease go on", 2},
		"scrolled, not to our end":        {rest, read("scrolled-grey-rest"), words + "\nplease go on, then stop", 1},
		"scrolled, one letter alike":      {rest, read("scrolled-grey-rest"), words + " stop", 1},
		"scrolled, text before ours":      {rest, blank("no, please go on", 6), words + "\nplease go on", 1},
		"a tab":                           {rest, read("tab"), "name\tvalue of the row", 2},
		"tabs in several lines":           {rest, read("tab-lines"), "please fix this\n\tif x {\n\t\treturn y", 2},
		"only a tab is drawn so":          {rest, box("name^Avalue"), "name\x01value", 1},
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
// break. A text that comes late gets its Enter after that, and none if a
// question is open by then. Letters typed behind it in that time go along.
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
		"somebody types behind": {box("hello there"), true},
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

// The prompt of each built-in theme of Hermes is one; any other sign is not.
func TestHermesThemesTakeAMessage(t *testing.T) {
	raw, err := os.ReadFile("testdata/hermes_box/ready.ansi")
	if err != nil {
		t.Fatal(err)
	}
	at := strings.LastIndex(string(raw), "❯")
	for sign, keys := range map[string]int{"❯": 2, "⚔": 2, "Ψ": 2, "◉": 2, "✦": 2, "coder ⚔": 2, "➤": 0} {
		rest := string(raw)[:at] + sign + string(raw)[at+len("❯"):]
		typed := string(raw)[:at] + sign + " hello" + string(raw)[at+strings.Index(string(raw)[at:], "\n"):]
		pane := &boxPane{before: rest, after: typed}
		err := Gated(pane, GateCustom).SetHermes().SetEchoWait(time.Millisecond).SendKeysAndEnter("hello")
		if len(pane.sent) != keys || (err == nil) != (keys == 2) {
			t.Errorf("%s: sent %q, error %v; want %d batches", sign, pane.sent, err, keys)
		}
	}
}

// hermesFilm is a Hermes that shows one screen after the other once the text
// is typed, each for a while and the last one for good.
type hermesFilm struct {
	hermesLatePane
	each   time.Duration
	scenes []string
	typed  time.Time
}

func (p *hermesFilm) CapturePaneFresh() (string, error) {
	if len(p.sent) == 0 {
		return p.before, nil
	}
	if p.typed.IsZero() {
		p.typed = time.Now()
	}
	return p.scenes[min(int(time.Since(p.typed)/p.each), len(p.scenes)-1)], nil
}

// Our text waits for its Enter while Hermes draws no lines around it, as after a
// change of the window's width, and while a turn runs that Hermes began by
// itself. A question that opens meanwhile gets none, and the wait has an end.
func TestHermesEnterWaitsForTheBox(t *testing.T) {
	defer func(a, b time.Duration) { hermesNoBoxWait, hermesTurnWait = a, b }(hermesNoBoxWait, hermesTurnWait)
	hermesNoBoxWait, hermesTurnWait = time.Second, 3*time.Second
	raw, err := os.ReadFile("testdata/hermes_box/ready.ansi")
	if err != nil {
		t.Fatal(err)
	}
	rest := string(raw)
	at := strings.LastIndex(rest, "❯")
	end := at + strings.Index(rest[at:], "\n")
	row := strings.LastIndex(rest[:at], "\n") + 1
	typed := rest[:at] + "❯ hello" + rest[end:]
	turn := rest[:row] + "☤ ❯ hello" + rest[end:]
	question := rest[:row] + "⚠ ❯ hello" + rest[end:]
	raw, err = os.ReadFile("../tmux/testdata/hermes_hold/width-80-question.txt")
	if err != nil {
		t.Fatal(err)
	}
	// Our long text has scrolled the question's icon out of the box.
	long := strings.Repeat("a row of our text\n", 12) + "and its last one"
	hidden := strings.Replace(string(raw), "\n⚠ ❯", strings.Repeat("\na row of our text", 7)+"\nand its last one", 1)
	other := rest[:at] + "❯ no, hello" + rest[end:]
	// Hermes leaves out both lines and the status row; the text stays.
	var bare []string
	for _, l := range strings.Split(tmux.StripANSI(typed), "\n") {
		if !strings.Contains(l, "☤ ") && strings.Trim(l, "─ ") != "" {
			bare = append(bare, l)
		}
	}
	noBox := strings.Join(bare, "\n")
	for name, tc := range map[string]struct {
		each   time.Duration
		scenes []string
		sent   bool
	}{
		"no lines for a moment":                    {600 * time.Millisecond, []string{noBox, typed}, true},
		"no lines at the second look":              {100 * time.Millisecond, []string{typed, noBox, noBox, noBox, typed}, true},
		"no lines for good":                        {time.Second, []string{noBox}, false},
		"a turn, then rest":                        {1500 * time.Millisecond, []string{turn, typed}, true},
		"a turn at the second look":                {100 * time.Millisecond, []string{typed, turn, turn, turn, turn, turn, typed}, true},
		"a turn, then a question":                  {600 * time.Millisecond, []string{turn, question, typed}, false},
		"a turn, then a question over a long text": {600 * time.Millisecond, []string{turn, hidden}, false},
		"a turn that does not end":                 {time.Second, []string{turn}, false},
		"a turn, then other text is there":         {600 * time.Millisecond, []string{turn, other}, false},
	} {
		pane := &hermesFilm{hermesLatePane: hermesLatePane{boxPane: boxPane{before: rest}}, each: tc.each, scenes: tc.scenes}
		start, message := time.Now(), "hello"
		if tc.scenes[len(tc.scenes)-1] == hidden {
			message = long
		}
		err := Gated(pane, GateCustom).SetHermes().SetEchoWait(300 * time.Millisecond).SendKeysAndEnter(message)
		if !pane.enter.IsZero() != tc.sent || (err == nil) != tc.sent {
			t.Errorf("%s: Enter pressed %v, error %v; want Enter %v", name, !pane.enter.IsZero(), err, tc.sent)
		}
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("%s: took %v", name, took)
		}
	}
}
