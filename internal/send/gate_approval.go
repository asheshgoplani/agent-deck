package send

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/mattn/go-runewidth"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Approval, permission and trust panels (PR #3619 rounds 2 and 3).
//
// A tool's status detector answers "is the tool waiting for a person", and
// an approval panel is waiting too. Read as an allow-list, that let the gate
// type into the panel and press Enter on its highlighted option. The gate
// asks approvalPanel before every family's ready check, so a frame that
// shows one never gets a key, whatever the family's composer reader says.
//
// Two rules keep it from refusing ready panes (round 3):
//
//   - It reads only the live input surface of the tool (inputRegion): the
//     bottom-most framed composer and what is below it, Codex's last "›"
//     cell, the row a tool's prompt pattern anchors, the shell's prompt row.
//     Transcript rows above that surface are never read. Only a tool whose
//     surface cannot be delimited (a custom tool without prompt_patterns)
//     falls back to the last approvalRows rows.
//   - It decides by the panel's structure, not its wording: a highlighted
//     option row with a sibling option under it, two or more numbered
//     option rows, bracketed answer keys ("[y] yes  [n] no"), a selection's
//     key-hint footer as the bottom row, a yes/no question as the bottom
//     row, and OMP's captured "Allow tool:" header. A shape made only of
//     rows that hold the text this operation typed, at the place it typed
//     it, is our text, not the tool's (ownMarks).

const approvalRows = 8

// approvalChrome is the key-hint footer of selection panels: never part of
// a composer's footer. Matched lower case, and only on the bottom rows of
// the input surface.
var approvalChrome = []string{
	"blocked:kind=",
	"↵ confirm",
	"confirm · esc cancel",
	"enter to confirm",
	"enter to select",
	"enter select",
	"esc cancel",
	"↑↓ select",
	"↑/↓ select",
	"↑↓ navigate",
	"up/down navigate",
	"up/down select",
	"enter confirm",
	"⇆ select",
	"(esc or n)",
}

// yesNoCue is a "(y/n)", "[Y/n]", "(yes/no)" answer hint.
var yesNoCue = regexp.MustCompile(`(?i)[(\[]\s*y(?:es)?\s*/\s*n(?:o)?\s*[)\]]`)

// allowToolRow is OMP's tool approval header ("Allow tool: bash"), captured
// from omp 17.3.8 (patterns.go).
var allowToolRow = regexp.MustCompile(`^\s*Allow tool:\s`)

// highlightedRow is a selection's highlighted row: a cursor glyph, then the
// option's label.
var highlightedRow = regexp.MustCompile(`^(\s*)([❯›▶▸►→>●◉❭➜])\s*(\S.*)$`)

// bracketKey is one bracketed answer key: "[y] yes", "[a] allow once".
var bracketKey = regexp.MustCompile(`\[[[:alnum:]]\]\s*[[:alpha:]]`)

// ApprovalPanelAtInput reports an approval, permission or trust panel at the
// input surface of content (ANSI stripped), for a pane whose tool is not
// known: the surface is the bottom-most framed composer when there is one,
// else the last approvalRows rows. It only ever refuses.
func ApprovalPanelAtInput(content string) bool {
	_, found := approvalPanel("", trimmedLines(content), nil, nil)
	return found
}

