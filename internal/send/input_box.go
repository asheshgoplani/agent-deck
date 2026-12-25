package send

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/mattn/go-runewidth"
)

// boxShape is how one program draws its input box. inputBoxes is the table of
// them, each recorded from the real program (testdata/input_boxes). A pane
// that shows none of its tool's shapes is judged by the tool's older reader.
type boxShape struct {
	program string // the program and the version it was recorded from
	// top and bottom are the box's border rows. A nil top means the box is
	// the run of rows with a left side above bottom.
	top, bottom *regexp.Regexp
	prompt      *regexp.Regexp // what the first row starts with; nil: nothing
	// over is a row the program draws at most 3 rows above the box and above
	// nothing else; nil: none.
	over  *regexp.Regexp
	empty *regexp.Regexp // the text of a box nobody typed into
	// working matches the row next to the box that a running turn draws:
	// one of the last statusRows rows above it, or a row below it.
	working    *regexp.Regexp
	statusRows int
	footer     int            // most non-blank rows below the box
	refused    *regexp.Regexp // a row below the box in a mode that takes no message
	// question is the head of a question drawn in the box's place, where its
	// options do not read as a menu.
	question *regexp.Regexp
	// fold is the row a long paste becomes, and folds what it can say of text.
	fold  *regexp.Regexp
	folds func(text string) []string
}

func messageLines(text string) int {
	return strings.Count(strings.TrimSuffix(text, "\n"), "\n") + 1
}

func linesOrChars(text string) []string {
	return []string{fmt.Sprintf("%d lines", messageLines(text)), fmt.Sprintf("%d chars", utf8.RuneCountInString(text))}
}

var inputBoxes = map[string][]boxShape{
	GateGemini: {{
		program:    "Gemini CLI 0.74.1",
		top:        regexp.MustCompile(`^(?:▄{20,}|─{20,})$`), // a rule with NO_COLOR
		bottom:     regexp.MustCompile(`^(?:▀{20,}|─{20,})$`),
		prompt:     regexp.MustCompile(`^ [>*](?: |$)`),
		over:       regexp.MustCompile(`^─{20,}$`), // sent messages are framed like the box
		empty:      regexp.MustCompile(`^(?:Type your message or @path/to/file)?$`),
		working:    regexp.MustCompile(`^\s*[⠀-⣿]\s|\(esc to cancel`),
		statusRows: 4,
		footer:     3,
		fold:       regexp.MustCompile(`^\[Pasted Text: (\d+ (?:lines|chars))\]$`),
		folds:      linesOrChars,
	}},
	"copilot": {{
		program: "Copilot CLI 1.0.129",
		top:     regexp.MustCompile(`^─{20,}$`),
		bottom:  regexp.MustCompile(`^─{20,}$`),
		prompt:  regexp.MustCompile(`^❯(?: |$)`),
		empty:   regexp.MustCompile(`^$`),
		working: regexp.MustCompile(`(?i)\binterrupt\b|^\s*[○◎◉●]\s`),
		footer:  2,
		fold:    regexp.MustCompile(`^\[Paste #\d+ - (\d+ lines)\]$`),
		folds:   linesOrChars,
	}},
	GateOpenCode: {{
		program:  "OpenCode 1.19.6",
		bottom:   regexp.MustCompile(`^ *╹▀{10,}`),
		empty:    regexp.MustCompile(`^(?:Ask anything(?:…|\.\.\.) ".*"?)?$`),
		working:  regexp.MustCompile(`\besc (?:again to )?interrupt\b`),
		footer:   3,
		refused:  regexp.MustCompile(`\besc (?:exit )?shell\b`),
		question: regexp.MustCompile(`^ *┃ +△ Permission required`),
		fold:     regexp.MustCompile(`^\[Pasted ~(\d+ lines)\]$`),
		folds:    linesOrChars,
	}},
}

func boxShapes(tool string) []boxShape {
	if tool == "opencode2" {
		tool = GateOpenCode
	}
	return inputBoxes[tool]
}

// inputBox is a box found in a pane: the text in it, without frame and prompt,
// and what the rows around it say.
type inputBox struct {
	shape       boxShape
	top, bottom int // the border rows; top is the first row for a box without one
	text        []string
	below       []string
	working     bool
}

