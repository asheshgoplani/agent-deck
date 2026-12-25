package send

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/mattn/go-runewidth"
)

// ompBox is what Oh My Pi's input box shows, read by colour: what was typed,
// apart from the grey guess at the next message, which can stand alone in the
// box or finish the typed words.
type ompBox struct {
	typed    string // squashed
	unread   bool   // text in no colour of its own: not told apart
	turn     bool   // a turn runs
	overflow bool   // the text fills the window; its first rows are gone
	list     bool   // something is drawn under the text
	marked   string // the marked entry of a list of commands there
	rows     int    // rows of text in the window
	width    int
	height   int
}

// ompGuess is the colour of the guess in the default theme, in 256 and in true
// colours. In every theme it is the colour of the π in the status row.
var ompGuess = map[string]bool{"38;5;246": true, "38;2;141;148;163": true}

var (
	ompCard   = regexp.MustCompile(`^📄#\d+$`) // a long paste
	ompMarked = regexp.MustCompile(`^❯ \S+\s+(\S+)`)
)

type styledRune struct {
	r      rune
	colour string // the SGR parameters of its foreground, "" for the default
}

// styledLines is raw with the foreground colour of every rune.
func styledLines(raw string) [][]styledRune {
	var lines [][]styledRune
	var row []styledRune
	colour := ""
	runes := []rune(raw)
	for i := 0; i < len(runes); i++ {
		switch r := runes[i]; {
		case r == '\n':
			lines, row = append(lines, row), nil
		case r == '\x1b' && i+1 < len(runes) && runes[i+1] == '[':
			end := i + 2
			for end < len(runes) && (runes[end] < '@' || runes[end] > '~') {
				end++
			}
			if end < len(runes) && runes[end] == 'm' {
				colour = foreground(colour, string(runes[i+2:end]))
			}
			i = end
		case r != '\r':
			row = append(row, styledRune{r, colour})
		}
	}
	return append(lines, row)
}

// foreground is the foreground colour after the SGR parameters params.
func foreground(now, params string) string {
	p := strings.Split(params, ";")
	for i := 0; i < len(p); i++ {
		switch {
		case p[i] == "" || p[i] == "0" || p[i] == "39":
			now = ""
		case p[i] == "38" || p[i] == "48":
			n := 2
			if i+1 < len(p) && p[i+1] == "2" {
				n = 4
			}
			if i+n >= len(p) {
				return now
			}
			if p[i] == "38" {
				now = strings.Join(p[i:i+n+1], ";")
			}
			i += n
		case len(p[i]) == 2 && (p[i][0] == '3' || p[i][0] == '9'):
			now = p[i]
		}
	}
	return now
}

func plainRow(row []styledRune) string {
	var b strings.Builder
	for _, c := range row {
		b.WriteRune(c.r)
	}
	return b.String()
}

// readOmpBox finds the input box in raw; ok is false without one.
func readOmpBox(raw string) (box ompBox, ok bool) {
	styled := styledLines(strings.TrimRight(raw, "\n"))
	lines := make([]string, len(styled))
	for i, row := range styled {
		lines[i] = strings.TrimRight(plainRow(row), " ")
	}
	box.height = len(lines)
	top := ompEditorTop(lines)
	first := top + 1
	guess := ompGuess
	if top < 0 {
		// The text may have pushed the status row out of the window.
		if box.overflow = ompTextRow(styled[len(styled)-1], ""); !box.overflow {
			return box, false
		}
		for first = len(styled) - 1; first > 0 && ompTextRow(styled[first-1], styled[len(styled)-1][0].colour); first-- {
		}
	} else {
		box.width = runewidth.StringWidth(lines[top])
		if status := []rune(strings.TrimSpace(lines[top])); len(status) > 0 {
			box.turn = status[0] >= 0x2800 && status[0] <= 0x28ff
		}
		for _, c := range styled[top] {
			if c.r == 'π' {
				guess = map[string]bool{c.colour: true}
				break
			}
		}
	}
	frame, last := styled[first][0].colour, first
	for i := first + 1; i < len(styled); i++ {
		if ompTextRow(styled[i], frame) {
			last = i
		} else if lines[i] != "" {
			break
		}
	}
	var typed strings.Builder
	for i := first; i <= last && !(first == last && ompKeyHint(styled[first], box.width)); i++ {
		for n, c := range styled[i] {
			switch {
			case n < 3 || c.r == ' ' || c.colour == frame && frame != "" || guess[c.colour] && c.colour != "":
			case c.colour == "":
				box.unread = true
			default:
				typed.WriteRune(c.r)
			}
		}
	}
	box.typed, box.rows = squash(typed.String()), last-first+1
	for i := last + 1; i < len(lines); i++ {
		if lines[i] != "" {
			box.list = true
			if m := ompMarked.FindStringSubmatch(lines[i]); m != nil && box.marked == "" {
				box.marked = m[1]
			}
		}
	}
	return box, true
}

