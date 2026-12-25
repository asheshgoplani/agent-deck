package tmux

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// hermesStateIcons stand before Hermes' prompt while something other than a
// message has the input. At rest the row starts with the prompt itself.
var hermesStateIcons = map[string]string{
	"☤": "a turn is running",
	"⚠": "it is waiting for you", "?": "a question is open", "✎": "a question is open",
	"🔐": "it is waiting for you", "🔑": "a question is open", "⚙": "a question is open",
	"●": "it is busy", "◉": "it is busy",
}

var (
	// "▶ 1" in the status row: a /bg task, which can open a question at any
	// time. Processes, "⚙ 1", such as a dev server, and sub-agents, "⛓ 1", ask
	// nothing of their own.
	hermesTasks = regexp.MustCompile(`(?:^|[│·] )\s*▶\x{fe0f}? \d+`)
	// The turn's clock runs ("⏱ 4s"); at rest it is "⏲".
	hermesTurnClock = regexp.MustCompile(`⏱\x{fe0f}? \d`)
)

// HermesHold says why Hermes is not ready for a message now, "" when it is at
// rest: no turn and no /bg task is running and the input box is free.
// content must be ANSI-stripped.
func HermesHold(content string) string {
	status, row, ok := hermesInputRow(content)
	if !ok {
		return "its input row is not on the screen"
	}
	first, _, _ := strings.Cut(strings.TrimSpace(strings.ReplaceAll(row, "\u00a0", " ")), " ")
	first = strings.TrimSuffix(first, "\ufe0f")
	if why := hermesStateIcons[first]; why != "" {
		return why
	}
	if r := []rune(first); len(r) == 1 && r[0] >= 0x2800 && r[0] <= 0x28ff {
		return "a command is running"
	}
	switch {
	case hermesTurnClock.MatchString(status):
		return "a turn is running"
	case hermesTasks.MatchString(status):
		return "a background task is running"
	}
	return ""
}

// hermesInputRow returns the status row above Hermes' input box and the box's
// first row. A pane below 64 columns has no rule under the box; a menu of
// commands or files may stand under it.
func hermesInputRow(content string) (status, row string, ok bool) {
	status, rows, _ := hermesInputRows(content)
	if len(rows) == 0 {
		return "", "", false
	}
	return status, rows[0], true
}

// HermesInputRows returns the rows of Hermes' input box, and under is whether
// a rule closes it: without one, a menu may follow in the same rows. Below 64
// columns Hermes draws none. The text itself can hold such lines, so the last
// one is the box's.
func HermesInputRows(content string) (rows []string, under bool) {
	_, rows, width := hermesInputRows(content)
	for i := len(rows) - 1; i >= 0 && width >= 64; i-- {
		if isPiComposerRule(rows[i]) {
			return rows[:i], true
		}
	}
	return rows, false
}

// hermesInputRows are the rows from the first of the input box to the end;
// width is that of the rule above them.
func hermesInputRows(content string) (status string, rows []string, width int) {
	lines := strings.Split(strings.TrimRight(content, " \t\r\n"), "\n")
	last := len(lines) - 1
	upper := -1
	for i := last - 1; i >= 0 && last-i <= 32; i-- {
		if !isPiComposerRule(lines[i]) {
			continue
		}
		if i > 0 && strings.Contains(lines[i-1], "☤ ") {
			return lines[i-1], lines[i+1:], utf8.RuneCountInString(strings.TrimSpace(lines[i]))
		}
		if upper < 0 || upper-i <= 12 {
			upper = i
		}
	}
	if upper < 0 {
		return "", nil, 0
	}
	// The status row is switched off.
	return "", lines[upper+1:], utf8.RuneCountInString(strings.TrimSpace(lines[upper]))
}
