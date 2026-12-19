package tmux

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// agyBareMarker is the ">" row of a stale composer frame.
var agyBareMarker = regexp.MustCompile(`^[ \t]*>[ \t\x{00a0}]*$`)

// AntigravityTranscript returns the rows above the live composer, with the rows of
// any stale composer frame that inline redraw left in the transcript (rules,
// footers, a bare ">" marker) dropped, and the live composer rule's width in
// columns. ok is false when no live composer is drawn.
func AntigravityTranscript(content string) (rows []string, width int, ok bool) {
	lines := strings.Split(content, "\n")
	top := antigravityComposerTopIndex(lines)
	if top < 0 {
		return nil, 0, false
	}
	rows = make([]string, 0, top)
	for _, line := range lines[:top] {
		if agyStaleFrameRow(line) {
			continue
		}
		rows = append(rows, line)
	}
	return rows, utf8.RuneCountInString(strings.TrimRight(lines[top], " \t")), true
}

// agyStaleFrameRow reports a row of a stale composer frame: a rule, a
// footer or a bare ">" marker. The substring tests keep the regexes off
// ordinary transcript rows.
func agyStaleFrameRow(line string) bool {
	return (strings.Contains(line, "─────") && antigravityRuleLine.MatchString(line)) ||
		(strings.Contains(line, ">") && agyBareMarker.MatchString(line)) ||
		strings.Contains(line, "? for shortcuts")
}

// antigravityComposerTopIndex returns the index of the live composer's top rule:
// the last rule followed by the ">" row, or -1.
func antigravityComposerTopIndex(lines []string) int {
	for i := len(lines) - 2; i >= 0; i-- {
		if antigravityRuleLine.MatchString(lines[i]) && strings.HasPrefix(strings.TrimSpace(lines[i+1]), ">") {
			return i
		}
	}
	return -1
}