// approvalPanel judges the input surface of tool's pane (lines are
// trimmedLines of the ANSI-stripped capture). own is the text this
// operation has already typed and where it was typed (nil before the first
// batch). It returns why the surface is a panel.
func approvalPanel(tool string, lines []string, patterns *tmux.ResolvedPatterns, own *ownText) (string, bool) {
	reg := inputRegion(tool, lines, patterns, own)
	if reg.start < 0 || reg.start >= len(lines) {
		return "", false
	}
	if tool == "omp" && reg.delimited && !reg.framed && ompCovered(lines, reg.start) {
		return "a dialog over the input box", true
	}
	mode := modeDelimited
	switch {
	case !reg.delimited && tool == GateCustom:
		// A custom tool with no surface of its own (round 4, conductor
		// decision 3): main's behaviour, plus a refusal only for a panel
		// whose rows reach the bottom row, where the cursor is.
		mode = modeBottom
	case !reg.delimited:
		mode = modeLastRows
	}
	ours := ownMarks(lines, reg, own)
	reason, blocked := panelInRows(lines[reg.start:], ours[reg.start:], mode)
	i := reg.input
	// A waiting plan can leave the composer intact, even for one line.
	if tool == GateClaude && reg.framed && i > 0 {
		for _, line := range lines[:i] {
			if claudePlanNotice.MatchString(line) {
				return "a pending Claude question above the editor", true
			}
		}
	}
	if own == nil || own.claudeFrame == nil || !reg.framed || i < 2 || reg.end < i || reg.end >= len(lines) {
		return reason, blocked
	}
	if !editorHint.MatchString(strings.TrimRight(lines[i-2], " ")) {
		// Claude folds large pastes into one chip. In that case the
		// editor hint can only be in the transcript. A changing spinner
		// below it does not turn the chip into a selection.
		before := own.claudeFrame[:own.row-1]
		above := lines[:i-1]
		chip := reg.end == i && strings.HasPrefix(lines[i], "❯\u00a0") &&
			pasteChipRe.MatchString(strings.TrimSpace(strings.TrimPrefix(lines[i], "❯\u00a0")))
		if newEditorHint(above, before) && (!chip || newClaudeQuestion(above, before)) {
			return "a displaced Claude editor hint", true
		}
		return reason, blocked
	}
	for _, row := range lines[i+1 : reg.end+1] {
		if strings.TrimSpace(row) != "" && !strings.HasPrefix(row, "  ") {
			return "an unindented Claude option", true
		}
	}
	// Keep the ordinary decision unless the editor hint made our draft look like a menu.
	if !blocked {
		return reason, false
	}
	// Streaming can hide the interrupt footer as soon as the draft appears.
	if !claudeIdle(own.claudeFrame) || !claudeIdle(lines) || claudeAnswersOnly(own.text) || claudeQuestionVisible(lines[:i-2]) {
		return reason, true
	}
	if whole, partial := own.claudeEditorHint(lines, reg, i); partial {
		return claudeEchoPending, true
	} else if !whole {
		return reason, true
	}
	own.hintReason = reason
	own.hintRow = i - 1
	own.hintWidth = utf8.RuneCountInString(lines[i-1])
	for j := i; j <= reg.end; j++ {
		ours[j] = true
	}
	return panelInRows(lines[reg.start:], ours[reg.start:], mode)
}

// The compact running-turn spinner can appear without the interrupt footer.
var claudeActive = regexp.MustCompile(`(?im)^ *(?:[·*✢✳✶✻✽] +[^\n]*(?:…|[.]{3}))|waiting for permission|(?:esc|ctrl\+c) to interrupt`)

// Claude draws the notice in the first column. An indented row is a quote in an answer.
var claudePlanNotice = regexp.MustCompile(`(?i)^Claude has a (question|suggestion)`)

func claudeIdle(lines []string) bool {
	return !claudeActive.MatchString(strings.Join(lines, "\n"))
}

// Claude can keep the draft and draw a question above its editor.
func claudeQuestionVisible(rows []string) bool {
	for _, row := range rows {
		row = strings.ToLower(strings.TrimSpace(row))
		if strings.HasPrefix(row, "ask · ") || strings.Contains(row, "send or clear your message") || strings.Contains(row, "enter to select") || strings.Contains(row, "enter to confirm") || strings.Contains(row, "esc to cancel") || strings.Contains(row, "↵ confirm") || strings.Contains(row, "↑↓ select") || strings.Contains(row, "esc cancel") {
			return true
		}
	}
	return false
}

// A list of answers is not evidence that Claude is editing a draft.
var claudeAnswer = regexp.MustCompile(`(?i)^(?:[0-9]+[.)]\s*)?(?:[0-9]+[.)]?|y|n|yes|no|ok|confirm|always(?: allow)?|allow|deny|approve|reject|accept|cancel|continue|proceed|skip|other)(?:,?\s+(?:always|once|all|cancel|allow (?:once|all|for this session)|this time|for this session|(?:and )?don['’]t ask again))?$`)

func claudeAnswersOnly(text string) bool {
	for line := range strings.SplitSeq(text, "\n") {
		if line = strings.TrimRight(strings.TrimSpace(line), ".,;:?!…。！？"); line != "" && !claudeAnswer.MatchString(line) {
			return false
		}
	}
	return true
}

// region is a tool's live input surface in a pane's rows.
type region struct {
	start int // the first row of the surface
	// input is the row this operation's text starts on (the composer's
	// first row, the row a prompt anchors), -1 when the surface has no
	// delimiter of its own.
	input int
	// end is the last row that can hold typed text: the row above a
	// frame's bottom border, else the last row of the pane.
	end       int
	delimited bool // start is the tool's own delimiter
	framed    bool // the surface is a frame the tool draws (input..end)
}

