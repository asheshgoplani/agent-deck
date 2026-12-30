package send

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/mattn/go-runewidth"
)

// Crush 1.2.1's input box: the prompt row, rows that start with ":::", a blank
// row, and the program's last row, which names the mode.

// crushPrompt is the sign of each mode's prompt. "!" is also the prompt of
// Crush's shell mode, where the Enter runs the text as a command.
var crushPrompt = map[string]string{"NORMAL": ">", "PLAN": "⏸", "YOLO": "!"}

// crushShell is what an empty box shows in shell mode.
var crushShell = regexp.MustCompile(`^(?:Run a shell command|Run in a private terminal)`)

// crushChat is Crush's last row while its chat, not its box, takes the keys.
var crushChat = regexp.MustCompile(`^  ▼ \S+   (?:esc [^•]*• )?tab focus editor`)

// pastedFile is Crush's row for a long paste.
var pastedFile = regexp.MustCompile(`^≡  paste_\d+\.txt  ✕$`)

// attachesPaste: Crush makes a file of a paste of more than 10 lines or with a
// line of more than 1000 bytes.
func attachesPaste(text string) bool {
	rows := strings.Split(text, "\n")
	return len(rows) > 10 || slices.ContainsFunc(rows, func(row string) bool { return len(row) > 1000 })
}

// readRows reads a box without borders. A box that has scrolled shows no prompt
// row, and in a low pane its last row of text is hidden behind the program's
// last row. The row above the box is blank unless something is attached or a
// list is open there.
func (b *inputBox) readRows(lines []string) bool {
	if len(b.below) > 0 {
		return false
	}
	side := crushSideColumn(lines)
	i := b.bottom - 1
	if strings.TrimSpace(lines[i]) == "" {
		i--
	} else {
		b.clipped = true
	}
	for ; i >= 0; i-- {
		row := withoutSide(lines[i], side)
		mark := b.shape.rows.FindString(row)
		if mark == "" {
			break
		}
		b.text = append([]string{strings.TrimPrefix(row, mark)}, b.text...)
	}
	if len(b.text) == 0 {
		return false
	}
	b.top = i + 1
	if i >= 0 {
		first := withoutSide(lines[i], side)
		if prompt := b.shape.prompt.FindString(first); prompt != "" {
			if strings.TrimSpace(prompt) != crushPrompt[strings.Fields(lines[b.bottom])[1]] {
				return false // shell mode
			}
			b.top, b.prompted = i, true
			b.text = append([]string{strings.TrimPrefix(first, prompt)}, b.text...)
			i--
		}
	}
	if i >= 0 {
		b.attached = strings.TrimSpace(withoutSide(lines[i], side))
	}
	return b.prompted || len(b.text) >= scrolledRows && b.holds() != ""
}

// scrolledRows is the fewest rows a scrolled box is taken for one with. Crush
// scrolls from 15 rows on, fewer in a low pane.
const scrolledRows = 5

// holdsTyped is takes for a box we have typed into: it holds everything typed
// so far and nothing else. The beginning must have been seen: a box with its
// prompt row shows the whole text; one that has scrolled shows at least the
// last piece and the end of what was seen before it. The rest has no proof.
func (b inputBox) holdsTyped(own *ownText) (whole, coming bool) {
	if own.want == "" {
		return false, false
	}
	shown := b.holds()
	switch {
	case b.isEmpty():
		return false, true
	case b.clipped: // a row of the box is out of sight
		return false, strings.Contains(own.want, shown)
	case b.attached != "":
		file := b.prompted && b.blank() && pastedFile.MatchString(b.attached) && attachesPaste(own.text)
		return file, !file && strings.HasPrefix(own.want, shown) // a list of names that is about to close
	case b.prompted:
		return shown == own.want, strings.HasPrefix(own.want, shown)
	}
	return strings.HasSuffix(own.want, shown) && len(shown) > own.last && !own.hidesLoss(len(shown)),
		strings.Contains(own.want, shown)
}

// hidesLoss reports a text whose last rows do not prove that all of it is there.
func (own *ownText) hidesLoss(shown int) bool {
	from, seen := len(own.want)-shown, len(own.want)-own.last
	for lost := 1; lost <= min(own.last, from); lost++ {
		if own.want[from-lost:seen] == own.want[from:seen+lost] {
			return true
		}
	}
	return false
}

