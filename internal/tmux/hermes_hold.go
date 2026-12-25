package tmux

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mattn/go-runewidth"
)

// hermesStateIcons stand before Hermes' prompt while something other than a
// message has the input. At rest the row starts with the prompt itself.
var hermesStateIcons = map[string]string{
	"☤": HermesTurn,
	"⚠": "it is waiting for you", "?": "a question is open", "✎": "a question is open",
	"🔐": "it is waiting for you", "🔑": "a question is open", "⚙": "a question is open",
	"●": "it is busy", "◉": "it is busy",
}

// hermesSigns are the prompts of Hermes' built-in themes.
const hermesSigns = "❯⚔Ψ◉✦"

// HermesNoInputRow is HermesHold's answer for a screen without the input box,
// as for a moment after the window's width changed.
const HermesNoInputRow = "its input row is not on the screen"

// HermesTurn is HermesHold's answer during a turn.
const HermesTurn = "a turn is running"

// hermesMayAsk is HermesHold's answer for a row where a question has its hint,
// over a long text that hides the question's icon. Hermes prints such rows after
// a turn as well.
const hermesMayAsk = "it may be waiting for you"

// HermesAsks reports whether why, an answer of HermesHold, is a question by its
// own sign.
func HermesAsks(why string) bool {
	return why == "it is waiting for you" || why == "a question is open"
}

// HermesBoxSure reports a screen that shows Hermes' input box from its first row
// on, with the prompt or the state before it. While Hermes draws its screen anew
// a line of the conversation can stand where the box was.
func HermesBoxSure(content string) bool {
	box, ok := findHermesBox(content)
	return ok && hermesPromptRow(box.rows[0])
}

// HermesNoState is why a text in the input box gets no Enter while the box is
// known by a line alone.
const HermesNoState = "its status row is off and the text hides its prompt"

// HermesStatusOff reports an input box, known by its prompt, without the status
// row over it. columns is its width and prompt what stands in its first row up to
// the sign. A line of the conversation can look like the status row, so only the
// row right over the lowest edge with a prompt under it counts.
func HermesStatusOff(content string) (prompt string, columns int, off bool) {
	lines := strings.Split(strings.TrimRight(content, " \t\r\n"), "\n")
	for _, i := range hermesEdges(lines) {
		if i+1 >= len(lines) {
			continue
		}
		text, ok := HermesPromptText(lines[i+1])
		if !ok {
			continue
		}
		over := ""
		if i > 0 {
			over = strings.TrimSpace(lines[i-1])
		}
		if strings.Contains(over, "☤ ") && !strings.HasPrefix(over, "╭") {
			return "", 0, false
		}
		return strings.TrimSuffix(lines[i+1], text), utf8.RuneCountInString(strings.TrimSpace(lines[i])), true
	}
	return "", 0, false
}

// HermesRowGone reports an input box without a status row over any line that can
// be its edge.
func HermesRowGone(content string) bool {
	box, ok := findHermesBox(content)
	return ok && box.status == ""
}

var (
	// "▶ 1" in the status row: a /bg task, which can open a question at any
	// time. Processes, "⚙ 1", such as a dev server, and sub-agents, "⛓ 1", ask
	// nothing of their own.
	hermesTasks = regexp.MustCompile(`(?:^|[│·] )\s*▶\x{fe0f}? \d+`)
	// The turn's clock runs ("⏱ 4s"); at rest it is "⏲".
	hermesTurnClock = regexp.MustCompile(`⏱\x{fe0f}? \d`)
)

// HermesHold says why Hermes is not ready for a message now, "" when it is at
// rest: no turn and no /bg task is running and the input box is free.
// content must be ANSI-stripped.
func HermesHold(content string) string {
	box, ok := findHermesBox(content)
	if !ok {
		return HermesNoInputRow
	}
	switch why := box.state(); {
	case box.menuAbove():
		return "it is waiting for you"
	case why != "":
		return why
	case hermesTurnClock.MatchString(box.status):
		return HermesTurn
	case hermesTasks.MatchString(box.status):
		return "a background task is running"
	case slices.ContainsFunc(box.above, func(row string) bool { return strings.HasPrefix(row, "╭─ 📌 ") }):
		return "its list of parked drafts is open" // which takes the Enter
	}
	return ""
}

// state is what the icon before the prompt says. Below 64 columns the icon
// stands alone. In a wider window a row without a prompt is one of a long text,
// which hides the icon of a question that opened after it; the question's hint
// is there all the same.
func (b hermesBox) state() string {
	_, prompt := HermesPromptText(b.rows[0])
	words := strings.Fields(b.rows[0])
	first := ""
	if len(words) > 0 {
		first = strings.TrimSuffix(words[0], "\ufe0f")
	}
	alone := b.width < 64
	if !prompt && b.hintAbove() && !(alone && HermesAsks(hermesStateIcons[first])) {
		return hermesMayAsk
	}
	if len(words) == 0 {
		return ""
	}
	switch {
	case first == "●" && !prompt && b.status == "":
		return HermesNoInputRow // a message of the conversation
	case !prompt && !alone:
		return ""
	case first == "◉" && (len(words) == 1 && !alone || len(words) > 1 && !isHermesSign(words[1])):
		return "" // the prompt of a theme
	}
	if r := []rune(first); len(r) == 1 && r[0] >= 0x2800 && r[0] <= 0x28ff {
		return "a command is running"
	}
	return hermesStateIcons[first]
}

func isHermesSign(word string) bool {
	return utf8.RuneCountInString(word) == 1 && strings.Contains(hermesSigns, word)
}

