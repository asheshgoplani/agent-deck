package tmux

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// An inline redraw can leave complete old composers in the capture. Only
// the last pair of rules can frame the live input. The rows below that
// frame can contain a newer menu, even while the old footer is visible.
type antigravityFrame struct {
	lines              []string
	top                int // -1 when no live composer is visible
	menu, ready, empty bool
}

// As in antigravityFooterEnd, the first footer row can have up to three
// additional status rows below it.
const agyExtraFooterRows = 3

var (
	antigravityRuleLine = regexp.MustCompile(`^[ \t]*─{5,}[ \t]*$`)
	agyShortcuts        = regexp.MustCompile(`\? for shortcuts\b`)
	agyRunning          = regexp.MustCompile(`(?i)\besc to (?:cancel|interrupt)\b`)
	agyQueued           = regexp.MustCompile(`(?i)\bPress up to edit queued messages\b`)
	// A continuation must itself be a hint. Preserve a new prompt or prose
	// that merely mentions a footer phrase.
	agyFooterContinuation = regexp.MustCompile(`^(?:[·•]\s*)?\(?(?:` +
		agyShortcuts.String() + "|" + agyRunning.String() + "|" + agyQueued.String() +
		`)\)?(?:$|\s*[·•]|\s{2,})`)
)

func agyRule(line string) bool {
	return strings.Contains(line, "─────") && antigravityRuleLine.MatchString(line)
}

// agyComposer recognizes a whole ruled input and its immediately adjacent
// footer. A rule, bare marker or mention of shortcuts alone is ordinary text.
func agyComposer(lines []string, top, bottom int) bool {
	if top < 0 || bottom < top+2 || bottom+1 >= len(lines) ||
		!strings.HasPrefix(strings.TrimSpace(lines[top+1]), ">") {
		return false
	}
	footer := lines[bottom+1]
	return agyShortcuts.MatchString(footer) || agyRunning.MatchString(footer) || agyQueued.MatchString(footer)
}

// agyFooterEnd returns the first transcript index after a stale footer.
// Keep blank rows unless a continuation follows them inside the footer.
func agyFooterEnd(lines []string, first int) int {
	end := first + 1
	limit := min(end+agyExtraFooterRows, len(lines))
	for i := end; i < limit; i++ {
		text := strings.TrimSpace(lines[i])
		if text == "" {
			continue
		}
		if !agyFooterContinuation.MatchString(text) {
			break
		}
		end = i + 1
	}
	return end
}

func readAntigravityFrame(content string) antigravityFrame {
	lines := strings.Split(strings.TrimRight(StripANSI(content), " \t\r\n"), "\n")
	f := antigravityFrame{lines: lines, top: -1}
	bottom := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if !agyRule(lines[i]) {
			continue
		}
		if bottom < 0 {
			bottom = i
			continue
		}
		if agyComposer(lines, i, bottom) {
			f.top = i
		}
		break
	}

	// A new rule, including a partial redraw, supersedes every older cue.
	tail := lines[bottom+1:]
	if f.top >= 0 {
		tail = tail[1:] // the composer's own footer
	}
	var pending bool
	f.menu, pending = agyMenu(tail)
	if f.top < 0 || pending || len(tail) > agyExtraFooterRows {
		f.top = -1
		return f
	}
	marker := strings.TrimSpace(lines[f.top+1])
	input := strings.TrimSpace(strings.TrimPrefix(marker, ">"))
	if !agyShortcuts.MatchString(lines[bottom+1]) || strings.EqualFold(input, "Press up to edit queued messages") {
		return f
	}
	for _, line := range lines[bottom+1:] {
		if agyRunning.MatchString(line) || agyQueued.MatchString(line) {
			return f
		}
	}
	f.ready = true
	f.empty = marker == ">"
	for _, line := range lines[f.top+2 : bottom] {
		if strings.TrimSpace(line) != "" {
			f.empty = false
		}
	}
	return f
}

// AntigravityTranscript returns the transcript and composer width. Compact
// complete stale frames in place, keeping a paragraph boundary so a typed
// follow-up cannot become a continuation of the previous answer.
func AntigravityTranscript(content string) (rows []string, width int, ok bool) {
	f := readAntigravityFrame(content)
	if f.top < 0 {
		return nil, 0, false
	}
	lines := f.lines[:f.top]
	rows = lines[:0]
	prev, start := -1, 0
	for i, line := range lines {
		if !agyRule(line) {
			continue
		}
		if agyComposer(lines, prev, i) {
			rows = append(rows, lines[start:prev]...)
			start, prev = agyFooterEnd(lines, i+1), -1
			rows = append(rows, "")
		} else {
			prev = i
		}
	}
	rows = append(rows, lines[start:]...)
	return rows, utf8.RuneCountInString(strings.TrimRight(f.lines[f.top], " \t")), true
}
