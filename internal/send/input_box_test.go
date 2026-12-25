package send

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// What was in the input box when a screen of testdata/input_boxes was
// recorded. The file names are tool-pane-state.txt.
var recordedBoxText = map[string]string{
	"text":    "say hello to the list",
	"lines":   "first line of it\nsecond line\nthird line",
	"lines2":  "zeile 1\nzeile 2",
	"lines14": numbered("zeile %d über", 14),
	"tall":    numbered("line %d of it", 14),
	"long":    strings.Repeat("word ", 260),
	"typed":   numberedWords(90) + "end",
	"5000":    strings.Repeat("x", 5000),
	"file":    "read @notes.txt",
	"list":    "/",
}

var recordedCommand = map[string]string{"gemini": "/stats", "copilot": "/usage", "opencode": "/agents"}

func numbered(format string, n int) string {
	var rows []string
	for i := 1; i <= n; i++ {
		rows = append(rows, fmt.Sprintf(format, i))
	}
	return strings.Join(rows, "\n")
}

func numberedWords(n int) string {
	var out strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&out, "word%d ", i)
	}
	return out.String()
}

type recordedScreen struct{ name, tool, state, screen string }

func recordedScreens(t *testing.T) []recordedScreen {
	t.Helper()
	files, _ := filepath.Glob("testdata/input_boxes/*.txt")
	var out []recordedScreen
	for _, file := range files {
		screen, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		name := strings.TrimSuffix(filepath.Base(file), ".txt")
		parts := strings.SplitN(name, "-", 3)
		out = append(out, recordedScreen{name, parts[0], parts[2], string(screen)})
	}
	if len(out) < 60 {
		t.Fatalf("only %d recorded screens", len(out))
	}
	return out
}

func (s recordedScreen) boxText() string {
	if strings.HasSuffix(s.state, "command") {
		return recordedCommand[s.tool]
	}
	return recordedBoxText[s.state[strings.LastIndex(s.state, "-")+1:]]
}

// boxPane shows before until something is typed, then after.
type boxPane struct {
	before, after string
	sent          []string
}

func (p *boxPane) CapturePaneFresh() (string, error) {
	if len(p.sent) == 0 {
		return p.before, nil
	}
	return p.after, nil
}

func (p *boxPane) SendKeysAndEnterChecked(keys string, capture func() (string, error), check tmux.PostPasteCheck) error {
	p.sent = append(p.sent, keys)
	if ok, err := check(capture()); !ok {
		return err
	}
	p.sent = append(p.sent, "Enter")
	return nil
}

func (p *boxPane) GetStatus() (string, error) { return "starting", nil }

func (p *boxPane) SendEnter() error { p.sent = append(p.sent, "Enter"); return nil }

func sendTo(p *boxPane, tool, message string) error {
	return Gated(p, tool).SetEchoWait(time.Millisecond).SendKeysAndEnter(message)
}

// Every program's empty box at rest takes a message; a box that holds text, a
// running turn and an open question take nothing.
func TestInputBoxesOfTheRealPrograms(t *testing.T) {
	defer func(d time.Duration) { firstInputWait = d }(firstInputWait)
	firstInputWait = time.Millisecond
	for _, s := range recordedScreens(t) {
		t.Run(s.name, func(t *testing.T) {
			state := s.state
			text := s.boxText()
			rest := text == "" && (strings.HasPrefix(state, "start") || strings.HasPrefix(state, "rest"))
			pane := &boxPane{before: s.screen, after: s.screen}
			err := sendTo(pane, s.tool, "1. fix the list")
			if len(pane.sent) > 0 != rest {
				t.Fatalf("typed %q, error %v; box at rest and empty: %v", pane.sent, err, rest)
			}
			if !rest && !errors.Is(err, ErrInputBoundary) {
				t.Errorf("error %v", err)
			}
			if state == "question" && !strings.Contains(err.Error(), "interactive menu open") && !strings.Contains(err.Error(), "it is waiting for you") {
				t.Errorf("an open question is refused with %v", err)
			}
			if state == "dialog" && !strings.Contains(err.Error(), "a dialog is open") {
				t.Errorf("an open dialog is refused with %v", err)
			}
			hold := ""
			if strings.HasPrefix(state, "work") {
				hold = HoldTurn
			} else if state == "question" {
				hold = HoldQuestion
			}
			if got := InputBoxHold(s.tool, s.screen); got != hold {
				t.Errorf("InputBoxHold is %q, want %q", got, hold)
			}
			if text == "" || text == "/" || strings.HasPrefix(state, "work") {
				return
			}
			if !strings.Contains(err.Error(), "text is waiting in the input box") {
				t.Errorf("a filled box is refused with %v", err)
			}
			// The same box after we typed that text: ours, and only then.
			empty := s.empty(t)
			pane = &boxPane{before: empty, after: s.screen}
			gated := Gated(pane, s.tool).SetEchoWait(time.Millisecond)
			if err := gated.SendKeysAndEnter(text); err != nil || len(pane.sent) != 2 || !gated.BoxHeldMessage() {
				t.Errorf("own text: sent %d, held %v, error %v", len(pane.sent), gated.BoxHeldMessage(), err)
			}
			for what, message := range map[string]string{"longer": text + "\nand more", "other": text[:len(text)-3] + "9\n9x"} {
				pane = &boxPane{before: empty, after: s.screen}
				if err := sendTo(pane, s.tool, message); !errors.Is(err, ErrInputBoundary) || len(pane.sent) != 1 {
					t.Errorf("%s text: sent %d, error %v", what, len(pane.sent), err)
				}
			}
		})
	}
}