// inputRegion is tool's live input surface in lines.
func inputRegion(tool string, lines []string, patterns *tmux.ResolvedPatterns, own *ownText) region {
	if len(nonBlank(lines)) == 0 {
		return region{start: -1, input: -1, end: -1}
	}
	last := len(lines) - 1
	open := func(i int) region { return region{start: i, input: i, end: last, delimited: true} }
	switch {
	case tool == GateShell:
		return open(last)
	case tool == GateCodex:
		if i := lastRowWithPrefix(lines, codexPromptGlyph, false, len(lines)); i >= 0 {
			return open(i)
		}
	case tool == "cursor":
		if i := lastRowWithPrefix(lines, codexPromptGlyph, true, 12); i >= 0 {
			return open(i)
		}
	case tool == "deepseek":
		// The tty echoes what is typed on the rows under the dsh web line.
		for i := last; i >= 0; i-- {
			if dshWebReady.MatchString(strings.TrimSpace(lines[i])) {
				return region{start: i, input: i + 1, end: last, delimited: true}
			}
		}
		return open(last)
	case tool == "omp":
		if i := ompEditorTop(lines); i >= 0 {
			return region{start: i, input: i + 1, end: last, delimited: true}
		}
	case tool == GateCustom || patternGateTool(tool):
		resolved := patterns
		if resolved == nil && tool != GateCustom {
			resolved = defaultPatterns(tool)
		}
		if idx, _, ok := patternRowAtBottom(resolved, strings.Join(lines, "\n"), own); ok {
			if top, bottom := bottomFrame(lines); top >= 0 && top < idx && bottom >= idx-3 {
				// The pattern row is inside the frame, or is a status row
				// under it (pi): the text is typed inside the frame.
				input := idx
				if idx >= bottom {
					input = top + 1
				}
				return region{start: top, input: input, end: bottom - 1, delimited: true, framed: true}
			}
			return open(idx)
		}
	}
	if top, bottom := bottomFrame(lines); top >= 0 && len(nonBlank(lines[bottom+1:])) <= 6 {
		return region{start: top, input: top + 1, end: bottom - 1, delimited: true, framed: true}
	}
	start := len(lines)
	for seen := 0; start > 0 && seen < approvalRows; {
		start--
		if strings.TrimSpace(lines[start]) != "" {
			seen++
		}
	}
	return region{start: start, input: -1, end: last}
}

// lastRowWithPrefix is the last row (of the last within rows) that starts
// with prefix, at column 0 or, with indented, after spaces.
func lastRowWithPrefix(lines []string, prefix string, indented bool, within int) int {
	for i := len(lines) - 1; i >= 0 && i >= len(lines)-within; i-- {
		l := lines[i]
		if indented {
			l = strings.TrimLeft(l, " ")
		}
		if strings.HasPrefix(l, prefix) {
			return i
		}
	}
	return -1
}

// bottomFrame is the bottom-most frame (two border rules, or a box) among
// the last 16 rows: its top and bottom row indices, or -1, -1.
func bottomFrame(lines []string) (top, bottom int) {
	floor := len(lines) - 16
	if floor < 0 {
		floor = 0
	}
	for b := len(lines) - 1; b > floor; b-- {
		if !composerFrameLine(lines[b]) {
			continue
		}
		// A question can be as tall as the window.
		for i := b - 1; i >= 0; i-- {
			if composerFrameLine(lines[i]) {
				if i+1 < b {
					return i, b
				}
				break
			}
		}
	}
	return -1, -1
}

// panelMode is how far up an input surface a panel's rows may sit.
type panelMode int

const (
	// modeDelimited: the rows are the tool's own input surface; a panel
	// anywhere in them counts.
	modeDelimited panelMode = iota
	// modeLastRows: the rows are only the last rows of a pane whose tool is
	// not known (the shell rule's check); an option list counts within two
	// rows of the bottom.
	modeLastRows
	// modeBottom: a custom tool with no delimiter: a panel counts only when
	// its rows reach the bottom row of the pane, where the cursor is. A list
	// or a quote in the transcript above the input row never refuses.
	modeBottom
)

