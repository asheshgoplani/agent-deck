package tmux

import (
	"regexp"
	"strings"

	"github.com/mattn/go-runewidth"
)

// piBusyPatternContent blanks complete fenced examples while preserving line
// positions in the original 25-line tail window. An unmatched fence is left intact:
// a streaming answer must not hide the live interrupt bar beneath it.
func piBusyPatternContent(content string) string {
	if !strings.Contains(content, "```") && !strings.Contains(content, "~~~") {
		return strings.Join(lastNLines(content, 25), "\n")
	}
	lines := lastNLines(content, strings.Count(content, "\n")+1)
	start, fence := -1, ""
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if start >= 0 {
			if strings.TrimRight(trimmed, fence[:1]) == "" && len(trimmed) >= len(fence) {
				for j := start; j <= i; j++ {
					lines[j] = ""
				}
				start, fence = -1, ""
			}
			continue
		}
		if !strings.HasPrefix(trimmed, "```") && !strings.HasPrefix(trimmed, "~~~") {
			continue
		}
		n := 0
		for n < len(trimmed) && trimmed[n] == trimmed[0] {
			n++
		}
		if trimmed[0] == '`' && strings.Contains(trimmed[n:], "`") {
			continue
		}
		start, fence = i, trimmed[:n]
	}
	return strings.Join(lines[max(0, len(lines)-25):], "\n")
}

// piLiveSpinnerContent blanks pi "── ⠴ Working ──" banners that are no longer
// at pi's live banner position, so the spinner scan reads only the live one
// (issue #2948).
//
// pi draws the live banner as the top border of its composer box: the banner,
// the draft lines, then the composer's bottom rule, with only widgets and the
// footer under it. When a turn ends the banner becomes a plain rule again. A
// banner with a complete composer box (two plain rule lines) still below it
// is therefore residue the redraw missed, not a running turn. A frame with no
// composer box below the banner keeps the old whole-frame reading, and a
// spinner that is not in the banner form (legacy "⠴ Working" status line) is
// left alone.
func piLiveSpinnerContent(content string, spinnerChars []string) string {
	lines := strings.Split(content, "\n")
	rulesBelow := 0
	changed := false
	for i := len(lines) - 1; i >= 0; i-- {
		if isPiComposerRule(lines[i]) {
			rulesBelow++
			continue
		}
		if rulesBelow >= 2 && isPiWorkingBanner(lines[i], spinnerChars) {
			lines[i] = ""
			changed = true
		}
	}
	if !changed {
		return content
	}
	return strings.Join(lines, "\n")
}

// isPiComposerRule reports whether line is a plain horizontal rule, the shape
// of pi's composer borders when no banner sits on them.
func isPiComposerRule(line string) bool {
	trimmed := strings.TrimSpace(line)
	n := 0
	for _, r := range trimmed {
		if r != '─' && r != '━' && r != '═' {
			return false
		}
		n++
	}
	return n >= 8
}

// isPiWorkingBanner reports whether line is pi's banner form: a short
// horizontal rule followed by a spinner glyph ("── ⠴ Working ──").
func isPiWorkingBanner(line string, spinnerChars []string) bool {
	for _, ch := range spinnerChars {
		idx := strings.Index(line, ch)
		if idx < 0 {
			continue
		}
		if isHorizontalRuleBannerPrefix(strings.TrimSpace(line[:idx])) {
			return true
		}
	}
	return false
}

// piComposerBoxVisible reports whether the frame ends with pi's editor box:
// a horizontal-rule border, 1..12 input lines, another rule, with the lower
// rule among the last 8 non-blank lines (pi's footer and widgets draw under
// it). It keys on the editor's shape, not on footer text, so it holds when an
// extension such as pi-powerline-footer replaces pi's footer and editor
// (#3098). Only the overdue startup probe uses it; normal waiting/active
// classification is unchanged.
func piComposerBoxVisible(content string) bool {
	lines, _ := piComposerLines(content)
	end := len(lines) - 1
	for end >= 0 && strings.TrimSpace(lines[end]) == "" {
		end--
	}
	nonBlank := 0
	for lower := end; lower > 0 && nonBlank < 8; lower-- {
		if strings.TrimSpace(lines[lower]) == "" {
			continue
		}
		nonBlank++
		if !isPiComposerBorder(lines[lower]) {
			continue
		}
		for upper := lower - 1; upper >= 0 && lower-upper-1 <= 12; upper-- {
			// An adjacent rule (no line between) does not end the search:
			// it can be a draft line that is itself a rule.
			if isPiComposerBorder(lines[upper]) && lower-upper-1 >= 1 {
				return true
			}
		}
	}
	return false
}

// isPiComposerBorder reports whether line is a border of pi's editor box: a
// plain rule (isPiComposerRule), or a rule carrying the editor's scroll
// marker, stock "─── ↑ 3 more ───" or powerline "↑─────".
func isPiComposerBorder(line string) bool {
	trimmed := strings.TrimSpace(line)
	if isPiComposerRule(trimmed) {
		return true
	}
	for _, arrow := range []string{"↑", "↓"} {
		before, after, ok := strings.Cut(trimmed, arrow)
		if !ok {
			continue
		}
		after = strings.TrimLeft(after, " ")
		if digits := strings.TrimLeft(after, "0123456789"); len(digits) < len(after) {
			rest, ok := strings.CutPrefix(digits, " more")
			if !ok {
				return false
			}
			after = rest
		}
		return isPiComposerRule(strings.TrimSpace(before) + strings.TrimSpace(after))
	}
	return false
}

