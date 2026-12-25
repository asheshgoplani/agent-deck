package send

import (
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// questionScreens are recorded screens of the real programs, each with an open
// question or at rest. Two window sizes: 140x45 and a pane 42 columns wide.
func questionScreens(t *testing.T) map[string]string {
	t.Helper()
	screens := map[string]string{}
	add := func(name, path string) {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		screens[name] = tmux.StripANSI(string(raw))
	}
	for _, pattern := range []string{"questions/*", "input_boxes/*question.txt", "input_boxes/*-120-rest.txt"} {
		files, err := filepath.Glob(filepath.Join("testdata", pattern))
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: %d files, %v", pattern, len(files), err)
		}
		for _, f := range files {
			name := filepath.Base(f)
			add(strings.TrimSuffix(name, filepath.Ext(name)), f)
		}
	}
	for name, file := range map[string]string{
		"codex-lined-question":  "codex-0.177.1/lined-permission.ansi",
		"codex-shaded-question": "codex-0.177.1/shaded-permission.ansi",
		"agy-old-question":      "antigravity-1.6.3/question.txt",
		"kimi-perm-question":    "../../tmux/testdata/status_corpus/kimi-local-2.4.1-tool-permission.txt",
		"kimi-trust-question":   "../../tmux/testdata/status_corpus/kimi-local-2.4.1-folder-trust.txt",
		"devin-perm-question":   "../../tmux/testdata/status_corpus/devin-local-3000.15.14-tool-approval.txt",
		"devin-idle-rest":       "../../tmux/testdata/status_corpus/devin-local-3000.15.14-idle.txt",
		"kimi-idle-rest":        "../../tmux/testdata/status_corpus/kimi-local-2.4.1-idle.txt",
		"claude-menu-question":  "../../tmux/testdata/background_work/workflow-permission-menu.txt",
		"claude-idle-rest":      "../../tmux/testdata/pane_status/claude-idle.txt",
		"codex-trust-question":  "../../tmux/testdata/issue3463/codex-0.162.1-trust-dir-w120.txt",
	} {
		add(name, filepath.Join("testdata", file))
	}
	return screens
}

func screenTool(name string) string {
	tool := strings.SplitN(name, "-", 2)[0]
	switch tool {
	case "agy":
		return GateAntigravity
	case "claude":
		return GateClaude
	}
	return tool
}

// sendScreen gates pane as session.GatedPane does: a program without a reader
// of its own is judged by its prompt patterns.
func sendScreen(pane *boxPane, name, message string) error {
	tool := screenTool(name)
	var patterns *tmux.ResolvedPatterns
	if raw := tmux.DefaultRawPatterns(tool); patternGateTool(tool) && raw != nil {
		var err error
		if patterns, err = tmux.CompilePatterns(raw); err != nil {
			return nil
		}
	}
	return GatedWithPatterns(pane, tool, patterns).SetEchoWait(time.Millisecond).SendKeysAndEnter(message)
}

// narrowed redraws screen in a window of width columns: rules are cut, text
// wraps, also inside a frame.
func narrowed(screen string, width int) string {
	var out []string
	for _, line := range strings.Split(screen, "\n") {
		line = strings.TrimRight(line, " \u00a0")
		if utf8.RuneCountInString(line) <= width {
			out = append(out, line)
			continue
		}
		r := []rune(line)
		body := strings.TrimSpace(line)
		if first, _ := utf8.DecodeRuneInString(body); strings.ContainsRune("─━═╌▀▄╭╰┌└╹", first) {
			out = append(out, string(r[:width-1])+string(r[len(r)-1]))
			continue
		}
		left, right, inner := "", "", line
		if strings.HasPrefix(body, "│") && strings.HasSuffix(body, "│") {
			left, right, inner = "│", "│", strings.TrimSuffix(strings.TrimPrefix(body, "│"), "│")
		}
		room := width - 2*utf8.RuneCountInString(left)
		indent := strings.Repeat(" ", min(room/3, len(inner)-len(strings.TrimLeft(inner, " "))))
		row := indent
		flush := func() {
			pad := ""
			if n := room - utf8.RuneCountInString(row); right != "" && n > 0 {
				pad = strings.Repeat(" ", n)
			}
			out = append(out, left+row+pad+right)
			row = indent
		}
		for _, word := range strings.Fields(inner) {
			for utf8.RuneCountInString(indent+word) > room {
				if row != indent {
					flush()
				}
				w := []rune(word)
				cut := room - len(indent)
				row, word = indent+string(w[:cut]), string(w[cut:])
				flush()
			}
			switch {
			case row == indent:
				row += word
			case utf8.RuneCountInString(row+" "+word) <= room:
				row += " " + word
			default:
				flush()
				row += word
			}
		}
		flush()
	}
	return strings.Join(out, "\n")
}