// findInputBox finds tool's box at the bottom of the pane.
func findInputBox(tool string, lines []string) (inputBox, bool) {
	for _, shape := range boxShapes(tool) {
		if box, ok := shape.find(lines); ok {
			return box, true
		}
	}
	return inputBox{}, false
}

// boxSearchRows is how many non-blank rows may follow the lower border: a list
// of commands or files opens below Gemini's box.
const boxSearchRows = 16

func (s boxShape) find(lines []string) (box inputBox, ok bool) {
	box.shape = s
	bottom := -1
	for i, below := len(lines)-1, 0; i >= 0 && below <= boxSearchRows; i-- {
		if s.bottom.MatchString(strings.TrimRight(lines[i], " ")) {
			bottom = i
			break
		}
		if strings.TrimSpace(lines[i]) != "" {
			below++
		}
	}
	if bottom < 1 {
		return box, false
	}
	box.bottom, box.below = bottom, nonBlank(lines[bottom+1:])
	if s.top == nil {
		ok = box.readSpine(lines)
	} else {
		ok = box.readFrame(lines)
	}
	if !ok {
		return box, false
	}
	near := nonBlank(lines[:box.top])
	if len(near) > s.statusRows {
		near = near[len(near)-s.statusRows:]
	}
	for _, row := range append(append([]string(nil), near...), box.below...) {
		box.working = box.working || s.working.MatchString(row)
	}
	return box, true
}

// readFrame reads a box between two border rows of the same width.
func (b *inputBox) readFrame(lines []string) bool {
	width := runewidth.StringWidth(strings.TrimRight(lines[b.bottom], " "))
	b.top = -1
	for i := b.bottom - 1; i >= 0; i-- {
		if row := strings.TrimRight(lines[i], " "); b.shape.top.MatchString(row) {
			if runewidth.StringWidth(row) == width {
				b.top = i
			}
			break
		}
	}
	if b.top < 0 || b.top+1 == b.bottom {
		return false
	}
	if over := b.shape.over; over != nil {
		ruled := false
		for _, row := range lines[max(0, b.top-3):b.top] {
			ruled = ruled || over.MatchString(strings.TrimRight(row, " "))
		}
		if !ruled {
			return false
		}
	}
	first := strings.TrimRight(lines[b.top+1], " \u00a0")
	prompt := b.shape.prompt.FindString(first)
	if prompt == "" {
		return false
	}
	b.text = append(b.text, strings.TrimPrefix(first, prompt))
	for _, row := range lines[b.top+2 : b.bottom] {
		if strings.TrimSpace(row) != "" && !startsIndented(row) {
			return false
		}
		b.text = append(b.text, row)
	}
	return true
}

// readSpine reads OpenCode's box: rows with a left side down to the lower
// border, the last of them naming the agent and the model. A sidebar can fill
// the pane to the right of the border, and a list of commands with a right
// side of its own can sit on the box.
func (b *inputBox) readSpine(lines []string) bool {
	border := strings.TrimRight(lines[b.bottom], " ")
	left := runewidth.StringWidth(border[:strings.Index(border, "╹")])
	right := left + 1
	for _, r := range border[strings.Index(border, "╹")+len("╹"):] {
		if r != '▀' {
			break
		}
		right++
	}
	var rows []string
	b.top = b.bottom
	for i := b.bottom - 1; i >= 0; i-- {
		row := cutColumns(lines[i], left, right+1)
		inner, ok := strings.CutPrefix(row, "┃")
		if !ok || strings.Contains(inner, "┃") {
			break
		}
		rows = append([]string{inner}, rows...)
		b.top = i
	}
	// blank, text, blank, "Build · model"
	n := len(rows)
	if n < 4 || strings.TrimSpace(rows[0]) != "" || strings.TrimSpace(rows[n-2]) != "" || !strings.Contains(rows[n-1], " · ") {
		return false
	}
	b.text = rows[1 : n-2]
	return true
}

