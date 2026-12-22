package send

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mattn/go-runewidth"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// ComposerFrameUnreadable is the draft ComposerDraft reports for a pane whose
// bottom-most composer frame fails validation (composerFrame). Callers treat
// it like operator text: nothing is typed and Enter is withheld. It is never
// text a pane can show.
const ComposerFrameUnreadable = "\x00composer frame unreadable"

// footerReach is how far below a composer's bottom rule its footer runs:
// up to seven lines (rule, status line, mode line, update notice,
// compaction hint, /rc), as captured on live sessions.
const footerReach = 8

type frameState int

const (
	// frameNone: fewer than two border-shaped lines; the pane has no
	// border-framed composer (older layouts, other harnesses).
	frameNone frameState = iota
	// frameFound: the bottom-most border pair is Claude's composer.
	frameFound
	// frameRejected: the bottom-most border pair is not Claude's composer
	// geometry, so the input box cannot be located. Fail closed.
	frameRejected
)

// composerFrame locates Claude's composer frame in lines: the BOTTOM-MOST two
// border-shaped lines (IsComposerBorderLine, any indent). The pair is only
// accepted when it has the geometry Claude draws, which output printed into
// the transcript cannot produce (assistant text starts with "⏺ ", tool output
// with "  ⎿  ", continuation rows are indented):
//
//   - the bottom border is a plain rule starting at column 0;
//   - the top border starts at column 0: a plain rule of the bottom's display
//     width, a rule carrying the session name ("──── name ─"), or the name
//     filling it from the left edge (" Fix the flaky… ─", one leading space);
//   - the first non-blank row between them starts with the prompt marker at
//     column 0;
//   - no row below the bottom border is a dialog's or picker's highlighted
//     option (selectionRowBelow): only the footer, the status line (which
//     may start with the marker) and the slash-command menu sit there;
//   - no column-0 plain rule wider than the bottom border sits within
//     footerReach lines above the top border: that is a real composer's
//     bottom rule with a second, narrower frame drawn under its footer.
//     Claude's rules span the pane; older, wider rules further up (a pane
//     made narrower) do not count.
//
// A pair that fails any of these is frameRejected: callers refuse rather than
// guess which box owns the keyboard.
func composerFrame(lines []string) (top, bottom int, st frameState) {
	bottom, top = -1, -1
	for i := len(lines) - 1; i >= 0; i-- {
		if !IsComposerBorderLine(lines[i]) {
			continue
		}
		if bottom < 0 {
			bottom = i
			continue
		}
		top = i
		break
	}
	if top < 0 {
		return -1, -1, frameNone
	}
	if !validComposerFrame(lines, top, bottom) {
		return -1, -1, frameRejected
	}
	return top, bottom, frameFound
}

func validComposerFrame(lines []string, top, bottom int) bool {
	bot := strings.TrimRight(lines[bottom], " \t\r")
	if !startsAtColumnZero(bot) || !IsComposerDividerLine(bot) {
		return false
	}
	width := runewidth.StringWidth(bot)
	if !validTopBorder(strings.TrimRight(lines[top], " \t\r"), width) {
		return false
	}
	if !promptRowFirst(lines[top+1 : bottom]) {
		return false
	}
	for i := bottom + 1; i < len(lines); i++ {
		if selectionRowBelow(lines, bottom, i) {
			return false
		}
	}
	for _, l := range lines[max(0, top-footerReach):top] {
		l = strings.TrimRight(l, " \t\r")
		if startsAtColumnZero(l) && IsComposerDividerLine(l) && runewidth.StringWidth(l) > width {
			return false
		}
	}
	return true
}

// validTopBorder reports the three top borders Claude draws, at column 0.
// Only the plain rule's width is checked: a session name is padded to the
// pane width by Claude, but captures that rename it (fixtures) do not keep
// that width, and the name forms are already anchored at column 0.
func validTopBorder(line string, bottomWidth int) bool {
	if startsAtColumnZero(line) {
		if IsComposerDividerLine(line) {
			return runewidth.StringWidth(line) == bottomWidth
		}
		return strings.HasPrefix(line, "─") && IsComposerBorderLine(line)
	}
	// Name filling the border: exactly one leading space, then the name.
	rest, ok := strings.CutPrefix(line, " ")
	return ok && startsAtColumnZero(rest) && strings.HasSuffix(rest, "… ─")
}

// promptRowFirst reports a composer body whose first non-blank row is the
// prompt line, marker at column 0.
func promptRowFirst(body []string) bool {
	for _, row := range body {
		if strings.TrimSpace(row) == "" {
			continue
		}
		return isPromptMarkerRow(row)
	}
	return false
}