// empty is the screen of the same pane before the text was typed.
func (s recordedScreen) empty(t *testing.T) string {
	t.Helper()
	pane := strings.TrimSuffix(s.name, "-"+s.state)
	state, _, _ := strings.Cut(s.state, "-")
	raw, err := os.ReadFile("testdata/input_boxes/" + pane + "-" + state + ".txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// A question that opens, or a turn that starts, after we typed gets no Enter.
func TestInputBoxGoneAfterTyping(t *testing.T) {
	for _, tool := range []string{"gemini", "copilot", "opencode"} {
		read := func(state string) string {
			raw, err := os.ReadFile("testdata/input_boxes/" + tool + "-" + state + ".txt")
			if err != nil {
				t.Fatal(err)
			}
			return string(raw)
		}
		for _, state := range []string{"80-question", "wide-work-text"} {
			pane := &boxPane{before: read("80-rest"), after: read(state)}
			if err := sendTo(pane, tool, "next one"); !errors.Is(err, ErrInputBoundary) || len(pane.sent) != 1 {
				t.Errorf("%s %s: sent %q, error %v", tool, state, pane.sent, err)
			}
		}
	}
}

// The first message of a launch waits for the box, not for a prompt pattern:
// Copilot 1.0.129 draws none that agent-deck knew.
func TestReadyPromptIsTheInputBox(t *testing.T) {
	for _, s := range recordedScreens(t) {
		if want := s.state == "start" || s.state == "rest"; want || strings.HasPrefix(s.state, "work") || s.state == "question" {
			if got := paneShowsReadyPrompt(&boxPane{before: s.screen}, s.tool, PromptGates{}); got != want {
				t.Errorf("%s: ready %v, want %v", s.name, got, want)
			}
		}
	}
}

// A long line that OpenCode is still taking in scrolls its box: between the
// start and the end of our text it shows a piece from the middle. That is
// ours, waited for and never submitted early; the end of it is submitted, and
// a stranger's text of the same length is not.
func TestInputBoxShowsTheMiddleOfALongMessage(t *testing.T) {
	var words []string
	for i := 0; i < 150; i++ {
		words = append(words, fmt.Sprintf("w%04d", i))
	}
	message := strings.Join(words, " ")
	raw, err := os.ReadFile("testdata/input_boxes/opencode-80-rest.txt")
	if err != nil {
		t.Fatal(err)
	}
	empty := string(raw)
	screen := func(from int) string {
		var rows []string
		for i := 0; i < 6; i++ {
			rows = append(rows, strings.Join(words[from+i*10:from+(i+1)*10], " "))
		}
		return fillOpenCodeBox(t, empty, rows)
	}
	middle, end := screen(40), screen(90)
	own := newOwnText(GateOpenCode, trimmedLines(empty), nil, message)
	box, ok := findInputBox(GateOpenCode, trimmedLines(middle))
	if !ok {
		t.Fatalf("no box in\n%s", middle)
	}
	if whole, coming := box.takes(own); whole || !coming {
		t.Errorf("middle: whole %v, still coming %v", whole, coming)
	}
	pane := &boxPane{before: empty, after: middle}
	if err := sendTo(pane, GateOpenCode, message); err == nil || len(pane.sent) != 1 {
		t.Errorf("middle: sent %d, error %v", len(pane.sent), err)
	}
	pane = &boxPane{before: empty, after: end}
	if err := sendTo(pane, GateOpenCode, message); err != nil || len(pane.sent) != 2 {
		t.Errorf("end: sent %d, error %v", len(pane.sent), err)
	}
	other := newOwnText(GateOpenCode, trimmedLines(empty), nil, strings.ReplaceAll(message, "w0060", "x0060"))
	if whole, coming := box.takes(other); whole || coming {
		t.Errorf("another text: whole %v, still coming %v", whole, coming)
	}
}

// fillOpenCodeBox is an empty OpenCode screen with rows in its box.
func fillOpenCodeBox(t *testing.T, empty string, rows []string) string {
	t.Helper()
	lines := strings.Split(empty, "\n")
	box, ok := findInputBox(GateOpenCode, trimmedLines(empty))
	if !ok || !box.isEmpty() {
		t.Fatalf("no empty box in\n%s", empty)
	}
	spine := lines[box.top][:strings.Index(lines[box.top], "┃")] + "┃  "
	var filled []string
	for _, row := range rows {
		filled = append(filled, spine+row)
	}
	out := append([]string(nil), lines[:box.top+1]...)
	out = append(out, filled...)
	return strings.Join(append(out, lines[box.bottom-2:]...), "\n")
}

// OpenCode draws its dialogs over the pane and leaves the box in view. A dialog
// that opens over our typed text gets no Enter: in the palette it would run the
// highlighted command.
func TestOpenCodeDialogOverOurText(t *testing.T) {
	raw, err := os.ReadFile("testdata/input_boxes/opencode-80-rest.txt")
	if err != nil {
		t.Fatal(err)
	}
	for name, message := range map[string]string{"own": "hello there", "own24": "undo", "ownhome": "undo", "ownstatus": "hello"} {
		dialog, err := os.ReadFile("testdata/input_boxes/opencode-" + name + "-dialog.txt")
		if err != nil {
			t.Fatal(err)
		}
		pane := &boxPane{before: string(raw), after: string(dialog)}
		if err := sendTo(pane, GateOpenCode, message); !errors.Is(err, ErrInputBoundary) || len(pane.sent) != 1 {
			t.Errorf("%s: sent %q, error %v", name, pane.sent, err)
		}
	}
}

// The fold marker of a one-line paste does not stand for a short message.
func TestOpenCodeFoldMarkerOfAShortMessage(t *testing.T) {
	raw, err := os.ReadFile("testdata/input_boxes/opencode-80-rest.txt")
	if err != nil {
		t.Fatal(err)
	}
	folded := fillOpenCodeBox(t, string(raw), []string{"[Pasted ~1 lines]"})
	for _, tc := range []struct {
		message string
		keys    int
	}{{"ok", 1}, {strings.Repeat("long ", 60), 2}} {
		pane := &boxPane{before: string(raw), after: folded}
		if err := sendTo(pane, GateOpenCode, tc.message); len(pane.sent) != tc.keys {
			t.Errorf("%.10q: sent %d, want %d, error %v", tc.message, len(pane.sent), tc.keys, err)
		}
	}
}

// A message that ends in a name these programs open a list for gets a space, so
// that the Enter sends it. Nothing else is changed.
func TestANameAtTheEndGetsASpace(t *testing.T) {
	for message, want := range map[string]string{
		"read @notes.txt": "read @notes.txt ", "to me@home.example": "to me@home.example ", "fix #12": "fix #12 ",
		"read @notes.txt ": "read @notes.txt ", "read @notes.txt\n": "read @notes.txt\n", "read @notes.txt please": "read @notes.txt please",
		"/fork": "/fork ", "/fork now": "/fork now", "/tmp/a": "/tmp/a", "/": "/", "C#": "C#", "": "", " ": " ",
	} {
		for _, tool := range []string{GateGemini, "copilot", GateOpenCode, "opencode2", GateAntigravity} {
			want := want
			if message == "/fork" && tool != "copilot" && tool != GateAntigravity {
				want = message // the space would make it a message, not a command
			}
			if got := closeNameList(tool, message); got != want {
				t.Errorf("%s: %q becomes %q, want %q", tool, message, got, want)
			}
		}
		for _, tool := range []string{GateClaude, GateCodex, "pi", "hermes", GateShell, GateCustom, ""} {
			if got := closeNameList(tool, message); got != message {
				t.Errorf("%s: %q was changed to %q", tool, message, got)
			}
		}
	}
}

// The Enter after a "/command" runs the first entry of the open list. It is
// pressed when that entry is our command, not for a shortened one.
func TestACommandRunsOnlyItself(t *testing.T) {
	for _, tc := range []struct {
		tool, screen, message, sent string
	}{
		{GateOpenCode, "status", "/status", "/status"},
		{GateOpenCode, "fork", "/fork", "/fork"},
		{GateOpenCode, "sta", "/sta", ""},
		{GateGemini, "stats", "/stats", "/stats"},
		{GateGemini, "about", "/about", "/about"},
		{GateGemini, "sta", "/sta", ""},
		{"copilot", "usage", "/usage", "/usage "},
		{"copilot", "fork", "/fork", "/fork "},
		{"copilot", "nosuch", "/nosuch", "/nosuch "},
		{"copilot", "usa", "/usa", ""}, // its box shows "/usage"
		// A typing slip still lists a command, and one row can be all of a list.
		{"copilot", "usge", "/usge", ""},
		{"copilot", "cler", "/cler", ""},
		{"copilot", "long", "/add", ""},     // a long list has a scroll bar
		{"copilot", "clr", "/clr", "/clr "}, // no list: the program knows no such command
		{GateGemini, "clr", "/clr", ""},
		{GateGemini, "abt", "/abt", ""},
		// Written out in full, by a name that the list does not show.
		{GateGemini, "exit", "/exit", "/exit"},
		{GateGemini, "usage", "/usage", "/usage"},
		{GateOpenCode, "clear", "/clear", "/clear"},
		{GateOpenCode, "quit", "/quit", "/quit"},
	} {
		read := func(name string) string {
			raw, err := os.ReadFile("testdata/command_lists/" + tc.tool + "-" + name + ".ansi")
			if err != nil {
				t.Fatal(err)
			}
			return string(raw)
		}
		rest := "rest"
		if slices.Contains([]string{"clr", "abt", "exit", "usage"}, tc.screen) && tc.tool == GateGemini {
			rest = "rest2" // the same session, with its footer
		}
		pane := &boxPane{before: read(rest), after: read(tc.screen)}
		err := sendTo(pane, tc.tool, tc.message)
		if tc.sent == "" {
			if err == nil || len(pane.sent) != 1 {
				t.Errorf("%s %s: sent %q, error %v; want no Enter", tc.tool, tc.message, pane.sent, err)
			}
			continue
		}
		if err != nil || len(pane.sent) != 2 || pane.sent[0] != tc.sent {
			t.Errorf("%s %s: sent %q, error %v", tc.tool, tc.message, pane.sent, err)
		}
	}
}

// Copilot shows what a command takes behind it. Words of a person can stand
// there as well, and they are not sent along.
func TestOnlyACommandsHintMayFollowIt(t *testing.T) {
	read := func(name string) string {
		raw, err := os.ReadFile("testdata/command_lists/copilot-" + name + ".ansi")
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	const hint = "[worktree|<name>]"
	screen := read("fork")
	if !strings.Contains(screen, hint) {
		t.Fatal("the screen has no hint")
	}
	pane := &boxPane{before: read("rest"), after: screen}
	if err := sendTo(pane, "copilot", "/fork"); err != nil {
		t.Errorf("with its own hint: %v", err)
	}
	marked := strings.Replace(strings.Replace(screen, "❯ /fork", "  /fork", 1), "    /fork worktree", "  ❯ /fork worktree", 1)
	pane = &boxPane{before: read("rest"), after: marked}
	if err := sendTo(pane, "copilot", "/fork"); marked == screen || err == nil || len(pane.sent) != 1 {
		t.Errorf("another entry is marked: sent %q, error %v", pane.sent, err)
	}
	pane = &boxPane{before: read("rest"), after: strings.Replace(marked, "/fork "+hint, "/fork worktree", 1)}
	if err := sendTo(pane, "copilot", "/fork worktree"); err != nil {
		t.Errorf("the marked entry is our whole message: sent %q, error %v", pane.sent, err)
	}
	for _, words := range []string{"[1]", "<b>", "[delete all of it]", "<!-- and push -->", "[x] done", "and push"} {
		pane := &boxPane{before: read("rest"), after: strings.ReplaceAll(screen, hint, words)}
		if err := sendTo(pane, "copilot", "/fork"); err == nil || len(pane.sent) != 1 {
			t.Errorf("%s: sent %q, error %v; want no Enter", words, pane.sent, err)
		}
	}
}

// Without a list nobody can tell what the Enter runs. The programs show none
// once words follow the command.
func TestACommandWithoutAListIsNotRun(t *testing.T) {
	for _, tc := range []struct {
		tool, screen, message string
		sends                 bool
	}{
		{GateOpenCode, "nolist", "/fork", false},
		{GateOpenCode, "words", "/review the code", true},
		{GateGemini, "nolist", "/nosuch", false},
		{GateGemini, "words", "/clear now", true},
	} {
		raw, err := os.ReadFile("testdata/command_lists/" + tc.tool + "-" + tc.screen + ".ansi")
		if err != nil {
			t.Fatal(err)
		}
		screen := string(raw)
		if tc.tool == GateGemini { // it colours the command and its words apart
			screen = tmux.StripANSI(screen)
		}
		rest := strings.Replace(screen, tc.message, strings.Repeat(" ", len(tc.message)), 1)
		if rest == screen {
			t.Fatalf("%s %s: the text is not on the screen", tc.tool, tc.screen)
		}
		pane := &boxPane{before: rest, after: screen}
		err = sendTo(pane, tc.tool, tc.message)
		if tc.sends && (err != nil || len(pane.sent) != 2) || !tc.sends && (err == nil || len(pane.sent) != 1 || !strings.Contains(err.Error(), "does not offer")) {
			t.Errorf("%s %s: sent %q, error %v", tc.tool, tc.message, pane.sent, err)
		}
	}
}

// OpenCode without an entry for the command.
func TestACommandThatIsNotOfferedIsNotRun(t *testing.T) {
	box := inputBox{shape: inputBoxes[GateOpenCode][0], list: []string{" No matching items"}}
	own := &ownText{text: "/summarize", want: "/summarize"}
	if got := box.offersAnother(own); got != noEntry {
		t.Errorf("the chosen entry is %q", got)
	}
}

// Recorded screens do not change while a test waits.
func init() { commandListWait, noListWait = 0, 0 }

// The list that opens a moment after the text still stops the Enter.
func TestTheListMayComeLate(t *testing.T) {
	read := func(name string) string {
		raw, err := os.ReadFile("testdata/command_lists/opencode-" + name + ".ansi")
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	defer func(a, b time.Duration) { commandListWait, noListWait = a, b }(commandListWait, noListWait)
	commandListWait, noListWait = 300*time.Millisecond, 1500*time.Millisecond
	late := read("sta")
	early := regexp.MustCompile(`(?m)^.*/status .*$\n`).ReplaceAllString(late, "")
	if early == late {
		t.Fatal("the screen has no list")
	}
	pane := &latePane{boxPane: boxPane{before: read("rest"), after: early}, late: late, at: time.Now().Add(150 * time.Millisecond)}
	if err := Gated(pane, GateOpenCode).SetEchoWait(time.Second).SendKeysAndEnter("/sta"); err == nil || len(pane.sent) != 1 {
		t.Errorf("sent %q, error %v; want no Enter", pane.sent, err)
	}
}

type latePane struct {
	boxPane
	late string
	at   time.Time
}

func (p *latePane) CapturePaneFresh() (string, error) {
	if len(p.sent) > 0 && time.Now().After(p.at) {
		return p.late, nil
	}
	return p.boxPane.CapturePaneFresh()
}

// Crush during a turn is busy, not a menu: nothing is typed, and it says so.
func TestCrushDuringATurnIsBusy(t *testing.T) {
	raw, err := os.ReadFile("testdata/crush-turn.txt")
	if err != nil {
		t.Fatal(err)
	}
	pane := &boxPane{before: string(raw), after: string(raw)}
	var refused *InputBoundaryError
	if err := sendTo(pane, GateCustom, "hello"); !errors.As(err, &refused) || refused.Menu || len(pane.sent) > 0 || !strings.Contains(err.Error(), "Crush is working") {
		t.Errorf("sent %q, error %v", pane.sent, err)
	}
}