// crushPieces splits a text that may scroll Crush's box, so that each piece is
// seen in it before the next one is typed. A text that becomes a file stays whole.
func crushPieces(tool, text, screen string) []string {
	if tool != GateCrush {
		return []string{text}
	}
	plain := tmux.MessageText(text)
	if attachesPaste(plain) {
		return []string{text}
	}
	// Half the pane is less than the box is wide, also beside a side column.
	width := 30
	for _, row := range trimmedLines(tmux.StripANSI(screen)) {
		width = max(width, runewidth.StringWidth(row)/2)
	}
	var pieces []string
	for rest := plain; rest != ""; {
		rows, column, word, end := 1, 0, 0, len(rest)
		for i, r := range rest {
			if r == '\n' {
				rows, column = rows+1, 0
			} else if column += runewidth.RuneWidth(r); column > width {
				rows, column = rows+1, runewidth.RuneWidth(r)
			}
			if rows > pieceRows {
				end = i
				if word > 0 {
					end = word
				}
				break
			}
			if unicode.IsSpace(r) {
				word = i + utf8.RuneLen(r)
			}
		}
		pieces, rest = append(pieces, rest[:end]), rest[end:]
	}
	if len(pieces) < 2 {
		return []string{text}
	}
	return pieces
}

// pieceRows is how many rows of Crush's box one piece may fill: the box shows
// 15, 14 in a pane of 20 rows.
const pieceRows = 8

// crushSide is a heading in Crush's side column, with the rule after it.
var crushSide = regexp.MustCompile(`(?:Modified Files|LSPs|MCPs|Skills) ─{2,}$`)

// crushSideColumn is where Crush's side column starts, 0 without one. It can
// run down next to the input box.
func crushSideColumn(lines []string) int {
	for i := len(lines) - 1; i >= 0; i-- {
		row := strings.TrimRight(lines[i], " ")
		if at := crushSide.FindStringIndex(row); at != nil {
			return runewidth.StringWidth(row[:at[0]])
		}
	}
	return 0
}

// withoutSide is row without what the side column shows in it. Text that runs
// on into the column is the row's own and stays.
func withoutSide(row string, side int) string {
	if side > 2 && cutColumns(row, side-2, side) == "  " {
		row = cutColumns(row, 0, side)
	}
	return strings.TrimRight(row, " ")
}

// crushLook is how the prompt and the row below it are drawn; it must stay as it
// was in the empty box.
type crushLook struct{ prompt, dots string }

func crushLookAt(raw string, box inputBox) (look crushLook) {
	foreground, background := "", ""
	for i, line := range strings.Split(raw, "\n") {
		if i >= box.bottom {
			break
		}
		at := ""
		for line != "" {
			if rest, ok := strings.CutPrefix(line, "\x1b["); ok {
				stop := strings.IndexFunc(rest, func(r rune) bool { return r >= '@' && r <= '~' })
				if stop < 0 {
					break
				}
				if rest[stop] == 'm' {
					foreground = colourAfter(rest[:stop], foreground, 30)
					background = colourAfter(rest[:stop], background, 40)
				}
				line = rest[stop+1:]
				continue
			}
			r, size := utf8.DecodeRuneInString(line)
			if line = line[size:]; at == "" && r != ' ' {
				at = foreground + "/" + background
			}
		}
		switch {
		case i == box.top && box.prompted:
			look.prompt = at
		case i == box.bottom-2 || i == box.top+1:
			look.dots = at
		}
	}
	return look
}

// changed reports a prompt drawn in another way than when the box was empty.
func (l crushLook) changed(now crushLook) bool {
	return now.prompt != "" && l.prompt != now.prompt || l.dots != now.dots
}

// plain reports a prompt drawn without colours, as with NO_COLOR.
func (l crushLook) plain() bool { return l.prompt == "/" || l.dots == "/" }

const crushPlainRefusal = "not sent: Crush draws no colours here, so agent-deck cannot tell its shell mode from YOLO. Start Crush with colours (without NO_COLOR), or without --yolo"

const crushShellRefusal = "Crush is in shell mode, where the Enter runs the text as a command"

