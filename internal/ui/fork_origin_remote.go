package ui

import (
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// Issue #3639 on fleet rows: a remote fork carries the remote's forked_from
// (session.RemoteSessionInfo.ForkedFrom, an ID on that remote). Its row gets
// the same dim ⑂ a local fork gets, and its preview names the origin, looked
// up among the same remote's rows. Remote text is cleaned again here
// (termtext.CleanField) so nothing a remote sent can drive the terminal even
// if a row skipped the sanitizer.

// remoteIsFork reports whether a remote row is a fork.
func remoteIsFork(rs *session.RemoteSessionInfo) bool {
	return rs != nil && strings.TrimSpace(string(rs.ForkedFrom)) != ""
}

// remoteForkRowBadge is the dim ⑂ cue on a remote fork's classic row, ""
// on any other row. The selection-linked highlight of local rows is not
// offered: it needs the origin's row, which may live on another poll.
func remoteForkRowBadge(rs *session.RemoteSessionInfo, selected bool) string {
	if !remoteIsFork(rs) {
		return ""
	}
	style := DimStyle
	if selected {
		style = SessionStatusSelStyle
	}
	return style.Render(" " + forkGlyph)
}

// remoteForkOriginLine is the preview line for a remote fork, "" otherwise:
// "⑂ fork of <origin title>", the origin looked up by id among the rows the
// UI holds for remoteName, "(deleted)" when it is not there.
func (h *Home) remoteForkOriginLine(remoteName string, rs *session.RemoteSessionInfo) string {
	if !remoteIsFork(rs) {
		return ""
	}
	originID := strings.TrimSpace(string(rs.ForkedFrom))
	title := forkOriginDeletedLabel
	h.remoteSessionsMu.RLock()
	for _, other := range h.remoteSessions[remoteName] {
		if other.ID != originID {
			continue
		}
		title = strings.TrimSpace(termtext.CleanField(other.Title))
		if title == "" {
			title = termtext.CleanField(other.ID)
		}
		break
	}
	h.remoteSessionsMu.RUnlock()
	return forkGlyph + " fork of " + title
}
