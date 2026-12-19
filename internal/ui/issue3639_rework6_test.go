package ui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Sixth rework of #3639. The review's probes are kept as written in
// review_3639_followup_test.go and review_3639_draw_safety_test.go.

// A web PATCH of a session's tool or command (WebMutator.UpdateSession) runs
// on its own goroutine while the TUI fills an overlay. The overlay's capture
// for a session the render snapshot lacks (TryLabelsThreadSafe) reads Tool
// and Command under the session's read lock, so the web write must take the
// session's write lock. Clean under -race.
func TestIssue3639_OverlayCaptureDuringWebToolEdit(t *testing.T) {
	for _, overlay := range []string{"search", "picker"} {
		t.Run(overlay, func(t *testing.T) {
			// Fresh IDs per subtest: the web edit saves to the test store.
			origin := session.NewInstanceWithGroupAndTool("experiment base", "/tmp/exp", "lab", "claude")
			other := session.NewInstanceWithGroupAndTool("unrelated", "/tmp/other", "lab", "claude")
			h := homeWithSessions(t, origin, other)
			t.Cleanup(h.cancel)
			m := NewWebMutator(h)
			// No snapshot refresh: every fill captures from the sessions.
			ready, done := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(done)
				<-ready
				for i := range 40 {
					tool := "opencode2"
					if i%2 == 1 {
						tool = "codex"
					}
					if _, _, err := m.UpdateSession(other.ID, map[string]string{session.FieldTool: tool}); err != nil {
						t.Errorf("web tool edit: %v", err)
						return
					}
					if _, _, err := m.UpdateSession(other.ID, map[string]string{session.FieldCommand: "cmd-" + tool}); err != nil {
						t.Errorf("web command edit: %v", err)
						return
					}
				}
			}()
			close(ready)
			items := []*session.Instance{origin, other}
			for {
				select {
				case <-done:
					return
				default:
				}
				if overlay == "search" {
					h.search.SetItems(items)
				} else {
					h.sessionPickerDialog.Show(origin, items)
				}
			}
		})
	}
}

// A lookup the old host answers after the name was repointed is about the
// old host: it records nothing, even when the name is pointed back at the
// same config (only the generation tells the two apart).
func TestIssue3639_LookupFromBeforeRepointIsIgnored(t *testing.T) {
	fork := session.RemoteSessionInfo{ID: "fork-r", Title: "fork", Status: "idle", ForkedFrom: "origin-r"}
	runner := newFakeSyncRunner([]session.RemoteSessionInfo{fork}, nil, nil)
	h := newSyncHome(t, runner)
	h.remoteFocusPrimed = map[string]bool{"dev": true}
	h.changeStatusFilter(FilterModeArchived)
	oldConfig := h.remotePollConfig["dev"]
	_, cmd := h.Update(pollDev(h))
	h.remoteSessionsMu.RLock()
	inFlight := h.remoteOriginLookups["dev"]["origin-r"]
	h.remoteSessionsMu.RUnlock()
	if !inFlight {
		t.Fatal("the complete listing did not start a lookup for the missing origin")
	}

	h.seedRemotePolls(map[string]session.RemoteConfig{"dev": {Host: "other@invalid"}})
	h.remoteSessionsMu.RLock()
	left := len(h.remoteOriginLookups["dev"]) + len(h.remoteOriginGone["dev"])
	h.remoteSessionsMu.RUnlock()
	if left != 0 {
		t.Fatalf("repoint kept the old host's origin evidence (%d entries)", left)
	}
	h.seedRemotePolls(map[string]session.RemoteConfig{"dev": oldConfig})

	issue3639RunLookups(t, h, cmd)
	h.remoteSessionsMu.RLock()
	gone := h.remoteOriginGone["dev"]["origin-r"]
	h.remoteSessionsMu.RUnlock()
	if gone {
		t.Fatal("a lookup started before the repoint recorded the origin gone")
	}
}

// Dropping a remote from the config drops its origin evidence too, so a
// remote added again under that name starts with none.
func TestIssue3639_RemovedRemoteForgetsOriginEvidence(t *testing.T) {
	fork := session.RemoteSessionInfo{ID: "fork-r", Title: "fork", Status: "idle", ForkedFrom: "origin-r"}
	runner := newFakeSyncRunner([]session.RemoteSessionInfo{fork}, nil, nil)
	h := newSyncHome(t, runner)
	h.remoteFocusPrimed = map[string]bool{"dev": true}
	h.changeStatusFilter(FilterModeArchived)
	cfg := h.remotePollConfig["dev"]
	_, cmd := h.Update(pollDev(h))
	issue3639RunLookups(t, h, cmd)
	if got := h.remoteForkOriginLine("dev", &fork); !strings.Contains(got, forkOriginDeletedLabel) {
		t.Fatalf("setup: the lookup did not find the origin gone: %q", got)
	}
	h.seedRemotePolls(map[string]session.RemoteConfig{})
	h.seedRemotePolls(map[string]session.RemoteConfig{"dev": cfg})
	h.remoteSessionsMu.RLock()
	gone := h.remoteOriginGone["dev"]["origin-r"]
	h.remoteSessionsMu.RUnlock()
	if gone {
		t.Fatal("a removed and re-added remote kept its old deletion evidence")
	}
}

// A peer whose lock is busy cannot have its state read without waiting, so
// the picker offers it and the send checks its state again, off the update
// loop. A target that is stopped by then is refused.
func TestIssue3639_PickerOffersBusyPeerAndSendRechecks(t *testing.T) {
	h, origin, fork, other := issue3639Home(t)
	t.Cleanup(h.cancel)
	fork.SetStatusThreadSafe(session.StatusStopped)
	other.SetStatusThreadSafe(session.StatusIdle)
	h.refreshSessionRenderSnapshot(nil)
	issue3639Select(t, h, origin.ID)

	unlock := other.HoldLockForTest()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}})
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		unlock()
		<-done
		t.Fatal("x waited on the busy peer's lock")
	}
	unlock()
	if !h.sessionPickerDialog.IsVisible() {
		t.Fatal("picker did not open")
	}
	var offered []string
	for _, s := range h.sessionPickerDialog.sessions {
		offered = append(offered, s.ID)
	}
	if len(offered) != 1 || offered[0] != other.ID {
		t.Fatalf("picker offered %v, want only the busy peer %s (the fork is stopped now)", offered, other.ID)
	}

	other.SetStatusThreadSafe(session.StatusStopped)
	msg, ok := h.sendOutputToEndpoint(localOutputEndpoint(origin), localOutputEndpoint(other))().(sendOutputResultMsg)
	if !ok || msg.err == nil || !strings.Contains(msg.err.Error(), "stopped") {
		t.Fatalf("send to a target stopped since the pick: %+v", msg)
	}
}