// ompKeyHint reports the row of an empty box with a key hint at its right end,
// such as "⇧⇥ to change thinking effort" or "←← to see 1 running agent": nothing
// where a text begins, then a key and words up to the edge, each in one colour,
// neither of them the colour of a text. Which key, and which colours, is up to the
// user. Spaces somebody typed have the colour of the text behind them.
func ompKeyHint(row []styledRune, width int) bool {
	key := 3
	for key < len(row) && row[key].r == ' ' {
		key++
	}
	if key < 5 || key == len(row) || row[key].colour == row[3].colour || runewidth.StringWidth(plainRow(row)) < width-1 {
		return false
	}
	words := key
	for words < len(row) && (row[words].r == ' ' || row[words].colour == row[key].colour) {
		words++
	}
	return words < len(row) && row[words-1].r == ' ' && row[words].colour != row[3].colour && !slices.ContainsFunc(row[words:], func(c styledRune) bool {
		return c.r != ' ' && c.colour != row[words].colour
	})
}

// ompTextRow reports a further row of the text: three spaces in the colour of
// the frame before it.
func ompTextRow(row []styledRune, frame string) bool {
	if len(row) < 4 {
		return false
	}
	for _, c := range row[:3] {
		if c.r != ' ' || c.colour == "" || frame != "" && c.colour != frame {
			return false
		}
	}
	return true
}

// fits reports that message leaves the row over the box in the window.
func (b ompBox) fits(message string) bool {
	rows := 0
	for _, line := range strings.Split(message, "\n") {
		rows += 1 + runewidth.StringWidth(line)/max(b.width-6, 1)
	}
	return rows+4 <= b.height
}

// scrolled reports a box that may show the last rows of its text only: it grows
// to about a third of the window.
func (b ompBox) scrolled() bool { return b.rows > 2 && 4*b.rows >= b.height }

// ompJudge is the verdict on Oh My Pi's box for the next batch: first types into
// a box that holds no text, a later one goes on, and the Enter needs our whole
// text in it and nothing else. why names a refusal. Whether a question stands
// over the box is judged by ompCovered.
func (g *GatedPane) ompJudge(raw string, stage gateStage) (ok, pending bool, why string) {
	box, found := readOmpBox(raw)
	first := stage == stageType && g.typed == 0
	switch {
	case !found:
		return false, false, ""
	case stage == stageBareEnter:
		return !box.overflow && !box.list, false, ""
	case box.unread:
		return false, false, "not sent: the colours in Oh My Pi's input box cannot be read"
	case first && (box.overflow || box.typed != ""):
		return false, false, "text is waiting in the input box, send or clear it in the session first"
	case first && box.list:
		return false, false, "not sent: a list is open in Oh My Pi"
	case first && box.turn && !box.fits(g.message):
		return false, false, "not sent: the message is too long for this window while Oh My Pi is working"
	case first:
		g.ompAtRest = !box.turn
		return true, false, ""
	case g.message == "":
		return false, false, ""
	}
	want := squash(g.message)
	if stage == stageType {
		return strings.Contains(want, box.typed) && (!box.overflow || g.ompAtRest), false, ""
	}
	whole := box.typed == want ||
		box.scrolled() && !box.overflow && box.typed != "" && strings.HasSuffix(want, box.typed) ||
		ompCard.MatchString(box.typed) && (strings.Contains(g.message, "\n") || len(g.message) > 1000) ||
		box.overflow && g.ompAtRest && box.typed != "" && strings.HasSuffix(want, box.typed)
	if !whole {
		if strings.HasPrefix(want, box.typed) || (box.overflow || box.scrolled()) && strings.Contains(want, box.typed) {
			return false, true, ""
		}
		return false, false, "not sent: the input box holds other text as well"
	}
	command := strings.HasPrefix(g.message, "/")
	if command && !box.list {
		// The list of commands may be drawn a moment after the text.
		if g.inBox.IsZero() {
			g.inBox = time.Now()
		}
		if time.Since(g.inBox) < commandListWait {
			return false, true, ""
		}
	}
	switch {
	case !box.list && command && !strings.ContainsAny(g.message, " \n"):
		return false, false, "not sent: Oh My Pi does not offer this command now"
	case !box.list || box.marked != "" && "/"+box.marked == strings.TrimSpace(g.message):
		return true, false, ""
	case command && box.marked != "":
		return false, false, "not sent: Oh My Pi would run /" + box.marked + " instead"
	}
	return false, false, "not sent: a list is open in Oh My Pi"
}

// ompStillHolds reports want, or as much of its end as the window shows, in the
// box of a screen without colours. The grey guess can stand behind it.
func ompStillHolds(lines []string, want string) bool {
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	first := ompEditorTop(lines) + 1
	if first == 0 {
		// The text fills the window; without one, the last rows are something else.
		for first = len(lines); first > 0 && strings.HasPrefix(lines[first-1], "   "); first-- {
		}
	}
	rows := 0
	var text strings.Builder
	for _, line := range lines[first:] {
		if strings.TrimSpace(line) == "" {
			break
		}
		rows++
		text.WriteString(strings.TrimPrefix(strings.TrimSpace(line), "╰─"))
	}
	held := squash(text.String())
	return held != "" && (strings.HasPrefix(held, want) || ompCard.MatchString(held) || rows > 2 && strings.HasSuffix(want, held))
}