// piComposerLines removes a right-hand extension's divider only from a
// complete editor box (#3814). Every row must end at the same display cell.
// Never discard sidebar text or fall back to an older box under an incomplete
// redraw. Leave the original capture intact for approval and spinner checks.
func piComposerLines(content string) ([]string, bool) {
	lines := strings.Split(content, "\n")
	if !strings.Contains(content, "│") {
		return lines, false
	}
	for lower := len(lines) - 1; lower >= 0; lower-- {
		line := lines[lower]
		if isPiComposerBorder(line) {
			return lines, false
		}
		border, _, ok := strings.Cut(line, "│")
		if !ok {
			continue
		}
		if !isPiComposerBorder(border) {
			return nil, false
		}
		width := runewidth.StringWidth(border)
		for i := lower; i >= 0; i-- {
			body, ok := strings.CutSuffix(strings.TrimRight(lines[i], " "), "│")
			if !ok || strings.ContainsAny(body, "│\t") || runewidth.StringWidth(body) != width {
				return nil, false
			}
			lines[i] = body
			if !isPiComposerBorder(body) {
				continue
			}
			// A divided editor has no independent way to verify hidden text.
			if !isPiComposerRule(body) || strings.TrimSpace(body) != body {
				return nil, false
			}
			if i == lower {
				continue
			}
			if i == lower-1 {
				return nil, false
			}
			// A third rule could be a line of a draft, leaving only
			// its suffix visible between the two most recent rules.
			if i > 0 && strings.Contains(lines[i-1], "│") {
				return nil, false // clipped editor with an aligned draft above a rule
			}
			for _, above := range lines[:i] {
				left, _, _ := strings.Cut(above, "│")
				if isPiComposerBorder(left) && (!isPiComposerRule(left) || runewidth.StringWidth(left) >= width) {
					return nil, false
				}
			}
			return lines[i:], true
		}
		return nil, false
	}
	return lines, false
}

// A partial redraw may leave a previous editor above the current draft.
// Accept only a bare editor or Pi's path and usage footer for input.
var piUsageRow = regexp.MustCompile(`^(?:↑[\d.]+[kMG]?\s+↓[\d.]+[kMG]?|\d+(?:\.\d+)?%/\d+(?:\.\d+)?[kMG]?\s+\(auto\))(?:\s|$)`)

var piAgentWidget = regexp.MustCompile(`^[0-9]+ active agents? · Async runs [0-9]+/(?:∞|[0-9]+)$`)

func piInputFooter(tail []string, afterEnter bool) bool {
	if afterEnter && len(tail) == 1 && piPathRow(tail[0]) {
		return true
	}
	if len(tail) == 3 && piAgentWidget.MatchString(strings.TrimSpace(tail[0])) {
		tail = tail[1:]
	}
	if len(tail) == 0 {
		return true
	}
	if len(tail) > 2 || !piUsageRow.MatchString(strings.TrimSpace(tail[len(tail)-1])) {
		return false
	}
	if len(tail) == 1 {
		return true
	}
	return piPathRow(tail[0])
}

func piPathRow(row string) bool {
	path := strings.TrimSpace(row)
	return strings.HasPrefix(path, "/") || strings.HasPrefix(path, "~/") || path == "~" || strings.HasPrefix(path, "~ • ")
}

// PiInputRows returns the full visible input, including any rule-like
// draft lines. A matching suffix cannot establish ownership of a paste.
// Content must be ANSI-stripped.
func PiInputRows(content string) (rows []string, scrolled, ok bool) {
	rows, scrolled, _, ok = PiInputFrame(content)
	return rows, scrolled, ok
}

// PiInputFrame also reports whether the editor itself has a divider.
// Table borders elsewhere in the capture do not change prompt handling.
func PiInputFrame(content string) (rows []string, scrolled, divided, ok bool) {
	return piInputFrame(content, false)
}

// PiPostEnterRows looks for evidence of an unsent draft even when only
// the path footer is visible. Never use it to authorize typing or Enter.
func PiPostEnterRows(content string) ([]string, bool) {
	rows, _, _, ok := piInputFrame(content, true)
	return rows, ok
}

func piInputFrame(content string, afterEnter bool) (rows []string, scrolled, divided, ok bool) {
	lines, divided := piComposerLines(strings.TrimRight(content, " \n"))
	for lower := len(lines) - 1; lower >= 2; lower-- {
		if !isPiComposerBorder(lines[lower]) {
			continue
		}
		if !piInputFooter(lines[lower+1:], afterEnter) {
			return nil, false, false, false
		}
		// Use the outer boundary. A nearer rule may itself be draft text.
		width := runewidth.StringWidth(lines[lower])
		for upper, line := range lines[:lower-1] {
			left, _, decorated := strings.Cut(line, "│")
			if !isPiComposerBorder(left) {
				continue
			}
			if runewidth.StringWidth(left) < width && isPiComposerRule(left) {
				continue
			}
			if decorated {
				return nil, false, false, false
			}
			return lines[upper+1 : lower], strings.ContainsAny(line+lines[lower], "↑↓"), divided, true
		}
		return nil, false, false, false
	}
	return nil, false, false, false
}

// PiInputHolds checks the entire visible input, never a matching suffix.
func PiInputHolds(content string, is func(rows []string) bool) bool {
	rows, _, ok := PiInputRows(content)
	return ok && is(rows)
}

// PiEditorBody applies the same redraw checks as the send gate.
// A scrolled or oversized editor cannot establish a complete draft.
func PiEditorBody(content string) ([]string, bool) {
	rows, scrolled, ok := PiInputRows(content)
	if !ok || scrolled || len(rows) > 12 {
		return nil, false
	}
	return rows, true
}