// MessageRefusal refuses a message that Crush would take for something else
// than a message, before the first key. A "/" typed into the empty box opens
// its command list, a "!" its shell mode; a "\" at the end makes the Enter a
// line break, and "exit" or "quit" alone opens a question. A corner of a rounded
// frame would be read as a dialog as soon as it stands in the box.
// Hermes keeps a "\" at the end in its box too, also with a space behind it.
// Codex rejects input beyond its character limit.
func MessageRefusal(tool, message string) error {
	if tool == GateCodex {
		return codexInputRefusal(message)
	}
	text := strings.TrimSpace(tmux.MessageText(message))
	if tool == "hermes" && strings.HasSuffix(text, `\`) {
		return errors.New(`not sent: Hermes makes a line break of a '\' at the end and does not send. Add another character after the backslash`)
	}
	if tool != GateCrush {
		return nil
	}
	switch {
	case strings.HasPrefix(text, "/"):
		return errors.New("not sent: Crush opens its command list on '/'. Put a word in front, or type the command in the session")
	case strings.HasPrefix(text, "!"):
		return errors.New("not sent: Crush runs a message that starts with '!' as a shell command. Put a word in front, or type the command in the session")
	case strings.HasSuffix(text, `\`):
		return errors.New(`not sent: Crush makes a line break of a '\' at the end and does not send. Add another character after the backslash`)
	case text == "exit" || text == "quit":
		return fmt.Errorf("not sent: Crush does not take %q alone as a message, it asks whether to quit. Write a longer message", text)
	case frameBorder.MatchString(text):
		return errors.New("not sent: agent-deck reads a rounded frame corner in Crush as a dialog. Send it without the corner, or paste it in the session")
	}
	return nil
}

// noCrushBox refuses a screen of Crush without its input box: a message is
// typed only where Crush takes one. dialog reports that something else may be
// open there. A blank pane is left to the gate, which reads it again while the
// program starts.
func noCrushBox(tool string, lines []string) (why string, dialog bool) {
	if tool != GateCrush || len(nonBlank(lines)) == 0 {
		return "", false
	}
	box, ok := findInputBox(tool, lines)
	if ok && !(box.prompted && crushShell.MatchString(strings.TrimSpace(box.text[0]))) {
		return "", false
	}
	if ok || !framedOverPane(strings.Join(lines, "\n")) && shellPrompted(lines) {
		return "not sent, " + crushShellRefusal, false
	}
	if !framedOverPane(strings.Join(lines, "\n")) && slices.ContainsFunc(lines[len(lines)-1:], crushChat.MatchString) {
		return "not sent, the chat has the focus in Crush, not its input box (press tab in the session first)", false
	}
	return fmt.Sprintf("not sent, a dialog is open (agent-deck sees no free input box; tested with %s, your version may differ)", inputBoxes[GateCrush][0].program), true
}

// shellPrompted reports the prompt "!" over a last row that names another mode
// than YOLO.
func shellPrompted(lines []string) bool {
	shape := inputBoxes[GateCrush][0]
	last := lines[len(lines)-1]
	if !shape.bottom.MatchString(last) || strings.Fields(last)[1] == "YOLO" {
		return false
	}
	for i := len(lines) - 3; i >= 0; i-- {
		if !shape.rows.MatchString(lines[i]) {
			return strings.HasPrefix(lines[i], "  !") && shape.prompt.MatchString(lines[i])
		}
	}
	return false
}

// cursorReader is a pane that can say where its cursor is (tmux.PinnedPane).
type cursorReader interface {
	Cursor() (column, row int, shown bool, err error)
}

// cursorAway reports a cursor that is hidden or in a row outside tool's input
// box: the box does not take the keys then. One more reason to refuse, never
// one to type.
func cursorAway(pane any, tool, raw string) bool {
	if adapted, ok := pane.(rawTransport); ok {
		pane = adapted.raw
	}
	reader, ok := pane.(cursorReader)
	if !ok {
		return false
	}
	_, row, shown, err := reader.Cursor()
	if err != nil {
		return false
	}
	box, ok := findInputBox(tool, trimmedLines(tmux.StripANSI(raw)))
	last := box.bottom - 1
	if box.clipped {
		last = box.bottom
	}
	return ok && (!shown || row < box.top || row > last)
}
