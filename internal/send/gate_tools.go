package send

import (
	"regexp"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

var gateLog = logging.ForComponent(logging.CompSession)

// Input-surface readers for the tools that had only a status detector
// before round 3 (cursor, deepseek, omp). Each names the rows of its own
// composer; anything else at the bottom of the pane refuses.

// --- OMP --------------------------------------------------------------------

// ompComposerAtBottom: OMP's editor (captured live from omp 19.7.0,
// testdata/gate/omp-19.7.0-*.txt) is a status row drawn as a rule ("π >
// model > path ▶─2%──…─1M─") with the "╰─" input row right under it. The
// input row is the last row of the pane: an empty one may carry a right
// hint, a typed one holds the text, and rows under it may only be the rest
// of what this operation typed. A slash-command popup, a setup list or an
// approval panel draws rows under the input row, or no editor at all.
func ompComposerAtBottom(content string, ours []bool) bool {
	lines := trimmedLines(content)
	top := ompEditorTop(lines)
	if top < 0 {
		return false
	}
	for i := top + 2; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) != "" && (i >= len(ours) || !ours[i]) {
			return false
		}
	}
	return !strings.Contains(content, "⟨esc⟩")
}

// ompEditorTop is the index of OMP's status rule above its "╰─" input row,
// or -1.
func ompEditorTop(lines []string) int {
	for i := len(lines) - 1; i >= 1 && i >= len(lines)-12; i-- {
		if !strings.HasPrefix(strings.TrimLeft(lines[i], " "), "╰─") {
			continue
		}
		above := lines[i-1]
		if strings.Contains(above, "─────") && !composerFrameLine(above) {
			return i - 1
		}
		return -1
	}
	return -1
}

// --- Crush ------------------------------------------------------------------

// crushInputRow is the first row of Crush's editor, or -1. The editor
// (captured live from crush 1.1.0) is a ">" row ("!" in yolo mode) and
// ":::" continuation rows right above the key-help footer, which names the
// command palette. The model picker replaces these rows; a permission dialog
// is a box drawn over the chat above them and takes the keys. A long draft scrolls the ">" row away; ":::" rows remain.
func crushInputRow(lines []string) int {
	last := len(lines) - 1
	if last < 1 || !strings.Contains(lines[last], "ctrl+p commands") {
		return -1
	}
	row := -1
	for i := last - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if l == ">" || l == "!" || strings.HasPrefix(l, "> ") || strings.HasPrefix(l, "! ") {
			row = i
			break
		}
		if l != "" && !strings.HasPrefix(l, ":::") {
			break
		}
		if l != "" {
			row = i
		}
	}
	if row < 0 || boxAbove(lines[:row]) {
		return -1
	}
	return row
}

// boxAbove: rows hold a "╭" with a "╰" in the same column further down.
func boxAbove(rows []string) bool {
	column := func(row, corner string) int {
		before, _, found := strings.Cut(row, corner)
		if !found {
			return -1
		}
		return ansi.StringWidth(before)
	}
	for i, row := range rows {
		top := column(row, "╭")
		if top >= 0 && slices.ContainsFunc(rows[i+1:], func(r string) bool { return column(r, "╰") == top }) {
			return true
		}
	}
	return false
}

// --- DeepSeek ---------------------------------------------------------------

// dshWebReady is the one line `dsh web` prints once it serves (captured from
// dsh 0.3.0-rc.2: "dsh web: http://127.0.0.1:38643/?token=…"). dsh ships no
// terminal composer; that line is its only ready surface.
var dshWebReady = regexp.MustCompile(`^dsh web:\s+https?://\S+$`)

// deepseekReadyAtBottom: the dsh web ready line is the last row of the pane,
// or is followed only by what this operation typed (the tty echoes it).
func deepseekReadyAtBottom(content string, ours []bool) bool {
	lines := trimmedLines(content)
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			continue
		}
		if dshWebReady.MatchString(l) {
			return true
		}
		if !ours[i] {
			return false
		}
	}
	return false
}

// --- Cursor -----------------------------------------------------------------

// cursorComposerAtBottom: cursor-agent's composer. Its 2026.12 build draws a
// box ("┌──┐ / │ → Plan, search, build anything │ / └──┘", from the shipped
// bundle; a live capture needs a logged-in account) with at most a short
// footer under it. Older builds draw a "›" cell (the status detector's
// marker) with only indented footer rows, or this operation's text, under
// it.
func cursorComposerAtBottom(content string, ours []bool) bool {
	lines := trimmedLines(content)
	if top, bottom := bottomFrame(lines); top >= 0 && strings.HasPrefix(strings.TrimSpace(lines[bottom]), "└") {
		first := strings.TrimSpace(stripBox(lines[top+1]))
		if strings.HasPrefix(first, "→") && len(nonBlank(lines[bottom+1:])) <= 3 {
			return true
		}
	}
	cell := lastRowWithPrefix(lines, codexPromptGlyph, true, 12)
	if cell < 0 {
		return false
	}
	indent := leadingWidth(lines[cell])
	for i := cell + 1; i < len(lines); i++ {
		l := lines[i]
		if strings.TrimSpace(l) == "" || ours[i] {
			continue
		}
		if leadingWidth(l) <= indent || dialogFooter(l) {
			return false
		}
	}
	return true
}
