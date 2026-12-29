package send

import (
	"regexp"
	"strings"

	"github.com/mattn/go-runewidth"
)

var piScrollRule = regexp.MustCompile(`^[─━═ ]*[↑↓].*[─━═]$`)
var piColumnUsage = regexp.MustCompile(`^(?:↑[\d.]+[kMG]?\s+↓[\d.]+[kMG]?|\d+(?:\.\d+)?%/\d+(?:\.\d+)?[kMG]?\s+\(auto\))(?:\s|$)`)

// piColumn reads a complete, aligned editor only after the stock reader
// found no box. Do not strip the divider from the approval check.
func piColumn(content string, after bool) ([]string, bool) {
	lines := strings.Split(strings.TrimRight(content, " \n"), "\n")
	bottom := len(lines) - 3
	usage := piColumnUsage.MatchString(strings.TrimRight(lines[len(lines)-1], " │"))
	if after && !usage {
		bottom++
	}
	if bottom < 2 {
		return nil, false
	}
	cut := func(line string) (string, bool) {
		left, ok := strings.CutSuffix(strings.TrimRight(line, " "), "│")
		return left, ok && !strings.ContainsAny(left, "│\t")
	}
	border, ok := cut(lines[bottom])
	if !ok || len([]rune(border)) < 8 || strings.Trim(border, "─") != "" {
		return nil, false
	}
	width := runewidth.StringWidth(border)
	for i := bottom + 1; i < len(lines); i++ {
		if strings.Contains(lines[i], "│") {
			body, ok := cut(lines[i])
			if !ok || runewidth.StringWidth(body) != width {
				return nil, false
			}
			lines[i] = body
		}
	}
	path := strings.TrimSpace(lines[bottom+1])
	if !(strings.HasPrefix(path, "/") || strings.HasPrefix(path, "~/") || path == "~") || !usage && !after {
		return nil, false
	}
	for i := bottom - 1; i >= 0 && bottom-i <= 13; i-- {
		body, ok := cut(lines[i])
		if !ok || runewidth.StringWidth(body) != width {
			return nil, false
		}
		if body == border {
			if i == bottom-1 || i > 0 && strings.Contains(lines[i-1], "│") {
				return nil, false
			}
			for _, line := range lines[:i] {
				rule := strings.TrimSpace(line)
				if strings.Trim(rule, "─━═") == "" && runewidth.StringWidth(rule) >= width ||
					strings.Contains(line, "─│") || piScrollRule.MatchString(rule) {
					return nil, false
				}
			}
			return lines[i+1 : bottom], true
		}
		lines[i] = strings.TrimRight(body, " ")
	}
	return nil, false
}

func piColumnTakes(content string, own *ownText) (bool, bool) {
	rows, ok := piColumn(content, false)
	if !ok {
		return false, false
	}
	if own == nil {
		return len(rows) == 1 && rows[0] == "", false
	}
	if !own.piDivided || piPasteMarker.MatchString(squash(strings.Join(rows, ""))) {
		return false, false
	}
	// Keep interior spaces exact. At a row boundary Pi can wrap a word,
	// consume a space, or pad a hard line break to the edge of the column.
	rest := own.text
	for i, row := range rows {
		if i > 0 {
			rest = strings.TrimPrefix(strings.TrimLeft(rest, " "), "\n")
		}
		var match bool
		rest, match = strings.CutPrefix(rest, row)
		if !match {
			return false, false
		}
	}
	return strings.TrimRight(rest, " ") == "", strings.TrimRight(rest, " ") != ""
}

// A stale plain box cannot authorize input across a partial column redraw.
func piMixedFrame(content string) bool {
	lines := strings.Split(strings.TrimRight(content, " \n"), "\n")
	// A divider in earlier chat does not invalidate a plain box.
	rules := 0
	for i := len(lines) - 1; i >= 0; i-- {
		s := strings.TrimSpace(lines[i])
		if len([]rune(s)) >= 8 && (strings.Trim(s, "─━═") == "" || piScrollRule.MatchString(s)) {
			rules++
			continue
		}
		if rules >= 2 && !strings.Contains(s, "│") {
			break
		}
		left, _, divided := strings.Cut(s, "│")
		border := divided && len([]rune(left)) >= 8 && strings.Trim(left, "─") == ""
		if border && (rules == 0 || rules >= 2 && strings.Contains(lines[i+1], "│")) ||
			rules == 0 && strings.HasSuffix(s, "  │") && !piColumnUsage.MatchString(s) {
			return true
		}
	}
	return false
}