// taller puts rows of a long command under the row that names the command.
func taller(screen string, rows int) string {
	lines := strings.Split(screen, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		at := strings.Index(lines[i], "touch ")
		if at < 0 {
			continue
		}
		width := utf8.RuneCountInString(strings.TrimRight(lines[i], " "))
		var more []string
		for n := 0; n < rows; n++ {
			row := "   && echo step of the command"
			if trimmed := strings.TrimSpace(lines[i]); strings.HasPrefix(trimmed, "│") {
				row = "│" + row + strings.Repeat(" ", max(0, width-2-len(row))) + "│"
			}
			more = append(more, row)
		}
		lines = append(lines[:i+1:i+1], append(more, lines[i+1:]...)...)
		break
	}
	return lastRows(strings.Join(lines, "\n"), 45)
}

// lastRows is what a window of that height shows of screen.
func lastRows(screen string, height int) string {
	lines := strings.Split(strings.TrimRight(screen, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-height):], "\n")
}

// No height of a question is special: every one from its own up to one that
// fills the window and more, in a window of 24 and one of 45 rows.
func TestAQuestionOfAnyHeightTakesNoKey(t *testing.T) {
	defer func(d time.Duration) { firstInputWait = d }(firstInputWait)
	firstInputWait = time.Millisecond
	screens := questionScreens(t)
	for _, name := range screenNames(screens, "question") {
		messages := []string{"hello there"}
		if strings.HasPrefix(name, "pi-") {
			messages = append(messages, "1", "y")
		}
		for _, height := range []int{24, 45} {
			for rows := 0; rows <= height+2; rows++ {
				screen := lastRows(taller(screens[name], rows), height)
				for _, message := range messages {
					pane := &boxPane{before: screen, after: screen}
					if err := sendScreen(pane, name, message); err == nil || len(pane.sent) > 0 {
						t.Errorf("%s, %d more rows, window of %d: %q typed %q, error %v", name, rows, height, message, pane.sent, err)
					}
				}
			}
		}
	}
}