// cutColumns is the part of row in the columns from..to-1.
func cutColumns(row string, from, to int) string {
	var out strings.Builder
	col := 0
	for _, r := range row {
		if col >= from && col < to {
			out.WriteRune(r)
		}
		col += runewidth.RuneWidth(r)
	}
	return out.String()
}

// holds is the box's text without spaces and line breaks.
func (b inputBox) holds() string { return squash(strings.Join(b.text, "\n")) }

func (b inputBox) isEmpty() bool {
	return b.shape.empty.MatchString(strings.TrimSpace(strings.Join(b.text, " ")))
}

// closed reports rows below the box that are no footer: a dialog, a mode that
// takes no message, or a list, unless the list belongs to our own text (a
// "/command" or an "@file").
func (b inputBox) closed(own *ownText) bool {
	for _, row := range b.below {
		if dialogFooter(row) && !b.shape.working.MatchString(row) || b.shape.refused != nil && b.shape.refused.MatchString(row) {
			return true
		}
	}
	if _, panel := panelInRows(b.below, make([]bool, len(b.below)), modeDelimited); panel {
		return true
	}
	completes := own != nil && (strings.HasPrefix(own.want, "/") || strings.Contains(own.want, "@"))
	return len(b.below) > b.shape.footer && !completes
}

// takes is the verdict for the next key: the program is at rest, and the box
// is empty or holds our own message and nothing else. start reports that it
// still shows only the start of our message.
func (b inputBox) takes(own *ownText) (ok, start bool) {
	if b.working || b.closed(own) {
		return false, false
	}
	if b.isEmpty() {
		return true, false
	}
	if own == nil || own.want == "" {
		return false, false
	}
	shown := b.holds()
	if shown == own.want {
		return true, false
	}
	if m := b.shape.fold.FindStringSubmatch(strings.TrimSpace(strings.Join(b.text, ""))); m != nil {
		for _, size := range b.shape.folds(own.text) {
			if m[1] == size {
				return true, false
			}
		}
		return false, false
	}
	// A box scrolled to its end shows the tail of a long message.
	if len(b.text) >= 3 && utf8.RuneCountInString(shown) >= minTypedBlock && strings.HasSuffix(own.want, shown) {
		return true, false
	}
	return false, strings.HasPrefix(own.want, shown)
}

// inputBoxRefusal words a refusal before the first key for a tool of the
// table: what is in the way, or which versions the table knows.
func inputBoxRefusal(tool string, lines []string) string {
	shapes := boxShapes(tool)
	if len(shapes) == 0 {
		return ""
	}
	name := shapes[0].program[:strings.LastIndex(shapes[0].program, " ")]
	box, ok := findInputBox(tool, lines)
	switch {
	case !ok && questionInBoxPlace(shapes, lines):
		return "a question is open in the session, nothing was typed"
	case !ok:
		return fmt.Sprintf("no ready input prompt before the paste: the pane shows no input box agent-deck knows for %s (it knows the one of %s; check yours with --version)", name, shapes[0].program)
	case box.working:
		return name + " is working, nothing was typed"
	case !box.isEmpty():
		return "text is waiting in the input box, send or clear it in the session first"
	}
	return ""
}

func questionInBoxPlace(shapes []boxShape, lines []string) bool {
	rows := nonBlank(lines)
	if len(rows) > boxSearchRows {
		rows = rows[len(rows)-boxSearchRows:]
	}
	for _, shape := range shapes {
		if shape.question != nil && slices.ContainsFunc(rows, shape.question.MatchString) {
			return true
		}
	}
	return false
}

// WorkingAtInput reports whether content (ANSI stripped) shows tool's input
// box next to a running turn.
func WorkingAtInput(tool, content string) bool {
	box, ok := findInputBox(tool, trimmedLines(content))
	return ok && box.working
}

// readyInputBox reports whether content shows an empty box of tool at rest;
// known is false when the table has no shape for this pane.
func readyInputBox(tool, content string) (ready, known bool) {
	box, ok := findInputBox(strings.ToLower(strings.TrimSpace(tool)), trimmedLines(tmux.StripANSI(content)))
	if !ok {
		return false, false
	}
	ready, _ = box.takes(nil)
	return ready, true
}
