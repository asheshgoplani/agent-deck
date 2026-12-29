package send

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"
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
	// rows is what every further row of a box without borders starts with; its
	// bottom is the program's last row, which names the box's mode.
	rows *regexp.Regexp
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
	// dialog reports a dialog drawn over the pane while the box stays in view:
	// the box takes no key then. screen is the capture, with or without colours.
	dialog func(screen string) bool
	// fold is the row a long paste becomes, and folds what it can say of text.
	fold  *regexp.Regexp
	folds func(text string) []string
	// otherNames are the other names of commands, as the program itself has
	// them; its list shows the main name.
	otherNames map[string]string
	// hints are what the program shows after a command that can take a word:
	// "/fork [worktree|<name>]". Any other text there is a person's.
	hints map[string]string
}

func messageLines(text string) int {
	return strings.Count(strings.TrimSuffix(text, "\n"), "\n") + 1
}

// linesOrChars: a line break at the end counts as a line in some programs, and
// a character is a UTF-16 unit, as in JavaScript.
func linesOrChars(text string) []string {
	return []string{
		fmt.Sprintf("%d lines", messageLines(text)),
		fmt.Sprintf("%d lines", strings.Count(text, "\n")+1),
		fmt.Sprintf("%d chars", len(utf16.Encode([]rune(text)))),
	}
}

// openCodeFolds: a paste of one or two lines is folded only when it is long, so
// "[Pasted ~1 lines]" is never a short message of ours.
func openCodeFolds(text string) []string {
	const foldedFrom = 100 // seen from 150 characters on
	if messageLines(text) < 3 && utf8.RuneCountInString(text) < foldedFrom {
		return nil
	}
	return linesOrChars(text)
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
		otherNames: map[string]string{
			"new": "clear", "summarize": "compress", "compact": "compress", "dir": "directory", "exit": "quit",
			"load": "resume", "usage": "stats", "bg": "tasks", "background": "tasks",
		},
		fold:  regexp.MustCompile(`^\[Pasted Text: (\d+ (?:lines|chars))\]$`),
		folds: linesOrChars,
	}},
	"copilot": {{
		program: "Copilot CLI 1.0.129",
		top:     regexp.MustCompile(`^─{20,}$`),
		bottom:  regexp.MustCompile(`^─{20,}$`),
		prompt:  regexp.MustCompile(`^❯(?: |$)`),
		empty:   regexp.MustCompile(`^$`),
		working: regexp.MustCompile(`(?i)\binterrupt\b|^\s*[○◎◉●]\s`),
		footer:  2,
		refused: regexp.MustCompile(`\btext editor\b.*\braw transcript\b`), // after ctrl+x the next key is a command
		fold:    regexp.MustCompile(`^\[Paste #\d+ - (\d+ lines)\]$`),
		folds:   linesOrChars,
		hints:   copilotHints,
	}},
	GateOpenCode: {{
		program:  "OpenCode 1.19.6",
		bottom:   regexp.MustCompile(`^ *╹▀{10,}`),
		empty:    regexp.MustCompile(`^(?:Ask anything(?:…|\.\.\.) ".*"?)?$`),
		working:  regexp.MustCompile(`\besc (?:again to )?interrupt\b`),
		footer:   3,
		refused:  regexp.MustCompile(`\besc (?:exit )?shell\b`),
		question: regexp.MustCompile(`^ *┃ +△ Permission required`),
		dialog:   openCodeDialog,
		otherNames: map[string]string{
			"clear": "new", "quit": "exit", "q": "exit", "summarize": "compact", "mo": "models", "orgs": "org",
			"switch-org": "org", "resume": "sessions", "continue": "sessions",
			"toggle-thinking": "thinking", "toggle-timestamps": "timestamps",
		},
		fold:  regexp.MustCompile(`^\[Pasted ~(\d+ lines)\]$`),
		folds: openCodeFolds,
	}},
	GateCrush: {{
		program: "Crush 1.2.1",
		bottom:  regexp.MustCompile(`^  ▼ (?:NORMAL|PLAN|YOLO)   (?:esc (?:cancel|clear queue)|tab (?:focus chat|change focus))(?: |$)`),
		prompt:  regexp.MustCompile(`^(?:   >|  [!⏸] ?)(?: |$)`),
		rows:    regexp.MustCompile(`^ :::(?: |$)`),
		empty:   regexp.MustCompile(`^(?:Ready!|Ready\?|Ready\.\.\.|Ready for instructions|Go crazy|Let's plan)$`),
		working: regexp.MustCompile(`^  ▼ \S+   esc `),
		dialog:  framedOverPane,
	}},
}

