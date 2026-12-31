package tmux

import (
	"regexp"
	"strings"
)

// hasPiPrompt reads the editor rather than the final pane row: Pi's stock
// footer and extensions such as pi-powerline-footer render below the input.
// Questions replace the editor, so only an empty box is safe before typing.
func (d *PromptDetector) hasPiPrompt(content string) bool {
	content = StripANSI(content)
	s := &Session{Command: "pi"}
	if s.hasBusyIndicator(content) {
		return false
	}
	lines := strings.Split(strings.TrimSpace(content), "\n")
	if strings.TrimSpace(lines[len(lines)-1]) == "pi>" {
		return true // legacy Pi prompt, before the bordered editor
	}
	_, ok := PiEditorBody(content)
	return ok && PiInputEmpty(content)
}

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
	lines := strings.Split(content, "\n")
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

// piTitledBorder is a border with a banner on it ("── ⠴ Working ──").
var piTitledBorder = regexp.MustCompile(`^──+ \S.* ──+$`)

// PiInputRows returns the rows between the last two borders of a pi screen,
// however many: pi draws its input box there, and each of its questions and
// lists in place of the box. ok is false when the screen does not end with
// such a pair, as when a question is taller than the window. scrolled reports
// a box that shows only a part of its text ("─── ↑ 3 more ───"). content must
// be ANSI-stripped.
func PiInputRows(content string) (rows []string, scrolled, ok bool) {
	piInputBoxes(content, func(r []string, s bool, _ string) bool {
		rows, scrolled, ok = r, s, true
		return true
	})
	return rows, scrolled, ok
}

// PiInputEmpty reports an unscrolled, empty editor (or one extension marker).
// A second same-width top within the editor's 12-row bound makes the empty
// candidate ambiguous: an interior draft rule may hide text above it. Refuse
// that frame before typing. Wider Powerline header rules are separate panels.
// content must be ANSI-stripped.
func PiInputEmpty(content string) bool {
	empty, width := false, 0
	piInputBoxes(content, func(rows []string, scrolled bool, top string) bool {
		if len(rows) > 12 {
			return true
		}
		if width == 0 {
			if scrolled {
				return true
			}
			switch strings.TrimSpace(strings.Join(rows, "\n")) {
			case "", ">", "❯":
				empty = true
				width = len([]rune(strings.TrimSpace(top)))
				return false // check for another plausible editor top
			default:
				return true
			}
		}
		if scrolled || len([]rune(strings.TrimSpace(top))) == width {
			empty = false
			return true
		}
		return false
	})
	return empty
}

// PiInputHolds reports whether is accepts the rows of pi's input box. A typed
// text can have a line that looks like a border, so every upper border counts.
func PiInputHolds(content string, is func(rows []string) bool) bool {
	return piInputBoxes(content, func(rows []string, _ bool, _ string) bool { return is(rows) })
}

// piInputBoxes calls yield with the rows between the last border and each
// border above it, from the nearest on, until it returns true.
func piInputBoxes(content string, yield func(rows []string, scrolled bool, top string) bool) bool {
	lines := strings.Split(strings.TrimRight(content, " \n"), "\n")
	nonBlank := 0
	for lower := len(lines) - 1; lower > 0 && nonBlank < 16; lower-- {
		if strings.TrimSpace(lines[lower]) == "" {
			continue
		}
		nonBlank++
		if !isPiComposerBorder(lines[lower]) {
			continue
		}
		found := false
		for upper := lower - 2; upper >= 0; upper-- {
			if isPiComposerBorder(lines[upper]) || piTitledBorder.MatchString(strings.TrimSpace(lines[upper])) {
				found = true
				if yield(lines[upper+1:lower], strings.ContainsAny(lines[upper]+lines[lower], "↑↓"), lines[upper]) {
					return true
				}
			}
		}
		if found {
			return false
		}
	}
	return false
}

// PiEditorBody returns the rows inside pi's editor box (piComposerBoxVisible's
// shape: two editor borders, 1..12 rows between them, the lower border among
// the last 8 non-blank lines) and whether such a box is on screen. The
// bottom-most box wins. content must be ANSI-stripped.
func PiEditorBody(content string) ([]string, bool) {
	lines := strings.Split(content, "\n")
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
			if isPiComposerBorder(lines[upper]) && lower-upper-1 >= 1 {
				return lines[upper+1 : lower], true
			}
		}
	}
	return nil, false
}
