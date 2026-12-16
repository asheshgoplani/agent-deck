package send

import (
	"regexp"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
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
func ompComposerAtBottom(content, typed string) bool {
	lines := trimmedLines(content)
	top := ompEditorTop(lines)
	if top < 0 {
		return false
	}
	ours := typedRows(lines[top+1:], squash(tmux.MessageText(typed)))
	for i, l := range lines[top+2:] {
		if strings.TrimSpace(l) != "" && !ours[i+1] {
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

// --- DeepSeek ---------------------------------------------------------------

// dshWebReady is the one line `dsh web` prints once it serves (captured from
// dsh 0.3.0-rc.2: "dsh web: http://127.0.0.1:38643/?token=…"). dsh ships no
// terminal composer; that line is its only ready surface.
var dshWebReady = regexp.MustCompile(`^dsh web:\s+https?://\S+$`)

// deepseekReadyAtBottom: the dsh web ready line is the last row of the pane,
// or is followed only by what this operation typed (the tty echoes it).
func deepseekReadyAtBottom(content, typed string) bool {
	lines := trimmedLines(content)
	ours := typedRows(lines, squash(tmux.MessageText(typed)))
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
func cursorComposerAtBottom(content, typed string) bool {
	lines := trimmedLines(content)
	ours := typedRows(lines, squash(tmux.MessageText(typed)))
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
