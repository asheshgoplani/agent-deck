package ui

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Removing a remote session from the registry succeeds, so the footer must show
// a success notice (check mark) like deleted/closed/archived do — not the error
// row (warning sign, plus a ui_error line in debug.log for something that
// worked).
func TestRemoteSessionRemoveSuccessIsANotice(t *testing.T) {
	home := newTestHomeWithItems(20, 10, nil)
	home.remoteSessions = map[string][]session.RemoteSessionInfo{
		"box": {remoteInfo("box", "s1", "dropped", "stopped")},
	}
	home.setRemotePending("s1", "removing…")

	model, _ := home.Update(remoteSessionRemovedMsg{
		remoteName: "box",
		sessionID:  "s1",
		title:      "dropped",
	})
	h := model.(*Home)

	if h.err == nil {
		t.Fatal("a completed remove must leave a footer message")
	}
	if !isFooterNotice(h.err) {
		t.Fatalf("a successful remove is drawn as an error: %q", h.err.Error())
	}
	if !strings.Contains(h.err.Error(), "removed 'dropped'") {
		t.Fatalf("notice does not name the session: %q", h.err.Error())
	}
}

// A refused remove is still a real error.
func TestRemoteSessionRemoveFailureStaysAnError(t *testing.T) {
	home := newTestHomeWithItems(20, 10, nil)
	home.remoteSessions = map[string][]session.RemoteSessionInfo{
		"box": {remoteInfo("box", "s1", "busy", "running")},
	}
	home.setRemotePending("s1", "removing…")

	model, _ := home.Update(remoteSessionRemovedMsg{
		remoteName: "box",
		sessionID:  "s1",
		title:      "busy",
		err:        errTest,
	})
	h := model.(*Home)

	if h.err == nil || isFooterNotice(h.err) || !strings.Contains(h.err.Error(), "failed to remove") {
		t.Fatalf("a refused remove must stay an error, got %v", h.err)
	}
}
