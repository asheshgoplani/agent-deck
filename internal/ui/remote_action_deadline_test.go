package ui

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// A remote delete whose local deadline expired must not be reported as a
// failure. The runner never cuts a mutating verb off remotely at the deadline
// (internal/session/ssh.go), so the remote may already have killed the
// process — and, on a slow host, the row may be gone a moment later. Reporting
// "failed to delete" here is what made a delete that was still in flight look
// like a bug in the session manager; the refreshed listing is the truth.
func TestRemoteDeleteDeadlineIsAmbiguousNotFailure(t *testing.T) {
	home := newTestHomeWithItems(20, 10, nil)
	home.remoteSessions = map[string][]session.RemoteSessionInfo{
		"box": {remoteInfo("box", "s1", "stuck", "waiting")},
	}
	home.setRemotePending("s1", "deleting…")

	// The error shape runExec returns when ctx expires: the ctx error wrapped
	// with %w after "ssh command failed: ".
	err := fmt.Errorf("ssh command failed: %w: %s", context.DeadlineExceeded, "")

	model, cmd := home.Update(remoteSessionDeletedMsg{
		remoteName: "box",
		sessionID:  "s1",
		title:      "stuck",
		err:        err,
	})
	h := model.(*Home)

	if cmd == nil {
		t.Fatal("a timed-out delete must refresh the listing, not just report an error")
	}
	if h.err == nil {
		t.Fatal("a timed-out delete must say something in the footer")
	}
	if strings.Contains(h.err.Error(), "failed to delete") {
		t.Fatalf("footer claims a failure: %q", h.err.Error())
	}
	if got := remoteTitles(h, "box"); len(got) != 1 || got[0] != "stuck" {
		t.Fatalf("a timed-out delete must keep the row until the listing says otherwise; got %v", got)
	}
	if pending := h.remotePending["s1"]; pending != "" {
		t.Fatalf("the pending label must be cleared, got %q", pending)
	}
}

// The same path must still report a real refusal as a failure: a session the
// remote declined to remove is not ambiguous.
func TestRemoteDeleteRefusalStillReportsFailure(t *testing.T) {
	home := newTestHomeWithItems(20, 10, nil)
	home.remoteSessions = map[string][]session.RemoteSessionInfo{
		"box": {remoteInfo("box", "s1", "busy", "running")},
	}
	home.setRemotePending("s1", "deleting…")

	err := fmt.Errorf("ssh command failed: exit status 1: session 'busy' may still be working")

	model, _ := home.Update(remoteSessionDeletedMsg{
		remoteName: "box",
		sessionID:  "s1",
		title:      "busy",
		err:        err,
	})
	h := model.(*Home)

	if h.err == nil || !strings.Contains(h.err.Error(), "failed to delete") {
		t.Fatalf("a refused delete must be reported as a failure, got %v", h.err)
	}
	if got := remoteTitles(h, "box"); len(got) != 1 || got[0] != "busy" {
		t.Fatalf("a refused delete must keep the row; got %v", got)
	}
}