// selectionRowBelow reports that row i of rows, under the bottom border at
// index bottom, is an input row or a dialog's or picker's highlighted
// option, which owns the keyboard rather than the frame above it:
//
//   - the prompt marker, then a numbered option ("❯ 1. Yes"), at any indent;
//   - the marker with nothing after it: a dialog's text field ("API token:"
//     over " ❯ ");
//   - the marker, then text, with the next row an unselected sibling
//     option: it starts at the column of the highlighted row's text, with a
//     letter or digit (the /resume picker's "❯ Fix the login test" over
//     "  Another session"). Right under the bottom border it takes two such
//     rows: a status line's second row may sit under its first one's text;
//   - the marker, then text, when the frame is not at the bottom of the
//     pane: more than footerReach rows follow its bottom border, so the row
//     is pane content (a prompt echoed in the transcript), not its footer.
//
// The rows left are the slash-command menu's entry ("  ❯ /deploy") and a
// status line that starts with the marker ("❯ ~/proj main"): Claude draws
// that one in the footer right under its composer, and the footer row under
// it starts with a glyph, sits at its own indent, or is a second status row.
func selectionRowBelow(rows []string, bottom, i int) bool {
	row := rows[i]
	if composerSelectedOptionRow.MatchString(row) {
		return true
	}
	indent := len(row) - len(strings.TrimLeft(row, " \t"))
	t := row[indent:]
	var rest string
	ok := false
	for _, marker := range []string{"❯", "›"} {
		if rest, ok = strings.CutPrefix(t, marker); ok {
			break
		}
	}
	if !ok {
		return false
	}
	text := strings.TrimLeft(rest, " \u00a0")
	if strings.TrimSpace(text) == "" {
		return true
	}
	if strings.HasPrefix(text, "/") {
		return false
	}
	if lastNonBlank(rows)-bottom > footerReach {
		return true
	}
	textCol := indent + 1 + (len(rest) - len(text)) // the marker is one cell
	// Right under the bottom border the row may be a status line whose
	// second row is indented under its text ("  ❯ ~/proj main" over
	// "    opus 5.5 · 40k"): there a picker needs two aligned siblings, or
	// one and a dialog's key hint under it ("Enter to confirm · Esc to
	// cancel", the folder-trust prompt).
	need := 1
	if i == bottom+1 && !keyHintBelow(rows[i+1:]) {
		need = 2
	}
	for k := 1; k <= need; k++ {
		if i+k >= len(rows) || !alignedSibling(rows[i+k], textCol) {
			return false
		}
	}
	return true
}

// keyHintBelow reports a dialog's key-hint row ("Enter to confirm",
// "Esc to cancel", "Enter to select") among rows.
func keyHintBelow(rows []string) bool {
	for _, r := range rows {
		l := strings.ToLower(r)
		if strings.Contains(l, "enter to confirm") || strings.Contains(l, "esc to cancel") || strings.Contains(l, "enter to select") {
			return true
		}
	}
	return false
}

// alignedSibling reports an unselected picker option: a row whose text
// starts at column col with a letter or digit.
func alignedSibling(row string, col int) bool {
	text := strings.TrimLeft(row, " ")
	if len(row)-len(text) != col || text == "" {
		return false
	}
	r, _ := utf8.DecodeRuneInString(text)
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

// lastNonBlank is the index of the last row of rows with text, or -1.
func lastNonBlank(rows []string) int {
	for i := len(rows) - 1; i >= 0; i-- {
		if strings.TrimSpace(rows[i]) != "" {
			return i
		}
	}
	return -1
}

// composerSelectedOptionRow is a highlighted numbered option ("❯ 1. Yes")
// under Claude's composer frame. gate.go's selectedOptionRow is the
// input gate's broader reading of a highlighted option row.
var composerSelectedOptionRow = regexp.MustCompile(`^[\s\x{00a0}]*[❯›][\s\x{00a0}]*\d+\.(\s|$)`)

func isPromptMarkerRow(row string) bool {
	return strings.HasPrefix(row, "❯") || strings.HasPrefix(row, "›")
}

func startsAtColumnZero(s string) bool {
	if s == "" {
		return false
	}
	switch s[0] {
	case ' ', '\t':
		return false
	}
	return !strings.HasPrefix(s, "\u00a0")
}

// ComposerFrameRejected reports a pane (ANSI-stripped content) whose
// bottom-most border pair is not Claude's composer: an automated send must
// not type, because the input box cannot be told apart from pane output.
func ComposerFrameRejected(content string) bool {
	_, _, st := composerFrame(composerSearchLines(content))
	return st == frameRejected
}

// framedRawLines returns the raw (ANSI-bearing) rows of the validated
// composer body, the SGR state carried into them, and the frame state. Stripping ANSI keeps line breaks, so
// line indexes carry over from the stripped lines.
func framedRawLines(raw string) (body []string, before string, st frameState) {
	rawLines := composerSearchLines(raw)
	stripped := make([]string, len(rawLines))
	for i, l := range rawLines {
		stripped[i] = tmux.StripANSI(l)
	}
	top, bottom, st := composerFrame(stripped)
	if st != frameFound {
		return nil, "", st
	}
	// before is the SGR state the rows above the body leave the terminal
	// in (see sgrCarry), the rows cut from the search window included.
	all := strings.Split(raw, "\n")
	before = sgrCarry(all, len(all)-len(rawLines)+top+1)
	return rawLines[top+1 : bottom], before, st
}
