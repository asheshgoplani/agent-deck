package send

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/mattn/go-runewidth"
)

// crushAsks are the recorded dialogs of Crush that InputBoxHold reads as
// HoldQuestion, by their options or key hints; for the others it says nothing.
// The gate refuses them all.
var crushAsks = func() map[string]bool {
	asks := map[string]bool{}
	for _, name := range strings.Fields(`
		choose120 choose200 choose80 codeask120 codeask200 codeask60 codeask80 command120 command200
		command42 command60 command80 commands60 commands80 longask120 longask200 longask60 longask80
		models60 models80 picker120 picker200 picker42 picker60 picker80 tableask120 tableask200 tableask60
		tableask80 write120 write200 write42 write60 write80 hit80 hit140 torn60
	`) {
		asks["crush-"+name+"-dialog"] = true
	}
	return asks
}()

func crushScreen(t *testing.T, name string) string {
	t.Helper()
	if !strings.Contains(name, ".") {
		name += ".txt"
	}
	raw, err := os.ReadFile("testdata/input_boxes/crush-" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// withBox draws rows into the box of a recorded screen at rest, under prompt.
func withBox(t *testing.T, name, prompt string, rows ...string) string {
	t.Helper()
	lines := strings.Split(crushScreen(t, name), "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "   > ") && strings.HasPrefix(lines[i+1], " :::") {
			lines[i] = prompt + rows[0]
			for k, r := range rows[1:] {
				lines[i+1+k] = " ::: " + r
			}
			return strings.Join(lines, "\n")
		}
	}
	t.Fatal("no box")
	return ""
}

func fastInput(t *testing.T) {
	wait, poll := firstInputWait, firstInputPoll
	firstInputWait, firstInputPoll = time.Millisecond, time.Millisecond
	t.Cleanup(func() { firstInputWait, firstInputPoll = wait, poll })
}

var crushSizes = []string{"120", "80", "60", "42"}

// Whatever stands above the box goes out with the message: a picture, a file,
// whatever its sign is.
func TestCrushAttachmentIsADraft(t *testing.T) {
	fastInput(t)
	for _, size := range crushSizes {
		empty, rest := crushScreen(t, "image"+size+"-attached"), "turn"+size+"-rest"
		if size == "42" {
			rest = "reply42-rest"
		}
		for _, sign := range []string{"■", "▲", "≡", "♪"} {
			swap := func(s string) string { return strings.Replace(s, "■  pic.png", sign+"  pic.png", 1) }
			pane := &boxPane{before: swap(empty), after: swap(empty)}
			if err := sendTo(pane, GateCrush, "hello there"); err == nil || len(pane.sent) != 0 || !strings.Contains(err.Error(), "text is waiting") {
				t.Errorf("%s at %s: typed %q, error %v", sign, size, pane.sent, err)
			}
			pane = &boxPane{before: crushScreen(t, rest), after: swap(crushScreen(t, "imagetext"+size+"-attached"))}
			if err := sendTo(pane, GateCrush, "hello there"); err == nil || len(pane.sent) != 1 {
				t.Errorf("%s at %s, attached while we typed: sent %q, error %v", sign, size, pane.sent, err)
			}
		}
	}
}

// In shell mode the Enter runs the text as a command.
func TestCrushShellModeGetsNoKey(t *testing.T) {
	fastInput(t)
	for _, size := range crushSizes {
		for _, name := range []string{"bang", "bangtext", "bangafter", "yolobang"} {
			screen := crushScreen(t, name+size+"-shell")
			pane := &boxPane{before: screen, after: screen}
			if err := sendTo(pane, GateCrush, "hello there"); err == nil || len(pane.sent) != 0 || !strings.Contains(err.Error(), "shell mode") {
				t.Errorf("%s at %s: typed %q, error %v", name, size, pane.sent, err)
			}
		}
		rest := "turn" + size + "-rest"
		if size == "42" {
			rest = "reply42-rest"
		}
		for name, message := range map[string]string{"bangtext": "remove the old build folder", "bangafter": "hello there"} {
			pane := &boxPane{before: crushScreen(t, rest), after: crushScreen(t, name+size+"-shell")}
			if err := sendTo(pane, GateCrush, message); err == nil || len(pane.sent) != 1 || !strings.Contains(err.Error(), "shell mode") {
				t.Errorf("%s at %s, a person's \"!\" as we type: sent %q, error %v", name, size, pane.sent, err)
			}
		}
		if size == "42" {
			continue // not recorded at this size
		}
		// The same with --yolo.
		start := crushScreen(t, "yolostart"+size+".ansi")
		pane := &boxPane{before: start, after: crushScreen(t, "yolobangtext"+size+".ansi")}
		if err := sendTo(pane, GateCrush, "remove the old build folder"); err == nil || len(pane.sent) != 1 || !strings.Contains(err.Error(), "shell mode") {
			t.Errorf("--yolo at %s, a person's \"!\" as we type: sent %q, error %v", size, pane.sent, err)
		}
		pane = &boxPane{before: start, after: crushScreen(t, "yolotext"+size+".ansi")}
		if err := sendTo(pane, GateCrush, "hello there"); err != nil || len(pane.sent) != 2 {
			t.Errorf("--yolo at %s: sent %q, error %v", size, pane.sent, err)
		}
	}
}

// Without colours the prompt of YOLO is not known for certain: no key. Those of
// the other modes are. Recorded with NO_COLOR=1, TERM=dumb and TERM=xterm-mono,
// which has colours.
func TestCrushWithoutColours(t *testing.T) {
	fastInput(t)
	for _, size := range []string{"120", "60"} {
		coloured := crushScreen(t, "yolostart"+size+".ansi")
		for _, setting := range []string{"nocolor", "dumb"} {
			screen := func(state string) string { return crushScreen(t, "yolo"+setting+size+"-"+state+".ansi") }
			for _, message := range []string{"hello there", recordedBoxText["eight"]} {
				pane := &boxPane{before: screen("rest"), after: screen("text")}
				if err := sendTo(pane, GateCrush, message); !errors.Is(err, ErrInputBoundary) || len(pane.sent) != 0 || !strings.Contains(err.Error(), "draws no colours") || !strings.Contains(err.Error(), "or without --yolo") {
					t.Errorf("%s at %s: typed %q, error %v", setting, size, pane.sent, err)
				}
			}
			for _, state := range []string{"text", "shell"} {
				pane := &boxPane{before: screen(state), after: screen(state)}
				if err := sendTo(pane, GateCrush, "hello there"); err == nil || len(pane.sent) != 0 {
					t.Errorf("%s at %s, %s: typed %q, error %v", setting, size, state, pane.sent, err)
				}
				// The colours are gone before the Enter.
				pane = &boxPane{before: coloured, after: screen(state)}
				if err := sendTo(pane, GateCrush, "hello there"); err == nil || len(pane.sent) != 1 {
					t.Errorf("%s at %s, %s before the Enter: sent %q, error %v", setting, size, state, pane.sent, err)
				}
			}
		}
		for state, enters := range map[string]int{"text": 1, "shell": 0} {
			pane := &boxPane{before: crushScreen(t, "yolomono"+size+"-rest.ansi"), after: crushScreen(t, "yolomono"+size+"-"+state+".ansi")}
			if err := sendTo(pane, GateCrush, "hello there"); (err == nil) != (enters == 1) || len(pane.sent) != 1+enters {
				t.Errorf("xterm-mono at %s, %s: sent %q, error %v", size, state, pane.sent, err)
			}
		}
		normal := func(text string) string { return withBox(t, "turn"+size+"-rest", "   > ", text) }
		// The recorded prompt of PLAN, over the last row of NORMAL.
		plan := func(text string) string {
			return strings.Replace(withBox(t, "turn"+size+"-rest", "  ⏸  ", text), "▼ NORMAL", "▼ PLAN", 1)
		}
		for mode, screens := range map[string][2]string{
			"NORMAL": {normal("Ready!"), normal("hello there")}, "PLAN": {plan("Let's plan"), plan("hello there")},
		} {
			pane := &boxPane{before: screens[0], after: screens[1]}
			if err := sendTo(pane, GateCrush, "hello there"); err != nil || len(pane.sent) != 2 {
				t.Errorf("%s at %s without colours: sent %q, error %v", mode, size, pane.sent, err)
			}
		}
	}
}

// The prompt row is on the screen, so nothing has scrolled away: what is
// missing at the start is lost.
func TestCrushLostStartGetsNoEnter(t *testing.T) {
	fastInput(t)
	pane := &boxPane{before: crushScreen(t, "turn80-rest"), after: withBox(t, "turn80-rest", "   > ", "delete the release branch and tag it")}
	err := sendTo(pane, GateCrush, "do not delete the release branch and tag it")
	if err == nil || len(pane.sent) != 1 || !strings.Contains(err.Error(), "typed, not confirmed") {
		t.Errorf("sent %q, error %v: only the end of our message was in the box", pane.sent, err)
	}
}

func TestCrushNoEnterOnAnEmptyBox(t *testing.T) {
	fastInput(t)
	rest := crushScreen(t, "turn80-rest")
	pane := &boxPane{before: rest, after: rest}
	if err := Gated(pane, GateCrush).SetEchoWait(time.Millisecond).SendEnter(); err == nil || len(pane.sent) != 0 {
		t.Errorf("a bare Enter: sent %q, error %v", pane.sent, err)
	}
	// An Enter again after our message has gone out.
	gone := &fakeCrush{rest: rest, width: 75, room: 15}
	gated := Gated(gone, GateCrush).SetEchoWait(time.Millisecond)
	if err := gated.SendKeysAndEnter("hello there"); err != nil || gone.enters != 1 {
		t.Fatalf("Enters %d, error %v", gone.enters, err)
	}
	if err := gated.SendEnter(); err == nil || gone.enters != 1 {
		t.Errorf("a second Enter on the empty box: Enters %d, error %v", gone.enters, err)
	}
}

// Three line breaks show no hint in the box: it is not empty.
func TestCrushLineBreaksAreADraft(t *testing.T) {
	fastInput(t)
	for _, size := range crushSizes {
		screen := crushScreen(t, "blank"+size+"-draft")
		pane := &boxPane{before: screen, after: screen}
		if err := sendTo(pane, GateCrush, "hello there"); err == nil || len(pane.sent) != 0 {
			t.Errorf("%s: typed %q, error %v", size, pane.sent, err)
		}
	}
}

// Crush takes these for something else than a message.
func TestCrushTakesTheseForItself(t *testing.T) {
	fastInput(t)
	for message, why := range map[string]string{
		"/status": "command list on '/'", "/": "command list on '/'", "  /tmp/x please look": "command list on '/'", "\n/compact": "command list on '/'",
		"!ls": "as a shell command", "  !! top": "as a shell command",
		`list C:\temp\`: "line break", "look:\n╭──────╮\n│ done │": "rounded frame corner", "ends ─╯": "rounded frame corner",
		"exit": "whether to quit", " quit\n": "whether to quit",
		"look at /tmp/x": "", "a/b": "", "[agent-deck from:x] /status": "", "stop!": "", `C:\temp is full`: "", "exit now": "", "Exit": "",
		"┌──────┐\n│ done │": "", "an arc ╭ alone": "",
	} {
		pane := &fakeCrush{rest: crushScreen(t, "turn80-rest"), width: 75, room: 15}
		err := Gated(pane, GateCrush).SetEchoWait(time.Millisecond).SendKeysAndEnter(message)
		if why == "" && (err != nil || pane.enters != 1) {
			t.Errorf("%q: Enters %d, error %v", message, pane.enters, err)
		}
		if why != "" && (!errors.Is(err, ErrInputBoundary) || !strings.HasPrefix(err.Error(), "not sent: ") || !strings.Contains(err.Error(), why) || pane.typed != "") {
			t.Errorf("%q: typed %q, error %v", message, pane.typed, err)
		}
	}
	// The rule is for Crush only.
	for _, tool := range []string{GateClaude, GateCodex, GateOpenCode, GateCustom, GateShell} {
		if err := MessageRefusal(tool, "/status"); err != nil {
			t.Errorf("%s: %v", tool, err)
		}
	}
}

// Hermes keeps a message that ends in a "\\" in its box, with a space behind it too.
func TestHermesIsNotSentABackslashAtTheEnd(t *testing.T) {
	for message, refused := range map[string]bool{`rm x \`: true, `C:\work\ `: true, "a\\\n": true, `C:\work is full`: false, "/status": false, "exit": false} {
		if err := MessageRefusal("hermes", message); (err != nil) != refused {
			t.Errorf("%q: %v", message, err)
		}
	}
}

// fakeCrush types into a recorded screen at rest the way Crush draws its box:
// wrapped at width, at most room rows, scrolled to the end. In a pane of 20
// rows it hides the 15th row and the blank row.
type fakeCrush struct {
	rest        string
	width, room int
	typed       string
	batches     int
	enters      int
	submitted   string
	lose        func(batch int, keys string) string // what arrives of it
}

func (p *fakeCrush) CapturePaneFresh() (string, error) {
	if p.typed == "" {
		return p.rest, nil
	}
	lines := strings.Split(p.rest, "\n")
	at := 0
	for i, l := range lines {
		if strings.HasPrefix(l, "   > ") {
			at = i
		}
	}
	var rows []string
	for _, line := range strings.Split(p.typed, "\n") {
		row := ""
		for _, word := range strings.SplitAfter(line, " ") {
			if row != "" && runewidth.StringWidth(row+strings.TrimRight(word, " ")) > p.width {
				rows, row = append(rows, row), ""
			}
			for runewidth.StringWidth(word) > p.width {
				part := runewidth.Truncate(word, p.width, "")
				rows, word = append(rows, part), word[len(part):]
			}
			row += word
		}
		rows = append(rows, row)
	}
	for len(rows) < 3 {
		rows = append(rows, "")
	}
	for i := range rows {
		rows[i] = " ::: " + rows[i]
	}
	rows[0] = "   > " + strings.TrimPrefix(rows[0], " ::: ")
	rows = append(rows[max(0, len(rows)-15):], "")
	last := strings.TrimRight(lines[at+4], "\n")
	rows = rows[:min(len(rows), p.room)]
	bottom := at + 4
	screen := append([]string(nil), lines[:max(0, bottom-len(rows)-1)]...)
	return strings.Join(append(append(append(screen, ""), rows...), last), "\n"), nil
}

func (p *fakeCrush) take(keys string) {
	if p.lose != nil {
		keys = p.lose(p.batches, keys)
	}
	p.batches++
	p.typed += keys
}

func (p *fakeCrush) SendKeysChunked(keys string) error { p.take(keys); return nil }

func (p *fakeCrush) SendEnter() error {
	p.enters++
	p.submitted, p.typed = p.typed, ""
	return nil
}

func (p *fakeCrush) SendKeysAndEnterChecked(keys string, capture func() (string, error), check tmux.PostPasteCheck) error {
	p.take(keys)
	if ok, err := check(capture()); !ok {
		return err
	}
	return p.SendEnter()
}

// A text that scrolls the box is typed in pieces. Each is seen before the next
// one, so the beginning is known to be there; whatever is lost on the way, no
// Enter follows.
func TestCrushInPieces(t *testing.T) {
	fastInput(t)
	panes := map[string]struct {
		rest        string
		width, room int
	}{
		"120x40": {"turn120-rest", 83, 16}, "80x24": {"turn80-rest", 75, 16}, "60x20": {"turn60-rest", 55, 14}, "42x45": {"reply42-rest", 37, 16},
	}
	long := strings.ReplaceAll(recordedBoxText["near"], " ", "")
	messages := map[string]string{
		"one word": "7", "words300": recordedBoxText["words300"], "eight": recordedBoxText["eight"], "near": recordedBoxText["near"],
		"ten": recordedBoxText["ten"], "ten long lines": manyLines(1, 10), "wide": recordedBoxText["wide"] + strings.Repeat("日本語字", 40), "no spaces": long + long[100:300], "repeats": strings.Repeat("0123456789", 90),
		"blank lines": "first\n\n\n\n\nsecond\n\n\n\nlast",
	}
	for size, p := range panes {
		for name, message := range messages {
			t.Run(size+"/"+name, func(t *testing.T) {
				t.Parallel()
				send := func(lose func(int, string) string) (*fakeCrush, error) {
					pane := &fakeCrush{rest: crushScreen(t, p.rest), width: p.width, room: p.room, lose: lose}
					return pane, Gated(pane, GateCrush).SetEchoWait(time.Millisecond).SendKeysAndEnter(message)
				}
				whole, err := send(nil)
				// Not all of the text can be confirmed here: no Enter.
				hidden := size == "60x20" && (name == "near" || name == "ten" || name == "ten long lines" || name == "no spaces" || name == "repeats")
				hidden = hidden || size == "42x45" && name == "repeats"
				if hidden && (err == nil || whole.enters != 0 || !strings.Contains(err.Error(), "typed, not confirmed")) {
					t.Errorf("%s %s: Enters %d, error %v, want none", size, name, whole.enters, err)
				}
				if !hidden && (err != nil || whole.enters != 1 || whole.submitted != message) {
					t.Errorf("%s %s: %d batches, Enters %d, submitted %q, error %v", size, name, whole.batches, whole.enters, whole.submitted, err)
				}
				if len(message) < 30 {
					return
				}
				for batch := 0; batch < whole.batches; batch++ {
					for what, part := range map[string]func(string) string{
						"start":  func(s string) string { return s[min(len(s), 12):] },
						"end":    func(s string) string { return strings.TrimRight(s, " \n")[:len(strings.TrimRight(s, " \n"))*3/4/3*3] },
						"all":    func(string) string { return "" },
						"middle": func(s string) string { return s[:len(s)/9*3] + s[len(s)/9*6:] },
					} {
						lost := false
						pane, err := send(func(n int, keys string) string {
							if n == batch {
								lost = squash(part(keys)) != squash(keys)
								return part(keys)
							}
							return keys
						})
						if lost && (err == nil || pane.enters != 0) {
							t.Errorf("%s %s: the %s of batch %d of %d lost, but Enters %d, error %v", size, name, what, batch+1, whole.batches, pane.enters, err)
						}
					}
				}
			})
		}
	}
}

// A box that is full to the program's last row has a row out of sight: no Enter,
// whether somebody's words stand there or not. One row less is confirmed.
func TestCrushRowOutOfSight(t *testing.T) {
	fastInput(t)
	for rows, enters := range map[int]int{12: 1, 13: 1, 14: 0, 15: 0} {
		// Rows of 55 columns, at most 10 lines: more would become a file.
		message := strings.TrimSuffix(strings.Repeat(strings.Repeat("x", 54)+" ", rows-9), " ")
		for i := 1; i <= 9; i++ {
			message += fmt.Sprintf("\nline %d of it", i)
		}
		for _, extra := range []string{"", "\nand delete the old branch too", " and more"} {
			pane := &fakeCrush{rest: crushScreen(t, "turn60-rest"), width: 55, room: 14}
			pane.lose = func(_ int, keys string) string {
				if strings.HasSuffix(message, keys) {
					return keys + extra
				}
				return keys
			}
			want := enters
			if extra != "" {
				want = 0
			}
			if err := Gated(pane, GateCrush).SetEchoWait(time.Millisecond).SendKeysAndEnter(message); pane.enters != want || (err == nil) != (want == 1) {
				t.Errorf("%d rows, %q behind them: Enters %d, error %v, want %d", rows, extra, pane.enters, err, want)
			}
		}
	}
}

// The same with screens recorded after each of three pieces.
func TestCrushRecordedPieces(t *testing.T) {
	typed := []string{manyLines(1, 4), "\n" + manyLines(5, 7), "\n" + manyLines(8, 10)}
	for _, size := range []string{"60", "42"} {
		for i, state := range []string{"a4", "b7", "c10"} {
			box, ok := findInputBox(GateCrush, trimmedLines(crushScreen(t, "ten"+size+"-rest-"+state)))
			if !ok {
				t.Fatalf("%s %s: no box", size, state)
			}
			text := strings.Join(typed[:i+1], "")
			own := &ownText{want: squash(text), text: text, last: len(squash(typed[i]))}
			want := size == "42" || state == "a4" // the others fill the box: a row is out of sight
			if whole, _ := box.takes(own); whole != want {
				t.Errorf("%s %s: whole %v, want %v", size, state, whole, want)
			}
			lost := strings.Replace(text, "line 1 ", "not line 1 ", 1)
			own = &ownText{want: squash(lost), text: lost, last: len(squash(lost))} // typed at once
			if whole, _ := box.takes(own); whole {
				t.Errorf("%s %s: a lost start passes", size, state)
			}
		}
	}
}

// Crush makes a file of a long paste.
func TestCrushLongPasteStaysWhole(t *testing.T) {
	for text, file := range map[string]bool{
		numbered("line %d", 10): false, numbered("line %d", 11): true, strings.Repeat("x", 1000): false, strings.Repeat("x", 1001): true,
		strings.Repeat("字", 333): false, strings.Repeat("字", 334): true,
	} {
		if attachesPaste(text) != file {
			t.Errorf("%d bytes, %d lines: a file %v, want %v", len(text), strings.Count(text, "\n")+1, !file, file)
		}
		if n := len(crushPieces(GateCrush, text, "")); file && n != 1 {
			t.Errorf("%d bytes: a file in %d pieces", len(text), n)
		}
		if strings.Join(crushPieces(GateCrush, text, ""), "") != text || len(crushPieces(GateOpenCode, text, "")) != 1 {
			t.Errorf("%d bytes: the pieces are not the text", len(text))
		}
	}
}

// In a new project Crush asks whether to initialize it. That question is no
// input box: no key before it is answered.
func TestCrushFirstQuestionGetsNoKey(t *testing.T) {
	fastInput(t)
	const message = "do not delete the release branch and tag it"
	for _, size := range append([]string{"200"}, crushSizes...) {
		screen, rest := crushScreen(t, "init"+size+"-dialog"), "turn"+size+"-rest"
		if size == "42" {
			rest = "reply42-rest"
		}
		if !strings.Contains(screen, "Would you like to initialize this") {
			t.Fatalf("%s: not that question", size)
		}
		pane := &boxPane{before: screen, after: screen}
		if err := sendTo(pane, GateCrush, message); !errors.Is(err, ErrMenuOpen) || len(pane.sent) != 0 || !strings.Contains(err.Error(), "a dialog is open") {
			t.Errorf("%s: typed %q, error %v", size, pane.sent, err)
		}
		// The screen has changed before the Enter: no Enter.
		pane = &boxPane{before: crushScreen(t, rest), after: screen}
		if err := sendTo(pane, GateCrush, message); err == nil || len(pane.sent) != 1 {
			t.Errorf("%s, changed before the Enter: sent %q, error %v", size, pane.sent, err)
		}
		// Not our whole text.
		pane = &boxPane{before: crushScreen(t, rest), after: withBox(t, rest, "   > ", "ot delete the release branch and tag it")}
		if err := sendTo(pane, GateCrush, message); err == nil || len(pane.sent) != 1 {
			t.Errorf("%s, not our whole text: sent %q, error %v", size, pane.sent, err)
		}
	}
}

// Crush's own question replaces the box and has no frame. Without the box no key
// is typed, whatever the question looks like.
func TestCrushQuestionGetsNoKey(t *testing.T) {
	fastInput(t)
	for _, name := range []string{"hit60", "hitagain60", "torn60", "hit80", "hit140", "free140", "free80", "free60", "free42", "freelast140", "freelast80", "freelast60", "freelast42",
		"choose200", "choose120", "choose80", "choose60", "choose42", "ask200", "ask120", "ask80", "ask60", "ask42"} {
		screen := crushScreen(t, name+"-dialog")
		for _, message := range []string{"hello there", "a", "y", "1", "please look at the tests once more and tell me what is left to do there"} {
			pane := &boxPane{before: screen, after: screen}
			if err := sendTo(pane, GateCrush, message); !errors.Is(err, ErrMenuOpen) || len(pane.sent) != 0 {
				t.Errorf("%s: typed %q, error %v", name, pane.sent, err)
			}
			pane = &boxPane{before: crushScreen(t, "turn60-rest"), after: screen}
			if err := sendTo(pane, GateCrush, message); err == nil || len(pane.sent) != 1 {
				t.Errorf("%s, changed before the Enter: sent %q, error %v", name, pane.sent, err)
			}
		}
	}
}
