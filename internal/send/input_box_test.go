package send

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
			if state == "question" && !strings.Contains(err.Error(), "interactive menu open") && !strings.Contains(err.Error(), "a question is open") {
				t.Errorf("an open question is refused with %v", err)
			}
			if WorkingAtInput(s.tool, s.screen) != strings.HasPrefix(state, "work") {
				t.Errorf("WorkingAtInput is %v", !strings.HasPrefix(state, "work"))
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
			if err := sendTo(pane, s.tool, text); err != nil || len(pane.sent) != 2 {
				t.Errorf("own text: sent %d, error %v", len(pane.sent), err)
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
