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
	"text":     "say hello to the list",
	"lines":    "first line of it\nsecond line\nthird line",
	"lines2":   "zeile 1\nzeile 2",
	"lines14":  numbered("zeile %d über", 14),
	"tall":     numbered("line %d of it", 14),
	"long":     strings.Repeat("word ", 260),
	"typed":    numberedWords(90) + "end",
	"5000":     strings.Repeat("x", 5000),
	"file":     "read @notes.txt",
	"list":     "/",
	"qcrush":   "qcrush",
	"at":       "look at @no",
	"words300": strings.ReplaceAll(numbered("some words of a longer line %d", 10), "\n", " "),
	"eight":    numbered("line %d of eight", 8),
	"status":   "/status",
	"path":     "/tmp/x please look",
	"near":     strings.ReplaceAll(numbered("some ordinary words %d", 60), "\n", " ")[:950],
	"ten":      tenLines(),
	"a4":       manyLines(1, 4), "b7": manyLines(1, 7), "c10": manyLines(1, 10),
	"wide": strings.Repeat("日本語字", 25),
	// Crush makes a file of it and leaves the box empty.
	"fourteen": numbered("line %d of fourteen", 14),
}

var recordedCommand = map[string]string{"gemini": "/stats", "copilot": "/usage", "opencode": "/agents"}

func numbered(format string, n int) string {
	var rows []string
	for i := 1; i <= n; i++ {
		rows = append(rows, fmt.Sprintf(format, i))
	}
	return strings.Join(rows, "\n")
}

func tenLines() string {
	words := strings.ReplaceAll(numbered("some ordinary words %d", 5), "\n", " ")[:74]
	var rows []string
	for i := 1; i <= 10; i++ {
		rows = append(rows, fmt.Sprintf("line %d of ten: %s", i, words))
	}
	return strings.Join(rows, "\n")
}

