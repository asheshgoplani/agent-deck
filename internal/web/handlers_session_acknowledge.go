package web

import (
	"net/http"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// sessionAcknowledger is the optional mutator half of POST
// /api/sessions/{id}/acknowledge (#3472). *ui.WebMutator implements it with
// the TUI's own attach write; a mutator without it answers 501.
type sessionAcknowledger interface {
	// AcknowledgeSession marks sessionID seen as of shownAt, the time
	// just before the route read the status it showed as waiting.
	AcknowledgeSession(sessionID string, shownAt time.Time) (bool, error)
}

// SessionAcknowledgeResponse is the body of POST /api/sessions/{id}/acknowledge.
// Acknowledged says whether this visit turned the session seen; a session
// that was not waiting when shown is left alone and reports false.
type SessionAcknowledgeResponse struct {
	SessionID    string `json:"sessionId"`
	Acknowledged bool   `json:"acknowledged"`
}

// handleSessionAcknowledge is POST /api/sessions/{id}/acknowledge: the web
// client calls it when its owner opens a session, the web counterpart of
// attaching in the TUI (waiting -> idle). The caller has already passed
// authorization, the mutations gate, the rate limit and the mutator check.
//
// A read-only server never acks: a viewer who may only watch must not change
// what the owner sees as needing attention. Only a session this server shows
// as waiting is acked, the attach rule, so a running or idle session keeps
// its state; the status is the one GET /api/sessions serves, so in headless
// mode it is the live one, not a stale stored row.
func (s *Server) handleSessionAcknowledge(w http.ResponseWriter, sessionID string) {
	if s.cfg.ReadOnly {
		writeAPIError(w, http.StatusForbidden, ErrCodeReadOnly, "the server is read-only")
		return
	}
	acker, ok := s.mutator.(sessionAcknowledger)
	if !ok {
		writeAPIError(w, http.StatusNotImplemented, ErrCodeNotImplemented, "acknowledge not available")
		return
	}
	// The visit time is taken before the status is read: a Stop received
	// after it is a turn this check did not see, and stays unseen.
	shownAt := time.Now()
	snapshot, err := s.menuData.LoadMenuSnapshot()
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, ErrCodeInternalError, "failed to load session data")
		return
	}
	refreshSnapshotHookStatuses(snapshot, s.hookStatusLoader)
	var shown *MenuSession
	for _, item := range snapshot.Items {
		if item.Type == MenuItemTypeSession && item.Session != nil && item.Session.ID == sessionID {
			shown = item.Session
			break
		}
	}
	if shown == nil {
		writeAPIError(w, http.StatusNotFound, ErrCodeNotFound, "session not found")
		return
	}
	if shown.Status != session.StatusWaiting {
		writeJSON(w, http.StatusOK, SessionAcknowledgeResponse{SessionID: sessionID})
		return
	}
	acked, err := acker.AcknowledgeSession(sessionID, shownAt)
	if err != nil {
		writeSessionMutatorError(w, err)
		return
	}
	if acked {
		s.notifyMenuChanged()
	}
	writeJSON(w, http.StatusOK, SessionAcknowledgeResponse{SessionID: sessionID, Acknowledged: acked})
}