// panelInRows judges the rows of an input surface. ours marks the rows that
// hold this operation's text (ownMarks). A shape made only of our rows is
// our text; a shape that uses any other row is the tool's, even when some
// of its rows read like our text (round 4: a row that could be our text or
// an option is not ours).
func panelInRows(rows []string, ours []bool, mode panelMode) (string, bool) {
	var all, cand []int // non-blank rows; those that are not ours
	for i, r := range rows {
		if strings.TrimSpace(r) == "" {
			continue
		}
		all = append(all, i)
		if !ours[i] {
			cand = append(cand, i)
		}
	}
	if len(cand) == 0 {
		return "", false
	}
	hints := 0
	if !anyTrue(ours) {
		hints = hintsAtEnd(rows)
	}
	after := func(i int) int { // rows below i, without the key hints at the end
		n := -min(hints, len(rows)-1-i)
		for _, c := range all {
			if c > i {
				n++
			}
		}
		return n
	}
	near := func(i int) bool {
		switch mode {
		case modeLastRows:
			return after(i) <= 2
		case modeBottom:
			return after(i) == 0
		}
		return true
	}
	theirs := func(idx ...int) bool {
		for _, i := range idx {
			if !ours[i] {
				return true
			}
		}
		return false
	}
	keys, theirKeys := 0, 0
	for _, i := range all {
		r := rows[i]
		if allowToolRow.MatchString(r) && !ours[i] && (mode != modeBottom || optionsBelow(rows, i)) {
			return "a tool approval header (Allow tool:)", true
		}
		if mode == modeBottom && after(i) > 1 {
			continue
		}
		n := len(bracketKey.FindAllString(r, -1))
		keys += n
		if !ours[i] {
			theirKeys += n
		}
	}
	if keys >= 2 && theirKeys > 0 {
		return "bracketed answer keys", true
	}
	// Numbered options: two or more consecutive option rows, or one
	// highlighted among them (menuRowsAtBottom's shape).
	for k := 0; k < len(all); {
		// In a narrow window the options wrap: rows between two options, and
		// under the last, belong to them.
		j, selected, wrapped := k, false, 0
		var options []int
		for optionRow.MatchString(rows[all[k]]) && j < len(all) && (j == k || all[j] == all[j-1]+1) {
			if optionRow.MatchString(rows[all[j]]) {
				options, wrapped = append(options, all[j]), 0
				selected = selected || selectedOptionRow.MatchString(rows[all[j]])
			} else if wrapped++; wrapped > 4 || composerFrameLine(rows[all[j]]) {
				break
			}
			j++
		}
		if len(options) >= 2 && ((selected && mode != modeBottom) || near(all[j-1])) && theirs(options...) {
			return "a numbered option list", true
		}
		if j > k {
			k = j
		} else {
			k++
		}
	}
	// An unnumbered selection: a highlighted row with a sibling option right
	// under it, indented past the cursor glyph.
	for idx, i := range all {
		r := stripBox(rows[i])
		m := highlightedRow.FindStringSubmatch(r)
		if m == nil || utf8.RuneCountInString(m[3]) > 80 || idx+1 >= len(all) || all[idx+1] != i+1 {
			continue
		}
		sib := stripBox(rows[i+1])
		glyphAt := utf8.RuneCountInString(m[1])
		if !optionLabel(sib) || leadingWidth(sib) <= glyphAt || !near(i+1) {
			continue
		}
		if theirs(i, i+1) {
			return "a highlighted option with a sibling option", true
		}
		// Round 5 (conductor decision 1): both rows are ours, so the rest
		// of the run of sibling rows under them must be ours too. A further
		// option row that is not ours makes the shape the tool's: a select
		// whose first rows read like the message.
		for j := i + 2; j < len(rows); j++ {
			r := stripBox(rows[j])
			if strings.TrimSpace(r) == "" || !(optionLabel(r) && leadingWidth(r) > glyphAt || optionRow.MatchString(r) || highlightedRow.MatchString(r)) {
				break
			}
			if !ours[j] {
				return "a highlighted option with a sibling option", true
			}
		}
	}
	bottom := cand
	if mode == modeBottom {
		bottom = nil
		for _, i := range all {
			if after(i) <= 1 && !ours[i] {
				bottom = append(bottom, i)
			}
		}
	} else if len(bottom) > 2 {
		bottom = bottom[len(bottom)-2:]
	}
	for _, i := range bottom {
		l := strings.ToLower(rows[i])
		for _, c := range approvalChrome {
			if strings.Contains(l, c) {
				return "a selection's key hints", true
			}
		}
	}
	if hints > 0 {
		return "a selection's key hints", true
	}
	if last := len(rows) - 1; !ours[last] && yesNoCue.MatchString(rows[last]) {
		return "a yes/no question on the input row", true
	}
	return "", false
}

