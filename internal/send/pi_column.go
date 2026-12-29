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
	if !ok || len([]rune(border)) < 16 || strings.Trim(border, "─") != "" {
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