// HermesPromptText returns what stands behind the prompt in a row of Hermes'
// input box. A state, a level bar or a profile's name can stand before it.
func HermesPromptText(row string) (text string, ok bool) {
	for range 3 {
		row = strings.TrimLeftFunc(row, unicode.IsSpace)
		end := strings.IndexFunc(row, unicode.IsSpace)
		if end < 0 {
			end = len(row)
		}
		if isHermesSign(row[:end]) {
			return row[end:], true
		}
		row = row[end:]
	}
	return "", false
}

// HermesInputRows returns the rows of Hermes' input box, and under is whether
// a rule closes it: without one, a menu may follow in the same rows. Below 64
// columns Hermes draws none. The text itself can hold such lines, so the last
// one is the box's.
func HermesInputRows(content string) (rows []string, under bool) {
	box, _ := findHermesBox(content)
	for i := len(box.rows) - 1; i >= 0 && box.width >= 64; i-- {
		if isPiComposerRule(box.rows[i]) {
			return box.rows[:i], true
		}
	}
	return box.rows, false
}

type hermesBox struct {
	status string   // the status row, "" when it is switched off
	above  []string // the rows over the box's upper edge
	rows   []string // from the first row of the box to the end
	width  int      // of the upper edge
}

// findHermesBox finds the input box by its upper edge: the one under the status
// row, else the lowest one with a prompt under it. A long text has scrolled the
// prompt away; then it is the edge above the lower one.
func findHermesBox(content string) (hermesBox, bool) {
	lines := strings.Split(strings.TrimRight(content, " \t\r\n"), "\n")
	last := len(lines) - 1
	edges := slices.DeleteFunc(hermesEdges(lines), func(i int) bool { return i == last || last-i > 32 })
	box := func(i int) (hermesBox, bool) {
		return hermesBox{above: lines[:i], rows: lines[i+1:], width: utf8.RuneCountInString(strings.TrimSpace(lines[i]))}, true
	}
	for _, i := range edges {
		if i > 0 && strings.Contains(lines[i-1], "☤ ") {
			b, _ := box(i)
			b.status, b.above = lines[i-1], lines[:i-1]
			return b, true
		}
	}
	for _, i := range edges {
		if hermesPromptRow(lines[i+1]) {
			return box(i)
		}
	}
	if len(edges) == 0 {
		return hermesBox{}, false
	}
	return box(edges[0])
}

// hermesPromptRow reports a row that starts like the box: a prompt, or below 64
// columns a state alone. "●" alone stands before a message as well.
func hermesPromptRow(row string) bool {
	if _, ok := HermesPromptText(row); ok {
		return true
	}
	words := strings.Fields(row)
	if len(words) == 0 {
		return false
	}
	first := strings.TrimSuffix(words[0], "\ufe0f")
	return first != "●" && hermesStateIcons[first] != ""
}

// hermesEdges are the lines that can be the edge of the box, from the lowest on.
// Its edges go over the whole width of the window: a line that is shorter or begins
// further in, as under the head of a table, is text.
func hermesEdges(lines []string) (edges []int) {
	width := 0
	for i := len(lines) - 1; i >= 0; i-- {
		n := utf8.RuneCountInString(strings.TrimSpace(lines[i]))
		if !isPiComposerRule(lines[i]) || strings.HasPrefix(lines[i], " ") || n < width {
			continue
		}
		if n > width {
			width, edges = n, nil
		}
		edges = append(edges, i)
	}
	return edges
}

// HermesHint reports a row where a question has its hint, over any line on the
// screen that can be the upper edge of the box, or the status row above it: a line
// of our own long text can look like that edge.
func HermesHint(content string) bool {
	box, _ := findHermesBox(content)
	lines := strings.Split(strings.TrimRight(content, " \t\r\n"), "\n")
	for _, i := range hermesEdges(lines) {
		if i >= len(lines)-len(box.rows) {
			continue // under the last row of the text
		}
		if i > 0 && strings.Contains(lines[i-1], "☤ ") {
			i--
		}
		if (hermesBox{above: lines[:i]}).hintAbove() {
			return true
		}
	}
	return false
}

// hintAbove reports the row right over the box and its status row that tells
// the keys of an open question, in the user's language, two columns in.
func (b hermesBox) hintAbove() bool {
	if len(b.above) == 0 {
		return false
	}
	row := b.above[len(b.above)-1]
	return strings.HasPrefix(row, "  ") && strings.TrimSpace(row) != ""
}

// menuAbove reports Hermes' model picker or command palette, a frame over the
// box that takes the Enter. It is there only while the status row is not. Its
// rows have both sides at the frame's columns, and its lower edge is cut off when
// it is too tall; an answer has no sides, but always a lower edge, and a table in
// it has columns of its own.
func (b hermesBox) menuAbove() bool {
	at := len(b.above) - 1
	for at >= 0 && strings.TrimSpace(b.above[at]) == "" {
		at--
	}
	if b.status != "" || at < 1 {
		return false
	}
	bottom, rows := b.above[at], 0
	if framed(bottom, "╰", "╯") {
		at--
	}
	for ; at >= 0 && framed(b.above[at], "│", "│") && sameSides(b.above[at], bottom); at-- {
		if strings.Count(b.above[at], "│") > 2 {
			return false
		}
		rows++
	}
	return rows > 0 && (at < 0 || framed(b.above[at], "╭", "╮"))
}

func framed(row, left, right string) bool {
	row = strings.TrimSpace(row)
	return strings.HasPrefix(row, left) && strings.HasSuffix(row, right)
}

func sameSides(a, b string) bool {
	indent := func(s string) int { return len(s) - len(strings.TrimLeft(s, " ")) }
	return indent(a) == indent(b) && runewidth.StringWidth(strings.TrimSpace(a)) == runewidth.StringWidth(strings.TrimSpace(b))
}