// hintsAtEnd is how many rows at the end of rows, up to the last blank one and
// six at most, are a selection's key hints; 0 for none. A narrow window wraps
// the hints anywhere, so the rows are read as one, without spaces.
func hintsAtEnd(rows []string) int {
	end := len(rows)
	for end > 0 && strings.TrimSpace(rows[end-1]) == "" {
		end--
	}
	joined := ""
	for i := end - 1; i >= 0 && i >= end-6 && strings.TrimSpace(rows[i]) != "" && !composerFrameLine(rows[i]); i-- {
		joined = strings.ToLower(squash(stripBox(rows[i]))) + joined
		for _, c := range approvalChrome {
			if strings.Contains(joined, squash(c)) {
				return end - i
			}
		}
	}
	return 0
}

// questionLike words a refusal, nothing more: a list to choose from, or its key
// hints, somewhere in the last rows of a screen that shows no input box.
func questionLike(lines []string) bool {
	rows := lines[max(0, len(lines)-30):]
	for end := len(rows); end > 0; end-- {
		if hintsAtEnd(rows[:end]) > 0 {
			return true
		}
	}
	return panelFound(rows)
}

// optionsBelow: every non-blank row under row i is an option row (at most
// three of them, one highlighted): a header's panel reaching the bottom.
func optionsBelow(rows []string, i int) bool {
	n, highlighted := 0, false
	for _, r := range rows[i+1:] {
		if strings.TrimSpace(r) == "" {
			continue
		}
		n++
		if highlightedRow.MatchString(stripBox(r)) || selectedOptionRow.MatchString(r) {
			highlighted = true
		} else if !optionLabel(r) && !optionRow.MatchString(r) {
			return false
		}
	}
	return n >= 1 && n <= 3 && highlighted
}

// optionLabel: a row that can be a sibling option: short, one label, not a
// rule, not a footer of separated fields.
func optionLabel(row string) bool {
	t := strings.TrimSpace(row)
	if t == "" || utf8.RuneCountInString(t) > 48 || IsComposerBorderLine(row) || composerFrameLine(row) {
		return false
	}
	return !strings.Contains(t, "·") && !strings.Contains(t, "   ") && !strings.Contains(t, "│")
}

// ownText is the text this operation typed, and where it typed it (round
// 4, conductor decision 1: our text is excluded by position, never by text
// alone).
type ownText struct {
	piDivided bool   // Pi layout observed immediately before the first key
	want      string // the message, squashed
	text      string // the message as typed
	// above is the rows right above the input row, and row the input row,
	// in the frame the first batch was judged on. The text may be ours only
	// while the rows above the input row are still those rows: a panel drawn
	// in place of the composer changes them.
	hintReason         string
	hintRow, hintWidth int
	claudeFrame        []string // original Claude pane for its multiline editor hint
	above              []string
	row                int
	lines              int // the message's line breaks: how far a paste can scroll it
	// footer is the last row under Antigravity's composer in that frame, or
	// the first under Gemini's box.
	footer string
	// last is how many bytes of want the last piece typed into Crush is, and look
	// the colours of Crush's prompt in that frame.
	last int
	look crushLook
}

// ownAbove is how many rows above the input row must stay unchanged.
const ownAbove = 2