// manyLines is the text of the recordings typed in three pieces.
func manyLines(from, to int) string {
	words := strings.ReplaceAll(numbered("some ordinary words %d", 9), "\n", " ")[:83]
	var rows []string
	for i := from; i <= to; i++ {
		rows = append(rows, fmt.Sprintf("line %d %s", i, words))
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

func (p *boxPane) SendKeysChunked(keys string) error { p.sent = append(p.sent, keys); return nil }

func (p *boxPane) GetStatus() (string, error) { return "starting", nil }

func (p *boxPane) SendEnter() error { p.sent = append(p.sent, "Enter"); return nil }

func sendTo(p *boxPane, tool, message string) error {
	return Gated(p, tool).SetEchoWait(time.Millisecond).SendKeysAndEnter(message)
}

// Every program's empty box at rest takes a message; a box that holds text, a
// running turn and an open question take nothing.
func TestInputBoxesOfTheRealPrograms(t *testing.T) {
	fastInput(t)
	for _, s := range recordedScreens(t) {
		t.Run(s.name, func(t *testing.T) {
			t.Parallel()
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
			} else if state == "question" || crushAsks[s.name] {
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
			if MessageRefusal(s.tool, text) != nil {
				return // only a person's draft can start like this; above, it was left alone
			}
			if s.tool == GateCrush && strings.HasSuffix(state, "-at") {
				return // the list of files is open; ours ends in a space, which closes it
			}
			if len(crushPieces(s.tool, text, s.screen)) > 1 {
				return // typed in pieces: TestCrushInPieces
			}
			// The same box after we typed that text: ours, and only then.
			empty := s.empty(t)
			pane = &boxPane{before: empty, after: s.screen}
			gated := Gated(pane, s.tool).SetEchoWait(time.Millisecond)
			if err := gated.SendKeysAndEnter(text); err != nil || len(pane.sent) != 2 || !gated.BoxHeldMessage() {
				t.Errorf("own text: sent %d, held %v, error %v", len(pane.sent), gated.BoxHeldMessage(), err)
			}
			if strings.HasSuffix(state, "-fourteen") {
				return // a long paste becomes a file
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

func TestOpenCodeSteeringChecksPastedText(t *testing.T) {
	raw, err := os.ReadFile("testdata/input_boxes/opencode-80-work1.txt")
	if err != nil {
		t.Fatal(err)
	}
	const message = "change direction"
	for _, tc := range []struct {
		echo      string
		wantEnter bool
	}{
		{message, true},
		{"", false},
		{"other draft " + message, false},
	} {
		pane := &boxPane{before: string(raw), after: fillOpenCodeBox(t, string(raw), []string{tc.echo})}
		gate := Gated(pane, GateOpenCode).SetEchoWait(time.Millisecond)
		gate.AllowOpenCodeSteering()
		err := gate.SendKeysAndEnter(message)
		if (err == nil) != tc.wantEnter || len(pane.sent) == 0 || pane.sent[0] != message || slices.Contains(pane.sent, "Enter") != tc.wantEnter {
			t.Errorf("echo %q: keys %q, error %v", tc.echo, pane.sent, err)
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

// These programs make a new line of a "\\" at the end and the Enter, unless a space
// follows it. A shell reads "\\" as "the line goes on" and would run the command after
// a space: there, and in every other program, the message goes out as it is.
func TestABackslashAtTheEndGetsASpace(t *testing.T) {
	for _, tool := range []string{GateClaude, GateCodex, GateGemini, GateAntigravity, "copilot", "pi",
		GateOpenCode, "opencode2", GateCrush, "hermes", "omp", "kimi", GateShell, GateCustom, ""} {
		for message, want := range map[string]string{
			`rm x \`: `rm x \ `, `C:\work\`: `C:\work\ `, `\`: `\ `, "one\ntwo \\": "one\ntwo \\ ",
			`rm x \ `: `rm x \ `, `a \ b`: `a \ b`, "a \\\n": "a \\\n",
		} {
			switch tool {
			case GateClaude, GateGemini, GateAntigravity, "copilot", "pi", "kimi":
			default:
				want = message
			}
			if got := closeNameList(tool, message); got != want {
				t.Errorf("%s: %q becomes %q, want %q", tool, message, got, want)
			}
		}
	}
	pane := &flipPane{status: []string{"waiting"}, frame: func(typed string) string { return "$ " + typed }}
	if err := gatedSubmit(pane, GateShell, `rm x \`, 0, false, false, nil); err != nil || !slices.Contains(pane.typed, `rm x \`) {
		t.Errorf("a shell got %q, %v", pane.typed, err)
	}
	// Antigravity gets another key than the Enter to send it.
	read := func(name string) string {
		b, err := os.ReadFile("testdata/antigravity-1.6.3/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	box := &boxPane{before: read("rest.txt"), after: strings.Replace(read("own-text.txt"), "say direct1-end", `rm x \`, 1)}
	if err := sendTo(box, GateAntigravity, `rm x \`); err != nil || len(box.sent) != 2 || box.sent[0] != `rm x \ ` {
		t.Errorf("Antigravity: %q, %v", box.sent, err)
	}
}

// Claude's message is changed only while its input box is on the screen, in the look
// that lets the first key out.
func TestABackslashForClaudeNeedsItsBox(t *testing.T) {
	defer func(d time.Duration) { firstInputWait = d }(firstInputWait)
	firstInputWait = 100 * time.Millisecond
	rule := strings.Repeat("─", 60)
	box := func(text string) string {
		return "⏺ done\n\n" + rule + "\n❯ " + text + "\n" + rule + "\n  ? for shortcuts\n"
	}
	line := func(text string) string { return "⏺ done\n\n❯ " + text + "\n" }
	const msg = `list x \`
	for name, tc := range map[string]struct {
		looks []string // the screens before the first key, the last one stays
		after func(string) string
		typed string
	}{
		"box":                      {[]string{box("")}, box, msg + " "},
		"no box":                   {[]string{line("")}, line, msg},
		"no box in the first look": {[]string{line(""), box("")}, box, msg},
		"no box in the next look":  {[]string{box(""), line(""), box("")}, box, msg + " "},
		"no box after the first":   {[]string{box(""), line("")}, line, ""},
	} {
		t.Run(name, func(t *testing.T) {
			pane := &looksPane{looks: tc.looks, after: tc.after}
			err := Gated(pane, GateClaude).SetEchoWait(time.Millisecond).SendKeysAndEnter(msg)
			if pane.typed != tc.typed {
				t.Errorf("typed %q, want %q, error %v", pane.typed, tc.typed, err)
			}
			if want := min(len(tc.typed), 1); pane.enters != want || (err == nil) != (want == 1) {
				t.Errorf("%d Enters, error %v; want %d", pane.enters, err, want)
			}
		})
	}
	for screen, want := range map[string]bool{box(""): true, line(""): false, box("") + "\n❯ ": false, box("") + "\nuser@host:~$ ": false} {
		if got := claudeBoxShown(screen); got != want {
			t.Errorf("claudeBoxShown is %v, want %v:\n%s", got, want, screen)
		}
	}
	// Any other message stays as it is, box or no box.
	pane := &looksPane{looks: []string{line("")}, after: line}
	if err := Gated(pane, GateClaude).SetEchoWait(time.Millisecond).SendKeysAndEnter("hello"); err != nil || pane.typed != "hello" || pane.enters != 1 {
		t.Errorf("hello: typed %q, %d Enters, %v", pane.typed, pane.enters, err)
	}
}

// looksPane shows looks one after the other until something is typed.
type looksPane struct {
	looks  []string
	after  func(string) string
	typed  string
	enters int
}

func (p *looksPane) CapturePaneFresh() (string, error) {
	if p.typed != "" {
		return p.after(p.typed), nil
	}
	screen := p.looks[0]
	if len(p.looks) > 1 {
		p.looks = p.looks[1:]
	}
	return screen, nil
}
func (p *looksPane) GetStatus() (string, error)     { return "waiting", nil }
func (p *looksPane) SendKeysChunked(k string) error { p.typed += k; return nil }
func (p *looksPane) SendEnter() error               { p.enters++; return nil }
func (p *looksPane) SendKeysAndEnterChecked(k string, capture func() (string, error), check tmux.PostPasteCheck) error {
	p.typed += k
	if ok, err := check(capture()); !ok {
		return err
	}
	return p.SendEnter()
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

// The screen has changed before the Enter: no Enter. A short message of ours is
// not the file somebody else attached.
func TestCrushDialogAfterTyping(t *testing.T) {
	read := func(name string) string {
		raw, err := os.ReadFile("testdata/input_boxes/crush-" + name + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	for _, after := range []string{"quit120-dialog", "models200-dialog", "commands120-dialog", "sessions200-dialog", "command120-dialog", "write200-dialog", "ask120-dialog", "choose60-dialog", "120-chat", "120-start-fourteen", "120-work1"} {
		pane := &boxPane{before: read("120-rest"), after: read(after)}
		if err := sendTo(pane, GateCrush, "next one"); !errors.Is(err, ErrInputBoundary) || len(pane.sent) != 1 {
			t.Errorf("%s: sent %q, error %v", after, pane.sent, err)
		}
	}
}

// cursorPane is a boxPane whose cursor is known.
type cursorPane struct {
	boxPane
	column, row int
	shown       bool
}

func (p *cursorPane) Cursor() (int, int, bool, error) { return p.column, p.row, p.shown, nil }

// The cursor is an extra reason to refuse Crush, never one to type. In every
// recorded size it stands in the box when the box takes the keys, and outside
// it or hidden under every dialog.
func TestCrushCursorOnlyRefuses(t *testing.T) {
	fastInput(t)
	read := func(file string) *cursorPane {
		screen, err := os.ReadFile(strings.TrimSuffix(file, ".cursor") + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		place, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		p := &cursorPane{boxPane: boxPane{before: string(screen), after: string(screen)}}
		flag := 0
		if _, err := fmt.Sscan(string(place), &flag, &p.column, &p.row); err != nil {
			t.Fatal(err)
		}
		p.shown = flag == 1
		return p
	}
	files, _ := filepath.Glob("testdata/input_boxes/crush-*.cursor")
	sizes := map[string]int{}
	for _, file := range files {
		_, state, _ := strings.Cut(strings.TrimPrefix(strings.TrimSuffix(filepath.Base(file), ".cursor"), "crush-"), "-")
		p := read(file)
		if state == "dialog" || state == "chat" {
			// The cursor alone, on the same size's box at rest, refuses too.
			rows := len(strings.Split(strings.TrimRight(p.before, "\n"), "\n"))
			for _, rest := range files {
				if q := read(rest); strings.HasSuffix(rest, "-rest.cursor") && len(strings.Split(strings.TrimRight(q.before, "\n"), "\n")) == rows {
					q.column, q.row, q.shown = p.column, p.row, p.shown
					// The question tool takes the place of the box; the missing box refuses.
					if !cursorAway(q, GateCrush, q.before) && !strings.HasPrefix(filepath.Base(file), "crush-ask") {
						t.Errorf("%s: this cursor passes on %s", file, rest)
					}
				}
			}
			continue
		}
		if cursorAway(p, GateCrush, p.before) {
			t.Errorf("%s: the box has the keys, but its cursor counts as away", file)
		}
		sizes[state]++
		if state != "rest" && state != "start" {
			continue
		}
		if _ = Gated(p, GateCrush).SetEchoWait(time.Millisecond).SendKeysAndEnter("next one"); len(p.sent) != 1 {
			t.Errorf("%s: typed %q at rest", file, p.sent)
		}
		p = read(file)
		p.shown = false
		err := Gated(p, GateCrush).SetEchoWait(time.Millisecond).SendKeysAndEnter("next one")
		if len(p.sent) > 0 || !errors.Is(err, ErrInputBoundary) || !strings.Contains(err.Error(), "does not have the cursor") {
			t.Errorf("%s: hidden cursor: typed %q, error %v", file, p.sent, err)
		}
	}
	if sizes["start"] < 4 || sizes["rest"] < 4 {
		t.Errorf("not every size has a cursor at rest: %v", sizes)
	}
}

// Crush's side column can end in the row of the box. It is no text in the box,
// neither before nor after we typed, and our own text beside it is not cut.
func TestCrushSideColumnIsNoText(t *testing.T) {
	raw, err := os.ReadFile("testdata/input_boxes/crush-table120-rest.txt")
	if err != nil {
		t.Fatal(err)
	}
	rest := string(raw)
	rows := strings.Split(rest, "\n")
	at := -1
	for i, row := range rows {
		if strings.HasPrefix(row, "   > Ready") && strings.HasSuffix(row, "● jq") {
			at = i
		}
	}
	if at < 0 {
		t.Fatal("no row with the side column in it")
	}
	fill := func(text string) string {
		filled := append([]string(nil), rows...)
		filled[at] = "   > " + text + strings.Repeat(" ", 88-5-len(text)) + "● jq"
		return strings.Join(filled, "\n")
	}
	pane := &boxPane{before: rest, after: fill("run the tests")}
	if err := sendTo(pane, GateCrush, "run the tests"); err != nil || len(pane.sent) != 2 {
		t.Errorf("own text: sent %q, error %v", pane.sent, err)
	}
	pane = &boxPane{before: rest, after: fill("run the tests now")}
	if err := sendTo(pane, GateCrush, "run the tests"); err == nil || len(pane.sent) != 1 {
		t.Errorf("other text: sent %q, error %v", pane.sent, err)
	}
	pane = &boxPane{before: fill("a draft"), after: fill("a draft")}
	if err := sendTo(pane, GateCrush, "run the tests"); err == nil || len(pane.sent) != 0 || !strings.Contains(err.Error(), "text is waiting") {
		t.Errorf("a draft: sent %q, error %v", pane.sent, err)
	}
}

// A pane narrower or lower than a dialog of Crush shows only a part of its
// frame. Any corner refuses, and the frame of the queue is still none.
func TestCrushFrameCutOff(t *testing.T) {
	read := func(name string) []string {
		raw, err := os.ReadFile("testdata/input_boxes/crush-" + name + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(string(raw), "\n")
	}
	cut := func(rows []string, from, to int) string {
		var out []string
		for _, row := range rows {
			out = append(out, cutColumns(row, from, to))
		}
		return strings.Join(out, "\n")
	}
	rows := read("quit120-dialog") // its frame is 34 columns wide, from column 43
	for what, screen := range map[string]string{
		"right side": cut(rows, 0, 60), "left side": cut(rows, 60, 200),
		"upper border": strings.Join(rows[20:], "\n"), "lower border": strings.Join(rows[:20], "\n"),
	} {
		if !framedOverPane(screen) {
			t.Errorf("a dialog without its %s is not seen", what)
		}
	}
	for _, name := range []string{"120-work2", "42-work2", "60-work2", "60-work3", "table42-rest", "table60-rest", "code80-rest", "long120-rest"} {
		if framedOverPane(strings.Join(read(name), "\n")) {
			t.Errorf("%s counts as a dialog", name)
		}
	}
}

// Whatever the width does to a dialog of Crush, no key goes to it: every
// recorded one, wrapped at each width. A screen at rest still takes the message
// at each width; Crush cuts its rows off there and never wraps them.
func TestCrushAtEveryWidth(t *testing.T) {
	fastInput(t)
	dialogs, rests, gone := 0, 0, 0
	for _, s := range recordedScreens(t) {
		if s.tool != GateCrush {
			continue
		}
		for _, width := range []int{100, 80, 60, 42, 30} {
			var wrapped, cut []string
			for _, row := range strings.Split(s.screen, "\n") {
				cut = append(cut, cutColumns(row, 0, width))
				wrapped = append(wrapped, cutColumns(row, 0, width))
				for from := width; cutColumns(row, from, from+width) != ""; from += width {
					wrapped = append(wrapped, cutColumns(row, from, from+width))
				}
			}
			switch s.state {
			case "dialog":
				dialogs++
				for how, rows := range map[string][]string{"wrapped": wrapped, "cut off": cut} {
					screen := strings.Join(rows, "\n")
					if how == "cut off" && framedOverPane(s.screen) && !strings.ContainsAny(screen, "╭╰") {
						// The frame starts right of the cut: the recorded cursor refuses.
						gone++
						p := &cursorPane{boxPane: boxPane{before: screen, after: screen}}
						place, err := os.ReadFile("testdata/input_boxes/" + s.name + ".cursor")
						if err != nil {
							t.Fatal(err)
						}
						flag := 0
						if _, err := fmt.Sscan(string(place), &flag, &p.column, &p.row); err != nil {
							t.Fatal(err)
						}
						p.shown = flag == 1
						err = Gated(p, GateCrush).SetEchoWait(time.Millisecond).SendKeysAndEnter("hello there")
						if len(p.sent) > 0 || !errors.Is(err, ErrInputBoundary) {
							t.Errorf("%s cut off at %d, frame gone: typed %q, error %v", s.name, width, p.sent, err)
						}
						continue
					}
					pane := &boxPane{before: screen, after: screen}
					err := sendTo(pane, GateCrush, "hello there")
					if len(pane.sent) > 0 || !errors.Is(err, ErrMenuOpen) || !strings.Contains(err.Error(), "not sent, a dialog is open") {
						t.Errorf("%s %s at %d: typed %q, error %v", s.name, how, width, pane.sent, err)
					}
				}
			case "rest", "start":
				rests++
				screen := strings.Join(cut, "\n")
				pane := &boxPane{before: screen, after: screen}
				if err := sendTo(pane, GateCrush, "hello there"); len(pane.sent) != 1 {
					t.Errorf("%s at %d: typed %q, error %v", s.name, width, pane.sent, err)
				}
			}
		}
	}
	if gone != 23 {
		t.Errorf("%d cuts are refused by the cursor, want 23", gone)
	}
	if dialogs < 200 || rests < 150 {
		t.Errorf("only %d dialogs and %d screens at rest", dialogs, rests)
	}
}
