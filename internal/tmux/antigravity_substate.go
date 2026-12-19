package tmux

import (
	"regexp"
	"strings"
)

// ClassifyAntigravitySubstate also serves compatible wrappers whose launch
// command cannot be recognized as agy. A draft can accept more keystrokes
// but only an empty, ready input is idle.
func ClassifyAntigravitySubstate(content string) Substate {
	f := readAntigravityFrame(content)
	if f.menu {
		return SubstateInteractiveMenu
	}
	if f.empty {
		return SubstateIdleAtEmptyPrompt
	}
	return SubstateNone
}

// AntigravityMenuOpen reports a live selection menu blocking the operator.
func AntigravityMenuOpen(content string) bool {
	return readAntigravityFrame(content).menu
}

const (
	agyMenuHeading = `Trust this folder\?|Do you trust the contents of this project\?|Select login method:|(?:(?:Choose|Select) (?:your |a )?(?:colou?r scheme|rendering mode)|Rendering mode\b)[:?]?`
	agyOAuth       = `\d+\. Google OAuth\b`
	agyCursors     = ">❯›▸▶"
)

var (
	agyMenuCue     = regexp.MustCompile(`(?i)(?:` + agyMenuHeading + "|" + agyOAuth + ")")
	agyMenuTitle   = regexp.MustCompile(`(?i)^(?:` + agyMenuHeading + ")$")
	agyMenuCursor  = regexp.MustCompile(`^[` + agyCursors + `][ \t\x{00a0}]*\S`)
	agyMenuNumber  = regexp.MustCompile(`^\d+\.\s+\S`)
	agyLoginOption = regexp.MustCompile(`(?i)^` + agyOAuth)
	agyMenuHelp    = regexp.MustCompile(`(?i)(?:\b(?:enter|esc(?:ape)?|space|tab|arrows?|arrow keys)|↑/?↓)\s+to\s+\w+`)
)

// agyMenu distinguishes an actionable menu from a possible menu still
// drawing. Either blocks sending. Only a selected row and a sibling option
// under the same title warrant interactive-menu. In a clipped login menu
// the OAuth option can identify the menu, but it is still an option.
func agyMenu(tail []string) (open, pending bool) {
	const menuRows = 12
	tail = tail[max(0, len(tail)-menuRows):]
	inMenu := false
	options, cursors := 0, 0
	for _, line := range tail {
		text := strings.TrimSpace(line)
		if text == "" {
			continue
		}
		selected := agyMenuCursor.MatchString(text)
		if agyMenuCue.MatchString(text) || selected {
			pending = true
		}
		if agyMenuTitle.MatchString(text) {
			inMenu = true
			options, cursors = 0, 0
			continue
		}
		if !inMenu && agyLoginOption.MatchString(strings.TrimLeft(text, agyCursors+" \t\u00a0")) {
			inMenu = true
		}
		// Keyboard instructions can be indented just like unnumbered
		// options. Keep the pending flag while the menu is still drawing.
		if !inMenu || agyMenuHelp.MatchString(text) || agyShortcuts.MatchString(text) {
			continue
		}
		if selected {
			cursors++
		}
		if selected || agyMenuNumber.MatchString(text) || strings.HasPrefix(line, "  ") {
			options++
		}
	}
	return cursors == 1 && options >= 2, pending
}
