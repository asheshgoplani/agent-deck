package tmux

import (
	"regexp"
	"strings"
)

// Issue #3624: an Antigravity (agy) session had no substate. Its pane says
// two things the coarse status cannot:
//
//   - interactive-menu: a sign-in, workspace-trust or first-run menu is on
//     screen (antigravityMenuRow). The session is blocked on the operator,
//     and Enter there picks a row (it can grant workspace trust), so it is
//     never idle.
//   - idle-at-empty-prompt: the ready composer is drawn (HasPrompt: the
//     "? for shortcuts" footer under the ruled composer, no busy or queued
//     cue, no menu below it) and the composer holds no draft.
//
// Anything else, including a running turn and a typed draft, is
// SubstateNone. The checks read only the live frame at the bottom of the
// pane: rows above the composer are transcript text and may quote any of
// these strings.

// antigravityRuleLine matches one of the horizontal rules that frame the
// composer.
var antigravityRuleLine = regexp.MustCompile(`^[ \t]*─{5,}[ \t]*$`)

// antigravityMenuTailRows bounds how far up from the bottom of the pane a
// menu row is looked for. agy's menus are a question and a few options.
const antigravityMenuTailRows = 12

// ClassifyAntigravitySubstate is the antigravity arm of ClassifySubstate.
// The session layer also calls it for an Antigravity-compatible session
// whose launch command does not name agy (a wrapper), where the pane's tool
// cannot be inferred from the command.
func ClassifyAntigravitySubstate(content string) Substate {
	content = StripANSI(content)
	if AntigravityMenuOpen(content) {
		return SubstateInteractiveMenu
	}
	if antigravityComposerEmpty(content) && NewPromptDetector("antigravity").HasPrompt(content) {
		return SubstateIdleAtEmptyPrompt
	}
	return SubstateNone
}

// AntigravityMenuOpen reports whether an agy pane shows a sign-in,
// workspace-trust or first-run menu: a menu row near the bottom with no
// composer frame drawn after it and a menu's option rows under it
// (antigravityMenuShaped), or a menu row below a stale composer's footer
// (antigravityMenuAfterFooter). A menu row followed by a composer
// rule or footer is transcript text or a menu already answered.
func AntigravityMenuOpen(content string) bool {
	content = StripANSI(content)
	if antigravityMenuAfterFooter(content) {
		return true
	}
	tail := recentTailLines(content, antigravityMenuTailRows)
	menuAt := -1
	for i, line := range tail {
		if antigravityMenuRow.MatchString(line) {
			menuAt = i
		}
	}
	if menuAt < 0 {
		return false
	}
	for _, line := range tail[menuAt+1:] {
		if antigravityRuleLine.MatchString(line) || strings.Contains(line, "? for shortcuts") {
			return false
		}
	}
	return antigravityMenuShaped(tail, menuAt)
}

// antigravityMenuCursor is a menu's selected option: a selection cursor
// before the option text ("> 1. Yes", "❯ Dark").
var antigravityMenuCursor = regexp.MustCompile(`^[ \t]*[>❯›▸][ \t\x{00a0}]*\S`)

// antigravityMenuShaped reports whether the rows from the cue at menuAt on
// have a menu's structure: a selected option row (the cue row itself, as in
// "> 1. Google OAuth", or a later one) and at least one more option row. A
// reply that only mentions a cue ("the rendering mode is inline") is prose,
// not a menu (#3629 review S5).
func antigravityMenuShaped(tail []string, menuAt int) bool {
	cursor, options := false, 0
	for i, line := range tail[menuAt:] {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if antigravityMenuCursor.MatchString(line) {
			cursor = true
			options++
		} else if i > 0 {
			options++
		}
	}
	return cursor && options >= 2
}

// antigravityComposerEmpty reports whether the composer above the last
// "? for shortcuts" footer holds nothing but its ">" marker. The footer must
// sit right under the composer's bottom rule, as antigravityReadyFooter
// requires; a multi-line or typed draft is not empty.
func antigravityComposerEmpty(content string) bool {
	lines := strings.Split(content, "\n")
	foot := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.Contains(lines[i], "? for shortcuts") {
			foot = i
			break
		}
	}
	if foot < 2 || !antigravityRuleLine.MatchString(lines[foot-1]) {
		return false
	}
	top := -1
	for i := foot - 2; i >= 0 && i >= foot-2-antigravityMenuTailRows; i-- {
		if antigravityRuleLine.MatchString(lines[i]) {
			top = i
			break
		}
	}
	if top < 0 {
		return false
	}
	marker := ""
	for _, line := range lines[top+1 : foot-1] {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if marker != "" {
			return false // a second composer row: a multi-line draft
		}
		marker = line
	}
	// TrimSpace also drops the NBSP agy can draw after the marker.
	return strings.TrimSpace(marker) == ">"
}