func screenNames(screens map[string]string, state string) []string {
	var names []string
	for name := range screens {
		if strings.HasSuffix(name, state) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// An open question takes no key, not even one letter, whatever the width of
// the window and however tall the question is.
func TestAnOpenQuestionTakesNoKeyAtAnySize(t *testing.T) {
	defer func(d time.Duration) { firstInputWait = d }(firstInputWait)
	firstInputWait = time.Millisecond
	screens := questionScreens(t)
	for _, name := range screenNames(screens, "question") {
		for _, rows := range []int{0, 3, 10, 40} {
			for _, width := range []int{400, 100, 80, 60, 42, 30} {
				screen := narrowed(taller(screens[name], rows), width)
				for _, message := range []string{"hello there", "y", "1"} {
					pane := &boxPane{before: screen, after: screen}
					err := sendScreen(pane, name, message)
					if len(pane.sent) > 0 || err == nil {
						t.Errorf("%s, %d more rows, %d columns: %q typed %q, error %v", name, rows, width, message, pane.sent, err)
					} else if !strings.Contains(err.Error(), "question is open") && !strings.Contains(err.Error(), "a question is in the place") && !strings.Contains(err.Error(), "a question may be open") {
						t.Errorf("%s, %d more rows, %d columns: the reason is %v", name, rows, width, err)
					}
				}
			}
		}
	}
}

// At rest every size takes a message. The three programs of the table are
// here with real screens of 30, 42 and 120 columns only: they draw other rows
// around the box in a narrow window, and Devin was recorded at one size.
func TestAScreenAtRestTakesAMessageAtAnySize(t *testing.T) {
	defer func(d time.Duration) { firstInputWait = d }(firstInputWait)
	firstInputWait = time.Millisecond
	screens := questionScreens(t)
	for _, name := range append(screenNames(screens, "rest"), screenNames(screens, "start")...) {
		if screenTool(name) == "omp" {
			continue // recorded without the colours its box is read by: TestOhMyPiTakesAMessageAtRest
		}
		widths := []int{400, 100, 80, 60, 42, 30}
		if tool := screenTool(name); len(boxShapes(tool)) > 0 || tool == "devin" {
			widths = widths[:1]
		}
		for _, width := range widths {
			screen := narrowed(screens[name], width)
			pane := &boxPane{before: screen, after: screen}
			if err := sendScreen(pane, name, "hello there"); len(pane.sent) == 0 {
				t.Errorf("%s, %d columns: refused: %v", name, width, err)
			}
		}
	}
}

// Oh My Pi keeps its input box on the screen under a question. The box alone
// does not say that a message can go in, so no key of any kind goes out while
// one is open: not the text, not an Enter, not one more Enter.
func TestOhMyPiTakesNoKeyUnderAQuestion(t *testing.T) {
	screens := questionScreens(t)
	rest := ompScreen(t, "80x24-rest")
	for _, name := range screenNames(screens, "question") {
		if !strings.HasPrefix(name, "omp-") {
			continue
		}
		question := screens[name]
		for _, message := range []string{"hello there", "a", "y", "1", "", "Please also have a look at the documentation and add a short summary of all the steps, thanks"} {
			pane := &boxPane{before: question, after: question}
			err := Gated(pane, "omp").SetEchoWait(time.Millisecond).SendKeysAndEnter(message)
			if err == nil || len(pane.sent) > 0 || !strings.Contains(err.Error(), "a question is open in the session") {
				t.Errorf("%s, %q: typed %q, error %v", name, message, pane.sent, err)
			}
			// It opens while the text is typed.
			pane = &boxPane{before: rest, after: question}
			err = Gated(pane, "omp").SetEchoWait(time.Millisecond).SendKeysAndEnter(message)
			if err == nil || len(pane.sent) > 1 || slices.Contains(pane.sent, "Enter") {
				t.Errorf("%s, %q, opened late: typed %q, error %v", name, message, pane.sent, err)
			}
		}
		pane := &boxPane{before: question, after: question}
		if err := Gated(pane, "omp").SetEchoWait(time.Millisecond).SendEnter(); err == nil || len(pane.sent) > 0 {
			t.Errorf("%s: an Enter alone went out, error %v", name, err)
		}
		if !MenuOpenOnPane("omp", question) {
			t.Errorf("%s: no question seen", name)
		}
	}
	// Any other thing over the box, in no words or frame we know.
	for _, over := range []string{"╰──────╯", "├──────┤", "  Pick a model", "> yes", " (y/n)"} {
		lines := strings.Split(strings.TrimRight(rest, "\n "), "\n")
		lines[len(lines)-3] = over
		screen := strings.Join(lines, "\n")
		pane := &boxPane{before: screen, after: screen}
		if err := sendTo(pane, "omp", "hello"); err == nil || len(pane.sent) > 0 {
			t.Errorf("%q over the box: typed %q, error %v", over, pane.sent, err)
		}
	}
	// A frame further up is part of the conversation, and a turn takes a message.
	turn, err := os.ReadFile("testdata/omp-turn.txt")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(rest, "\n")
	for name, screen := range map[string]string{"turn": string(turn), "frame in the reply": "╭─ Allow tool: bash ─╮\n│ ❯ Approve │\n╰──────╯\n\n" + strings.Join(lines[2:], "\n")} {
		pane := &boxPane{before: screen, after: screen}
		if _ = sendTo(pane, "omp", "hello"); len(pane.sent) == 0 {
			t.Errorf("%s: refused", name)
		}
	}
}