func boxShapes(tool string) []boxShape {
	if tool == "opencode2" {
		tool = GateOpenCode
	}
	return inputBoxes[tool]
}

// dialogOver reports a dialog over tool's pane in a capture, colours included.
func dialogOver(tool, raw string) bool {
	shapes := boxShapes(tool)
	return len(shapes) > 0 && shapes[0].dialog != nil && shapes[0].dialog(raw)
}

// inputBox is a box found in a pane: the text in it, without frame and prompt,
// and what the rows around it say.
type inputBox struct {
	shape       boxShape
	top, bottom int // the border rows; top is the first row for a box without one
	text        []string
	above       []string // rows above the box that start far right of its side
	below       []string
	list        []string // the rows of a list that sits on the box
	attached    string   // the row that names the attachments
	prompted    bool     // the prompt row is on the screen: nothing has scrolled away
	clipped     bool     // the last row of the text is hidden
	working     bool
	lines       []string // the whole pane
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

// overlayIndent tells a panel drawn over the pane from the conversation, which
// starts at the left side: a numbered list in a reply is no menu.
const overlayIndent = 8

func (s boxShape) dialogIn(lines []string) bool {
	return s.dialog != nil && s.dialog(strings.Join(lines, "\n"))
}

func (s boxShape) find(lines []string) (box inputBox, ok bool) {
	box.shape, box.lines = s, lines
	if s.dialogIn(lines) {
		return box, false
	}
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
	switch {
	case s.rows != nil:
		ok = box.readRows(lines)
		box.working = s.working.MatchString(lines[bottom])
		return box, ok
	case s.top == nil:
		ok = box.readSpine(lines)
	default:
		ok = box.readFrame(lines)
	}
	if !ok {
		return box, false
	}
	border := lines[bottom]
	side := len(border) - len(strings.TrimLeft(border, " "))
	for _, row := range lines[:box.top] {
		if len(row)-len(strings.TrimLeft(row, " ")) >= side+overlayIndent {
			box.above = append(box.above, row)
		}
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
		if entry, _, listed := strings.Cut(inner, "┃"); ok && listed {
			b.list = append([]string{entry}, b.list...)
			continue
		}
		if !ok || len(b.list) > 0 {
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

// isEmpty: Crush shows a placeholder in an empty box, so one with nothing in it
// holds blanks or line breaks.
func (b inputBox) isEmpty() bool {
	return b.attached == "" && b.blank()
}

// blank reports a box without text in it, whatever is attached.
func (b inputBox) blank() bool {
	return b.shape.empty.MatchString(strings.Join(strings.Fields(strings.Join(b.text, " ")), " ")) // a narrow window wraps the hint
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
	if _, panel := panelInRows(b.above, make([]bool, len(b.above)), modeDelimited); panel {
		return true
	}
	return len(b.below) > b.shape.footer && !own.listed(b.below)
}

// lineBreakTools make a new line of a "\" at the end and the Enter, and send the
// message when a space follows the "\".
var lineBreakTools = map[string]bool{GateClaude: true, GateGemini: true, GateAntigravity: true, "copilot": true, "pi": true, "kimi": true}

// closeNameList adds a space to a message that ends in an "@file" or a "#12".
// These programs open a list of names for such a word, and the Enter picks an
// entry instead of sending the message; the space closes the list. A command
// of one word gets it too where the program then runs that command and no
// other; OpenCode would send "/status " to the model, and Gemini lists what
// can follow it.
// A "\" at the end gets the space for lineBreakTools, or the Enter makes a new
// line of it; Claude's only while claudeBoxShown.
func closeNameList(tool, message string) string {
	if lineBreakTools[tool] && strings.HasSuffix(message, `\`) {
		return message + " "
	}
	if tool != GateAntigravity && len(boxShapes(tool)) == 0 {
		return message
	}
	words := strings.Fields(message)
	if len(words) == 0 || !strings.HasSuffix(message, words[len(words)-1]) {
		return message
	}
	last := words[len(words)-1]
	command := loneCommand(message) != "" && (tool == GateAntigravity || tool == "copilot")
	if command || strings.Contains(last, "@") || strings.HasPrefix(last, "#") {
		return message + " "
	}
	return message
}

// claudeBoxShown reports a capture (ANSI intact) with Claude's input box in it and
// no other input line below.
func claudeBoxShown(raw string) bool {
	_, below := shellPromptRow(raw)
	return !below && ComposerFramed(tmux.StripANSI(raw))
}

// loneCommand is the "/command" a message consists of, "" for any other text.
func loneCommand(message string) string {
	name, ok := strings.CutPrefix(strings.TrimSpace(message), "/")
	if !ok || name == "" || strings.ContainsFunc(name, unicode.IsSpace) || strings.Contains(name, "/") {
		return ""
	}
	return "/" + name
}

// copilotEntry is a row of Copilot's command list, which opens above its box
// with blank rows under a short one and a scroll bar beside a long one.
var copilotEntry = regexp.MustCompile(`^[ ┃] (❯|  )? ?/(\S+(?: \S+)*?)(?:  |$)`)

// chosenEntry is the command that the Enter takes from the open list, without
// its slash; "" when no list is open.
func (b inputBox) chosenEntry(own *ownText) string {
	first := func(rows []string) string {
		if len(rows) == 0 || len(strings.Fields(rows[0])) == 0 {
			return ""
		}
		return strings.TrimPrefix(strings.Fields(rows[0])[0], "/")
	}
	switch {
	case b.shape.over != nil: // Gemini lists below its box, over the footer
		if len(b.below) == 0 || squash(b.below[0]) == own.footer {
			return ""
		}
		return first(b.below)
	case b.shape.hints != nil: // Copilot
		entry := ""
		for i := b.top - 1; i >= 0; i-- {
			if strings.TrimSpace(b.lines[i]) == "" && i > b.top-12 {
				continue
			}
			m := copilotEntry.FindStringSubmatch(b.lines[i])
			if m == nil {
				break
			}
			if entry = m[2]; m[1] == "❯" {
				break
			}
		}
		return entry
	}
	if len(b.list) > 0 && !strings.HasPrefix(strings.TrimSpace(b.list[0]), "/") {
		return noEntry // OpenCode: "No matching items"
	}
	return first(b.list)
}

// noEntry stands for a list that is open and offers no command.
const noEntry = "-"

// offersAnother is the command the Enter would run or fill in instead of ours,
// "" when there is none. A program may list a command under its main name.
func (b inputBox) offersAnother(own *ownText) string {
	if own == nil {
		return ""
	}
	words := strings.Fields(own.text)
	if len(words) == 0 || strings.Contains(own.text, "\n") || loneCommand(words[0]) == "" {
		return ""
	}
	entry := b.chosenEntry(own)
	if entry == noEntry {
		return noEntry
	}
	name := strings.TrimPrefix(words[0], "/")
	if b.shape.over != nil {
		name = strings.TrimPrefix(words[len(words)-1], "/") // it lists the last word
	}
	if entry == "" || entry == name || "/"+entry == strings.TrimSpace(own.text) || len(words) == 1 && b.shape.otherNames[name] == entry {
		return ""
	}
	return "/" + entry
}

// unlisted reports that the program shows no list for a message that is a
// "/command" alone. With words behind the command it shows none.
func (b inputBox) unlisted(own *ownText) bool {
	return own != nil && loneCommand(own.text) != "" && b.chosenEntry(own) == ""
}

// listed reports rows as the program's list for the "/command" or the "@file"
// our message ends in: one of them names it.
func (own *ownText) listed(rows []string) bool {
	if own == nil {
		return false
	}
	words := strings.Fields(own.text)
	if len(words) == 0 {
		return false
	}
	word := words[len(words)-1]
	if strings.HasPrefix(words[0], "/") && !strings.Contains(own.text, "\n") {
		word = words[0]
	} else if !strings.HasPrefix(word, "@") {
		return false
	}
	word = word[max(strings.LastIndex(word, "/"), strings.LastIndex(word, "@"))+1:]
	return word != "" && slices.ContainsFunc(rows, func(row string) bool { return strings.Contains(row, word) })
}

// takes is the verdict for the next key: the program is at rest, and the box
// is empty or holds our own message and nothing else. start reports that it
// still shows only the start of our message.
func (b inputBox) takes(own *ownText) (ok, start bool) {
	if b.working || b.closed(own) {
		return false, false
	}
	if b.shape.rows != nil && own != nil {
		return b.holdsTyped(own)
	}
	if b.isEmpty() {
		return true, false
	}
	if own == nil || own.want == "" {
		return false, false
	}
	shown := b.holds()
	command := loneCommand(own.text)
	if hint := b.shape.hints[command]; hint != "" && shown == squash(command+hint) {
		shown = command
	}
	if shown == own.want {
		return b.offersAnother(own) == "", false
	}
	var m []string
	if b.shape.fold != nil {
		m = b.shape.fold.FindStringSubmatch(strings.TrimSpace(strings.Join(b.text, "")))
	}
	if m != nil {
		for _, size := range b.shape.folds(own.text) {
			if m[1] == size {
				return true, false
			}
		}
		return false, false
	}
	// A box scrolled to its end shows the tail of a long message.
	long := len(b.text) >= 3 && utf8.RuneCountInString(shown) >= minTypedBlock
	if long && strings.HasSuffix(own.want, shown) {
		return true, false
	}
	// While a long text is still coming in, a scrolled box shows a piece from
	// its middle.
	return false, strings.HasPrefix(own.want, shown) || long && strings.Contains(own.want, shown) ||
		command != "" && strings.HasPrefix(shown, own.want) // completed for a moment, until our space is there
}

// boxHoldsOwn reports tool's input box holding our whole message, for the
// tools whose box is read that closely.
func boxHoldsOwn(tool string, lines []string, own *ownText) bool {
	if own == nil || own.want == "" {
		return false
	}
	if tool == GateAntigravity {
		whole, _ := antigravityDraftFooter(lines, own)
		return whole
	}
	box, ok := findInputBox(tool, lines)
	if !ok || box.isEmpty() {
		return false
	}
	whole, _ := box.takes(own)
	return whole
}

// kimiDraft is the text in the frame at the bottom of a Kimi Code 2.11.0 pane.
type kimiDraft struct {
	held     string // squashed, without the prompt
	rows     int    // rows with text
	prompt   bool   // the first row begins with the prompt, as in no other frame
	scrolled bool   // the frame says "↑ 2 more": only the last rows of the text show
}

var kimiMore = regexp.MustCompile(`↑ \d+ more`)

func kimiBox(lines []string) (d kimiDraft, ok bool) {
	inside := false
	for i := len(lines) - 1; i >= 0; i-- {
		row := strings.TrimSpace(lines[i])
		switch {
		case strings.HasPrefix(row, "╰─"):
			inside = true
		case strings.HasPrefix(row, "╭─"):
			// The prompt stands on the first row that shows; a row may begin with a
			// ">" of the text.
			d.held, d.prompt = strings.CutPrefix(d.held, ">")
			d.scrolled = kimiMore.MatchString(row)
			return d, true
		case inside:
			if text := squash(strings.Trim(row, "│")); text != "" {
				d.held = text + d.held
				d.rows++
			}
		}
	}
	return kimiDraft{}, false
}

// endsOf reports a box that has scrolled and shows the last rows of want.
func (d kimiDraft) endsOf(want string) bool {
	return d.scrolled && d.rows >= 4 && strings.HasSuffix(want, d.held)
}

// kimiTextOf reports Kimi's input box with nothing but a piece of message in it.
func kimiTextOf(lines []string, message string) bool {
	box, _ := kimiBox(lines)
	return (box.prompt || box.scrolled) && box.held != "" && strings.Contains(squash(message), box.held) && kimiBoxLast(lines)
}

// kimiTextWaiting reports a frame with text before we type. sure says that it is the
// input box, not a frame further up on a screen without one.
func kimiTextWaiting(lines []string) (waiting, sure bool) {
	box, _ := kimiBox(lines)
	waiting = box.held != "" || box.scrolled
	return waiting, waiting && box.prompt && kimiBoxLast(lines)
}

// kimiTextInBox reports a text that is in the input box for certain.
func kimiTextInBox(lines []string) bool {
	_, sure := kimiTextWaiting(lines)
	return sure
}

// ownBoxHolds reports a message in the program's own input box; sure says that the
// box is on the screen and decides. Kimi writes a message it has taken as "❯ text"
// into the conversation, which HasUnsentComposerPrompt reads as Claude's input line.
func ownBoxHolds(tool, content, message string) (held, sure bool) {
	if !strings.EqualFold(tool, "kimi") {
		return false, false
	}
	lines := trimmedLines(content)
	box, _ := kimiBox(lines)
	if !box.prompt && !box.scrolled || !kimiBoxLast(lines) {
		return false, false
	}
	return BoxStillHolds(tool, content, message), true
}

// UnsentInBox is HasUnsentComposerPrompt for a known tool.
func UnsentInBox(tool, content, message string) bool {
	if held, sure := ownBoxHolds(tool, content, message); sure {
		return held
	}
	return HasUnsentComposerPrompt(content, message)
}

var (
	// kimiSpinner is the row of a running turn; the connection of an MCP server has one too.
	kimiSpinner = regexp.MustCompile(`^\s*(?:[🌑🌒🌓🌔🌕🌖🌗🌘]|[⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏])(?:\s|$)`)
	kimiWorked  = regexp.MustCompile(`^ {1,2}Worked for .* · done `)
	kimiHookRow = regexp.MustCompile(`^\s*(?:● )?[A-Z][A-Za-z]+ hook$`)
	kimiMessage = regexp.MustCompile(`^ ?❯ `)
)

// kimiHold is HoldTurn while Kimi Code 2.11.0 works, "" otherwise. Above its input box
// stands a spinner for the whole turn, and "Worked for 3s · done 3:08 AM" after it. Only
// the result of a hook that ran for a message shows without a spinner for a while.
func kimiHold(content string) string {
	lines := trimmedLines(content)
	hook, asked := false, false
	for i := len(lines) - 1; i >= 0; i-- {
		switch row := strings.TrimRight(lines[i], " "); {
		case kimiWorked.MatchString(row):
			return ""
		case kimiSpinner.MatchString(row) && !strings.Contains(row, "MCP server "):
			return HoldTurn
		case kimiHookRow.MatchString(row):
			hook = !asked
		case strings.TrimSpace(row) == "Interrupted by user" || strings.HasPrefix(strings.TrimSpace(row), "Error: "):
			return ""
		case kimiMessage.MatchString(row):
			if hook {
				return HoldTurn
			}
			asked = true // messages that wait for the turn stand below its spinner
		}
	}
	return ""
}

// kimiBoxLast reports that nothing but Kimi's two footer rows stands below its box.
func kimiBoxLast(lines []string) bool {
	below := 0
	for i := len(lines) - 1; i >= 0 && below <= 2; i-- {
		switch row := strings.TrimSpace(lines[i]); {
		case strings.HasPrefix(row, "╰─"):
			return true
		case row != "":
			below++
		}
	}
	return false
}

// BoxStillHolds is the one answer to "does the message still stand in the box", for
// every way of sending. It reports, for a tool of the table, Antigravity, Pi and Kimi Code, an
// input box at rest that holds message in a screen without colours: the Enter has not sent it. A
// dialog that opened over the pane and took the Enter does not hide the box.
// A program that makes a new line of a "\" at the end no longer shows that "\".
func BoxStillHolds(tool, content, message string) bool {
	text, cut := strings.CutSuffix(strings.TrimSpace(message), `\`)
	return boxHoldsText(tool, content, message) || cut && boxHoldsText(tool, content, text)
}

// showsText reports a box with want, or with a piece of it, among other text.
func showsText(held, want string) bool {
	return held == want || utf8.RuneCountInString(want) >= minTypedBlock && strings.Contains(held, want) ||
		utf8.RuneCountInString(held) >= minTypedBlock && strings.Contains(want, held)
}

func boxHoldsText(tool, content, message string) bool {
	own := &ownText{want: squash(message), text: message}
	if own.want == "" {
		return false
	}
	if strings.EqualFold(tool, "kimi") {
		box, ok := kimiBox(trimmedLines(content))
		return ok && (strings.HasSuffix(box.held, own.want) || showsText(box.held, own.want) || box.endsOf(own.want))
	}
	if tool == "omp" {
		return ompStillHolds(trimmedLines(content), own.want)
	}
	if strings.EqualFold(tool, "hermes") {
		held, _ := hermesBoxTakes("", content, own)
		return held
	}
	if tool == "pi" {
		return piStillHolds(content, own.want)
	}
	if first, rest, _, ok := antigravityComposer(trimmedLines(content)); ok && tool == GateAntigravity {
		if m := antigravityPasteMarker.FindStringSubmatch(first); m != nil && len(rest) == 0 {
			return slices.Contains(antigravityFolds(message), m[1])
		}
		return showsText(squash(first+strings.Join(rest, "")), own.want)
	}
	for _, shape := range boxShapes(tool) {
		shape.dialog = nil
		if box, ok := shape.find(trimmedLines(content)); ok && !box.isEmpty() && !box.working {
			whole, _ := box.takes(own)
			return whole || showsText(box.holds(), own.want)
		}
	}
	return false
}

// BoxUnsure reports a screen of Hermes that does not show whether its input box
// still holds a message.
func BoxUnsure(tool, content string) bool {
	return strings.EqualFold(tool, "hermes") && !tmux.HermesBoxSure(content)
}

// inputBoxRefusal words a refusal before the first key for a tool of the
// table: what is in the way, or which versions the table knows.
func inputBoxRefusal(tool string, lines []string) string {
	shapes := boxShapes(tool)
	if len(shapes) == 0 {
		return ""
	}
	name := ToolLabel(tool)
	box, ok := findInputBox(tool, lines)
	switch {
	case !ok && questionInBoxPlace(shapes, lines):
		return "it is waiting for you in the session, nothing was typed"
	case !ok:
		return fmt.Sprintf("no ready input prompt before the paste: this screen of %s shows no input box agent-deck knows (tested with %s; your version may differ)", name, shapes[0].program)
	case box.working:
		return heldSentence(tool, HoldTurn)
	case !box.isEmpty():
		return "text is waiting in the input box, send or clear it in the session first"
	}
	return ""
}

// ToolLabel is tool's name in a sentence for a person.
func ToolLabel(tool string) string {
	if shapes := boxShapes(tool); len(shapes) > 0 {
		return shapes[0].program[:strings.LastIndex(shapes[0].program, " ")]
	}
	if strings.EqualFold(tool, "hermes") {
		return "Hermes"
	}
	if strings.EqualFold(tool, "kimi") {
		return "Kimi"
	}
	return tool
}

func questionInBoxPlace(shapes []boxShape, lines []string) bool {
	rows := nonBlank(lines)
	for _, shape := range shapes {
		if shape.question != nil && slices.ContainsFunc(rows, shape.question.MatchString) {
			return true
		}
	}
	return false
}

// Why a tool takes no message now (GatedPane.SetHold).
const (
	HoldTurn     = "a turn is running"
	HoldQuestion = "it is waiting for you"
)

// InputBoxHold says why tool, one of the table, must not be sent a message
// now: HoldTurn, HoldQuestion, or "" when it is at rest or the pane shows
// something else. content must be ANSI-stripped.
func InputBoxHold(tool, content string) string {
	if strings.EqualFold(tool, "kimi") {
		if why := kimiHold(content); why != "" {
			return why
		}
	}
	lines := trimmedLines(content)
	if box, ok := findInputBox(tool, lines); ok {
		if box.working {
			return HoldTurn
		}
		return ""
	}
	if _, panel := approvalPanel(tool, lines, nil, nil); panel || questionInBoxPlace(boxShapes(tool), lines) || menuRowsAtBottom(content) {
		return HoldQuestion
	}
	return ""
}

// Working reports that content (ANSI stripped) shows tool in a running turn,
// as far as agent-deck can read it.
func Working(tool, content string) bool {
	return InputBoxHold(tool, content) == HoldTurn || paneLooksBusy(content)
}

// readyInputBox reports whether content shows an empty box of tool at rest;
// known is false when the table has no shape for this pane.
func readyInputBox(tool, content string) (ready, known bool) {
	tool = strings.ToLower(strings.TrimSpace(tool))
	if dialogOver(tool, content) {
		return false, true
	}
	box, ok := findInputBox(tool, trimmedLines(tmux.StripANSI(content)))
	if !ok {
		return false, false
	}
	ready, _ = box.takes(nil)
	return ready, true
}