// newOwnText records where message is about to be typed into tool's pane
// (lines: the frame the first batch was judged on).
func newOwnText(tool string, lines []string, patterns *tmux.ResolvedPatterns, message string) *ownText {
	reg := inputRegion(tool, lines, patterns, nil)
	row := reg.input
	if row < 0 {
		// No delimiter: the row the cursor is on, the bottom row.
		row = len(lines) - 1
	}
	if row < 0 {
		return nil
	}
	from := row - ownAbove
	if from < 0 {
		from = 0
	}
	above := make([]string, 0, ownAbove)
	for _, l := range lines[from:minInt(row, len(lines))] {
		above = append(above, strings.TrimRight(l, " \t\u00a0"))
	}
	own := &ownText{want: squash(tmux.MessageText(message)), text: tmux.MessageText(message), above: above, row: row, lines: strings.Count(tmux.MessageText(message), "\n")}
	if tool == GateClaude && reg.framed && own.lines > 0 {
		own.claudeFrame = lines
	}
	if tool == GateAntigravity {
		_, _, below, _ := antigravityComposer(lines)
		own.footer = strings.TrimRight(below[strings.LastIndex(below, "\n")+1:], " \t\u00a0")
	}
	if box, ok := findInputBox(tool, lines); ok && tool == GateGemini && len(box.below) > 0 {
		own.footer = squash(box.below[0])
	}
	return own
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// ownMarks marks the rows of lines that hold this operation's text. They
// are ours only by position:
//
//   - the block starts on the input row of the tool's surface (reg.input;
//     for a surface with no delimiter, the row typing started on), and stays
//     inside the frame when the tool draws one;
//   - the rows right above the input row are the ones that were there
//     before the first batch;
//   - the block, joined, is the start of the message (all of it, or at
//     least minTypedBlock runes of it: a long text still wrapping in), or,
//     inside a frame, its tail (a scrolled composer), never a run from its
//     middle.
//
// Everything else is judged as the tool's, whatever it says.
func ownMarks(lines []string, reg region, own *ownText) []bool {
	if own == nil || own.want == "" {
		return make([]bool, len(lines))
	}
	input := reg.input
	if input < 0 {
		input = own.row
	}
	ours := ownBlock(lines, reg, own, input)
	if input != own.row && !anyTrue(ours) {
		// The surface's delimiter moved onto a row of our own text (a prompt
		// pattern that also matches a typed line): the row typing started on.
		ours = ownBlock(lines, reg, own, own.row)
	}
	if reg.input < 0 {
		// No delimiter, a full pane: a multi-line paste scrolls the rows up,
		// the row typing started on and the rows above it with them (round
		// 5). At most one row per line of the message.
		for k := 1; !anyTrue(ours) && k <= own.lines && own.row-k >= 0; k++ {
			ours = ownBlock(lines, reg, own, own.row-k)
		}
	}
	return ours
}

func anyTrue(b []bool) bool {
	for _, v := range b {
		if v {
			return true
		}
	}
	return false
}

// ownBlock is ownMarks for a block that starts on row input.
func ownBlock(lines []string, reg region, own *ownText, input int) []bool {
	ours := make([]bool, len(lines))
	if input < 0 || input >= len(lines) {
		return ours
	}
	if !sameAbove(lines, input, own.above) {
		return ours
	}
	if len(own.above) < ownAbove && input != own.row {
		// The input row was at the top of the pane, where nothing scrolls:
		// it must still be there, with no row drawn above it.
		return ours
	}
	end := reg.end
	if end < input || end >= len(lines) {
		end = len(lines) - 1
	}
	want := own.want
	need := utf8.RuneCountInString(want)
	if need > minTypedBlock {
		need = minTypedBlock
	}
	mark := func(to int) []bool {
		for k := input; k <= to; k++ {
			ours[k] = strings.TrimSpace(lines[k]) != ""
		}
		return ours
	}
	// The start of the message, from the input row down.
	pos, last := 0, -1
	for i := input; i <= end && pos < len(want); i++ {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		piece, ok := ownPiece(lines[i], want[pos:], i == input)
		if !ok {
			break
		}
		pos += len(piece)
		last = i
	}
	if last >= 0 && utf8.RuneCountInString(want[:pos]) >= need {
		return mark(last)
	}
	// A framed composer scrolled to its end: the frame's rows are the tail
	// of the message.
	if reg.framed {
		var rest strings.Builder
		for i := input + 1; i <= end; i++ {
			rest.WriteString(squash(stripBox(lines[i])))
		}
		first := squash(stripBox(lines[input]))
		for _, head := range []string{first, strings.TrimLeft(first, promptGlyphs)} {
			if j := head + rest.String(); utf8.RuneCountInString(j) >= minTypedBlock && strings.HasSuffix(want, j) {
				if _, panel := panelInRows(lines[input:end+1], make([]bool, end+1-input), modeDelimited); panel {
					// Round 5 (conductor decision 1): a tail that reads as
					// a panel is not taken as ours; a select drawn in the
					// frame looks the same. The draft is left typed.
					return ours
				}
				return mark(end)
			}
		}
	}
	return ours
}

// Claude 2.1.358 replaces its effort indicator with a right-aligned
// editor hint on a multiline paste. Require the original frame and
// surrounding rows and the entire draft, never just matching option labels.
var editorHint = regexp.MustCompile(`^ +ctrl\+g to edit in (VS Code|Sublime Text|[[:alnum:]_.+-]+)$`)

var statusClock = regexp.MustCompile(`(?m)^ *[0-9]{2}:[0-9]{2}:[0-9]{2} *$`)

const claudeEchoPending = "Claude has shown only the start of the draft"

// A displaced hint only matters if there is text between it and the
// rule. Compare from the hint so updates earlier in the pane are harmless.
func newEditorHint(rows, before []string) bool {
	for i := len(rows) - 1; i >= 0; i-- {
		if editorHint.MatchString(strings.TrimRight(rows[i], " ")) {
			current, old := nonBlank(rows[i:]), nonBlank(before)
			return len(current) > 1 && (len(current) > len(old) || !slices.Equal(current, old[len(old)-len(current):]))
		}
	}
	return false
}

func newClaudeQuestion(rows, before []string) bool {
	for _, row := range rows {
		if !slices.Contains(before, row) && (strings.ContainsAny(row, "?？") || allowToolRow.MatchString(row) || editorHint.MatchString(strings.TrimRight(row, " ")) || optionRow.MatchString(row) || highlightedRow.MatchString(row)) {
			return true
		}
	}
	return false
}

func (own *ownText) claudeEditorHint(lines []string, reg region, input int) (whole, partial bool) {
	before := own.claudeFrame
	if before == nil || !reg.framed || input != reg.input || input < 2 || own.row < 2 || reg.end <= input || reg.end+1 >= len(lines) {
		return false, false
	}
	hint := strings.TrimRight(lines[input-2], " ")
	rule := lines[input-1]
	// Claude draws each horizontal rule character in one cell even if
	// our process locale treats ambiguous characters as wide.
	width := runewidth.Condition{EastAsianWidth: false}
	if rule != before[own.row-1] || !editorHint.MatchString(hint) || width.StringWidth(hint)+2 != width.StringWidth(rule) {
		return false, false
	}
	// The hint replaces notices as well as the effort indicator. A running
	// answer can move while we paste. Keep new questions and choices visible.
	above := nonBlank(lines[:input-2])
	if len(above) > 0 && strings.HasSuffix(strings.TrimRight(above[len(above)-1], " "), " · /effort") {
		return false, false
	}
	if newClaudeQuestion(above, before[:own.row-1]) {
		return false, false
	}
	_, bottom := bottomFrame(before)
	if bottom < 0 || lines[reg.end+1] != before[bottom] {
		return false, false
	}
	// Shortcuts disappear while editing. No new footer or menu may appear.
	footer := strings.Join(lines[reg.end+2:], "\n")
	old := strings.Join(before[bottom+1:], "\n")
	if footer != old {
		footer = statusClock.ReplaceAllString(footer, "clock")
		old = statusClock.ReplaceAllString(old, "clock")
	}
	// Narrow busy panes abbreviate the mode when showing Esc to interrupt.
	if base, _, busy := strings.Cut(old, " · esc to interrupt"); busy && footer == base+" (shift+tab to cycle)" {
		old = footer
	}
	if footer != old && !strings.HasPrefix(old, footer+" · ") {
		return false, false
	}
	return claudeEditorDraft(lines[input:reg.end+1], own.text)
}

func claudeEditorDraft(draft []string, text string) (whole, partial bool) {
	whole, partial = claudeDraftStatus(draft, text)
	if whole {
		return whole, partial
	}
	// Normalize spaces per line so neither blank lines nor hard breaks
	// disappear when the editor expands tabs or trims trailing spaces.
	normalized := make([]string, len(draft))
	for j, row := range draft {
		prefix := "  "
		if j == 0 {
			prefix = "❯\u00a0"
		}
		body, ok := strings.CutPrefix(row, prefix)
		if !ok && (j == 0 || row != "") {
			return false, false
		}
		normalized[j] = prefix + strings.Join(strings.Fields(body), " ")
	}
	parts := strings.Split(text, "\n")
	for j := range parts {
		parts[j] = strings.Join(strings.Fields(parts[j]), " ")
	}
	match, pending := claudeDraftStatus(normalized, strings.Join(parts, "\n"))
	return match, !match && (partial || pending)
}

// Claude wraps paths mid-word. Only a physical row boundary can account
// for a missing space or newline. Never normalize the contents of a row.
func claudeDraftStatus(rows []string, text string) (whole, partial bool) {
	previousEmpty := false
	for i, line := range rows {
		prefix := "  "
		if i == 0 {
			prefix = "❯\u00a0"
		}
		body, ok := strings.CutPrefix(line, prefix)
		if i == len(rows)-1 { // Claude paints the cursor as a trailing blank cell.
			body = strings.TrimRight(body, " ")
		}
		if !ok && (i == 0 || line != "") {
			return false, false
		}
		if i > 0 {
			if text == "" {
				return false, false
			}
			// A blank line can never be half of a soft wrap.
			if (previousEmpty || body == "") && text[0] != '\n' {
				return false, false
			}
			if text[0] == '\n' || (text[0] == ' ' && !strings.HasPrefix(text, body)) {
				text = text[1:]
			}
		}
		previousEmpty = body == ""
		text, ok = strings.CutPrefix(text, body)
		if !ok {
			return false, false
		}
	}
	return text == "", text != ""
}

// sameAbove: the rows right above row are above (compared without trailing
// blanks).
func sameAbove(lines []string, row int, above []string) bool {
	if above == nil {
		return false
	}
	from := row - len(above)
	if from < 0 || row > len(lines) {
		return false
	}
	for k, l := range lines[from:row] {
		if strings.TrimRight(l, " \t\u00a0") != above[k] {
			return false
		}
	}
	return true
}

// minTypedBlock is how much of a long message a block of rows must show to
// be ours.
const minTypedBlock = 24

// promptGlyphs are the characters a composer or prompt draws before the
// text typed into it.
const promptGlyphs = "❯›▶▸►→>●◉❭➜$#%λ»:╰─"

// ownPiece is the part of row that continues the message at rest (want
// from the current position): the row without its frame, and without one
// or more leading prompt glyphs when the row itself does not continue it
// (round 4: the message's own leading ">", "#", "$" or ":" is kept). On the
// input row the text may also follow a prompt ("copilot> ").
func ownPiece(row, rest string, first bool) (string, bool) {
	s := squash(stripBox(row))
	if s == "" {
		return "", false
	}
	for t := s; t != ""; {
		if strings.HasPrefix(rest, t) {
			return t, true
		}
		r, size := utf8.DecodeRuneInString(t)
		if !strings.ContainsRune(promptGlyphs, r) {
			break
		}
		t = t[size:]
	}
	if first {
		// After a prompt ("copilot> ", "you: "): the text right after a
		// prompt glyph, or a long enough start of the message.
		for k := range s {
			if k == 0 || !strings.HasPrefix(rest, s[k:]) {
				continue
			}
			before, _ := utf8.DecodeLastRuneInString(s[:k])
			if s[k:] == rest || strings.ContainsRune(promptGlyphs, before) || utf8.RuneCountInString(s[k:]) >= minTypedLine {
				return s[k:], true
			}
		}
	}
	return "", false
}

// minTypedLine is the shortest start of the typed text that marks a row as
// ours when the row also holds a prompt before it.
const minTypedLine = 6

// ownMarksFor is ownMarks on tool's input surface in lines.
func ownMarksFor(tool string, lines []string, patterns *tmux.ResolvedPatterns, own *ownText) []bool {
	if own == nil {
		return make([]bool, len(lines))
	}
	return ownMarks(lines, inputRegion(tool, lines, patterns, own), own)
}

// menuRowsAtBottomExcept is menuRowsAtBottom on lines where a menu made
// only of our rows (ours) is our text, not a menu.
func menuRowsAtBottomExcept(lines []string, ours []bool) bool {
	var idx []int
	for i, l := range lines {
		if strings.TrimSpace(l) != "" {
			idx = append(idx, i)
		}
	}
	if len(idx) > 6 {
		idx = idx[len(idx)-6:]
	}
	selected, options, theirs := false, 0, false
	for _, i := range idx {
		r := lines[i]
		if selectedOptionRow.MatchString(r) {
			selected = true
		}
		if optionRow.MatchString(r) {
			options++
			if i >= len(ours) || !ours[i] {
				theirs = true
			}
		}
	}
	return selected && options >= 2 && theirs
}

// stripBox drops a box's side borders from a row.
func stripBox(row string) string {
	t := strings.TrimRight(row, " \t ")
	lead := len(t) - len(strings.TrimLeft(t, " "))
	body := strings.TrimLeft(t, " ")
	if strings.HasPrefix(body, "│") || strings.HasPrefix(body, "┃") {
		body = strings.TrimPrefix(strings.TrimPrefix(body, "│"), "┃")
		// The right border, and a scrollbar drawn just inside it.
		body = strings.TrimRight(body, " │┃█▐▌")
		return strings.Repeat(" ", lead) + body
	}
	return t
}

func composerFrameLine(l string) bool {
	t := strings.TrimSpace(l)
	return strings.HasPrefix(t, "─────") || strings.HasPrefix(t, "╭") || strings.HasPrefix(t, "╰") || strings.HasPrefix(t, "┌") || strings.HasPrefix(t, "└") || strings.HasPrefix(t, "━━━━━")
}

func leadingWidth(s string) int {
	n := 0
	for _, r := range s {
		if r != ' ' && r != '\t' && r != ' ' {
			break
		}
		n++
	}
	return n
}

// defaultPatterns is tool's built-in prompt patterns, compiled once.
func defaultPatterns(tool string) *tmux.ResolvedPatterns {
	gatePatternsMu.Lock()
	defer gatePatternsMu.Unlock()
	resolved, ok := gatePatterns[tool]
	if !ok {
		resolved, _ = tmux.CompilePatterns(tmux.DefaultRawPatterns(tool))
		gatePatterns[tool] = resolved
	}
	return resolved
}
