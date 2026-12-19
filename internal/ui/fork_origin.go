package ui

import (
	"strings"
	"sync/atomic"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// Issue #3639: a fork stays where forks go today (same level, no extra
// nesting) and is linked to its origin by a cue instead: a small ⑂ on the
// fork's row, "fork of <origin>" in the preview header, and, while either end
// of the link is selected, a highlighted ⑂ on the other end's row. Sorting,
// filtering and the tree are untouched.
//
// The origin id is used exactly as stored (no trimming): legacy rows keep
// their ids byte for byte, and the lookup keys on it. Only drawn text is
// cleaned, where it is drawn.

// forkGlyph marks a fork's row and, while linked to the selection, its
// origin's row. One terminal cell.
const forkGlyph = "⑂"

// forkOriginDeletedLabel names an origin that is no longer in the deck.
const forkOriginDeletedLabel = "(deleted)"

// drawnTitle is a session's title as rows draw it, cleaned of escape
// sequences, read without waiting on that session's Instance.mu
// (drawnLabel).
func (h *Home) drawnTitle(inst *session.Instance) string {
	return h.drawnLabel(inst).title
}

// drawnLabel is a session's title, display tool and status as a draw shows
// them, cleaned for the terminal, without waiting on its Instance.mu:
// UpdateStatus holds mu as a writer across tmux calls and a web edit
// (WebMutator.UpdateSession) takes it too, and a reader queued behind either
// would stall View() (#1753). It reads the render snapshot, as the list rows
// do; a session the snapshot has not seen yet (just added) is read only if
// its lock is free right now, else drawn by its cleaned ID with no tool or
// status until the next refresh.
func (h *Home) drawnLabel(inst *session.Instance) overlayLabel {
	if snap := h.getSessionRenderSnapshot(); snap != nil {
		if state, ok := snap[inst.ID]; ok {
			return overlayLabel{title: state.title, tool: termtext.CleanField(state.tool), status: state.status}
		}
	}
	if title, tool, status, ok := inst.TryLabelsThreadSafe(); ok {
		return overlayLabel{title: termtext.CleanField(title), tool: termtext.CleanField(tool), status: status}
	}
	return overlayLabel{title: termtext.CleanField(inst.ID)}
}

// forkOriginTitle resolves a fork's origin live by id, so a rename of the
// origin follows and a deleted origin reads as "(deleted)". ok is false for a
// session that is not a fork. The title comes from the render snapshot
// (drawnTitle), never under the origin's lock; the id fallback is cleaned
// where it is drawn.
func (h *Home) forkOriginTitle(inst *session.Instance) (title string, ok bool) {
	if inst == nil || inst.ForkedFrom == "" {
		return "", false
	}
	origin := h.forkOrigin(inst)
	if origin == nil {
		return forkOriginDeletedLabel, true
	}
	title = strings.TrimSpace(h.drawnTitle(origin))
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
// The lineage is read under archiveMu (not Instance.mu): the switch writes
// it in the background.
func (h *Home) forkOrigin(inst *session.Instance) *session.Instance {
	if inst == nil || inst.ForkedFrom == "" {
		return nil
	}
	origin := h.getInstanceByID(inst.ForkedFrom)
	for hop := 0; origin != nil && hop < forkOriginHops; hop++ {
		next := origin.SupersededByThreadSafe()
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

// forkBadge is one rendered row cue. arg is the same text already boxed for
// the row's fmt.Sprintf, so a fork row costs the frame no allocation.
type forkBadge struct {
	text string
	arg  any
}

// forkBadges are the three row cues, rendered once per theme and color
// profile instead of on every row of every frame.
type forkBadges struct {
	gen              uint64
	profile          termenv.Profile
	dim, sel, linked forkBadge
}

var forkBadgeCache atomic.Pointer[forkBadges]

func newForkBadge(style lipgloss.Style) forkBadge {
	text := style.Render(" " + forkGlyph)
	return forkBadge{text: text, arg: text}
}

// currentForkBadges returns the cues for the current theme and profile.
func currentForkBadges() *forkBadges {
	gen, profile := styleGen.Load(), lipgloss.ColorProfile()
	if c := forkBadgeCache.Load(); c != nil && c.gen == gen && c.profile == profile {
		return c
	}
	c := &forkBadges{
		gen:     gen,
		profile: profile,
		dim:     newForkBadge(DimStyle),
		sel:     newForkBadge(SessionStatusSelStyle),
		linked:  newForkBadge(lipgloss.NewStyle().Foreground(ColorYellow).Bold(true)),
	}
	forkBadgeCache.Store(c)
	return c
}

// emptyForkBadge is the cue of a row that has none.
var emptyForkBadge = forkBadge{arg: ""}

// forkRowBadge is the row cue: a dim ⑂ on every fork, and a highlighted ⑂ on
// whichever row is linked to the selected one (so the origin of a selected
// fork lights up, and the forks of a selected origin do).
func (h *Home) forkRowBadge(inst *session.Instance, selected bool) string {
	return h.forkRowBadgeCue(inst, selected).text
}

// forkRowBadgeCue is forkRowBadge with the text pre-boxed for fmt.
func (h *Home) forkRowBadgeCue(inst *session.Instance, selected bool) forkBadge {
	isFork := inst != nil && inst.ForkedFrom != ""
	linked := !selected && h.forkLinkedToSelection(inst)
	if !isFork && !linked {
		return emptyForkBadge
	}
	c := currentForkBadges()
	switch {
	case selected:
		return c.sel
	case linked:
		return c.linked
	}
	return c.dim
}
