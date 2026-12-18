package send

import (
	"strings"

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
//   - no row below the bottom border carries the prompt marker, other than
//     the slash-command menu's highlighted entry ("  ❯ /deploy"): only the
//     footer, the status line and that menu sit there, never a second input
//     box or a dialog's options;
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
	for _, row := range lines[bottom+1:] {
		if selectionRowBelow(row) {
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

// selectionRowBelow reports a row under the bottom border that carries the
// prompt marker, the slash-command menu's highlighted entry excepted.
func selectionRowBelow(row string) bool {
	t := strings.TrimLeft(row, " \t\u00a0")
	for _, marker := range []string{"❯", "›"} {
		if rest, ok := strings.CutPrefix(t, marker); ok {
			return !strings.HasPrefix(strings.TrimLeft(rest, " \u00a0"), "/")
		}
	}
	return false
}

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
// composer body, and the frame state. Stripping ANSI keeps line breaks, so
// line indexes carry over from the stripped lines.
func framedRawLines(raw string) ([]string, frameState) {
	rawLines := composerSearchLines(raw)
	stripped := make([]string, len(rawLines))
	for i, l := range rawLines {
		stripped[i] = tmux.StripANSI(l)
	}
	top, bottom, st := composerFrame(stripped)
	if st != frameFound {
		return nil, st
	}
	return rawLines[top+1 : bottom], st
}
