package ui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// Issue #3639: a fork stays where forks go today (same level, no extra
// nesting) and is linked to its origin by a cue instead: a small ⑂ on the
// fork's row, "fork of <origin>" in the preview header, and, while either end
// of the link is selected, a highlighted ⑂ on the other end's row. Sorting,
// filtering and the tree are untouched.

// forkGlyph marks a fork's row and, while linked to the selection, its
// origin's row. One terminal cell.
const forkGlyph = "⑂"

// forkOriginDeletedLabel names an origin that is no longer in the deck.
const forkOriginDeletedLabel = "(deleted)"

// forkOriginTitle resolves a fork's origin live by id, so a rename of the
// origin follows and a deleted origin reads as "(deleted)". ok is false for a
// session that is not a fork.
//
// The title is read under the instance lock (the web server renames on its
// own goroutine) and, like the id fallback, is cleaned of escape sequences
// whole: both come from a stored row and go straight to the terminal.
func (h *Home) forkOriginTitle(inst *session.Instance) (title string, ok bool) {
	if inst == nil {
		return "", false
	}
	originID := strings.TrimSpace(inst.ForkedFrom)
	if originID == "" {
		return "", false
	}
	origin := h.forkOrigin(inst)
	if origin == nil {
		return forkOriginDeletedLabel, true
	}
	title = strings.TrimSpace(termtext.CleanField(origin.GetTitleThreadSafe()))
	if title == "" {
		title = strings.TrimSpace(termtext.CleanField(origin.ID))
	}
	return title, true
}

// forkOriginHops bounds the supersession chain forkOrigin follows.
const forkOriginHops = 8

// forkOrigin is the live session a fork came from: the recorded origin, or,
// when that origin was switched to another harness (a new id, the old row
// archived as superseded), the session that replaced it. nil when the fork
// has no origin or the origin is gone, including an origin whose replacement
// is gone: the archived predecessor left behind is not the origin any more.
// The lineage is read under its lock: the switch writes it in the background.
func (h *Home) forkOrigin(inst *session.Instance) *session.Instance {
	if inst == nil {
		return nil
	}
	id := strings.TrimSpace(inst.ForkedFrom)
	if id == "" {
		return nil
	}
	origin := h.getInstanceByID(id)
	for hop := 0; origin != nil && hop < forkOriginHops; hop++ {
		next := strings.TrimSpace(origin.SupersededByThreadSafe())
		if next == "" || next == origin.ID {
			break
		}
		// A replacement that is gone leaves the origin gone. Superseded
		// rows are hidden from the list, so the predecessor's title would
		// name a session the user cannot find.
		origin = h.getInstanceByID(next)
	}
	return origin
}

// forkOriginLine is the preview header line for a fork, "" otherwise.
func (h *Home) forkOriginLine(inst *session.Instance) string {
	title, ok := h.forkOriginTitle(inst)
	if !ok {
		return ""
	}
	return forkGlyph + " fork of " + title
}

// forkLinkedToSelection reports whether inst is the other end of a fork link
// whose one end is selected: the origin of the selected fork, or a fork of
// the selected origin.
func (h *Home) forkLinkedToSelection(inst *session.Instance) bool {
	if inst == nil {
		return false
	}
	sel := h.getSelectedSession()
	if sel == nil || sel.ID == inst.ID {
		return false
	}
	if origin := h.forkOrigin(sel); origin != nil && origin.ID == inst.ID {
		return true
	}
	origin := h.forkOrigin(inst)
	return origin != nil && origin.ID == sel.ID
}

// forkRowBadge is the row cue: a dim ⑂ on every fork, and a highlighted ⑂ on
// whichever row is linked to the selected one (so the origin of a selected
// fork lights up, and the forks of a selected origin do).
func (h *Home) forkRowBadge(inst *session.Instance, selected bool) string {
	isFork := inst != nil && strings.TrimSpace(inst.ForkedFrom) != ""
	linked := !selected && h.forkLinkedToSelection(inst)
	if !isFork && !linked {
		return ""
	}
	style := DimStyle
	switch {
	case selected:
		style = SessionStatusSelStyle
	case linked:
		style = lipgloss.NewStyle().Foreground(ColorYellow).Bold(true)
	}
	return style.Render(" " + forkGlyph)
}
