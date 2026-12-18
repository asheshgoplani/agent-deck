package ui

import (
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// issue3639DrawLimit is how long a draw may take with a session's lock held.
const issue3639DrawLimit = 100 * time.Millisecond

func issue3639Key(r rune) tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}
}

// No overlay or preview draw waits on a session's Instance.mu (#1753): with
// the origin's lock held as a writer (a status sweep, a web edit) and the
// origin missing from the render snapshot (a session added since the last
// refresh), each draw returns within issue3639DrawLimit.
func TestIssue3639_NoDrawWaitsOnSessionLock(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, h *Home, origin, fork, other *session.Instance)
		draw  func(h *Home) string
	}{
		{
			name: "local fork preview",
			setup: func(t *testing.T, h *Home, _, fork, _ *session.Instance) {
				h.embeddedLayout = false
				issue3639Select(t, h, fork.ID)
			},
			draw: func(h *Home) string { return h.renderPreviewPane(100, 30) },
		},
		{
			name: "local fork preview, embedded header",
			setup: func(t *testing.T, h *Home, _, fork, _ *session.Instance) {
				h.embeddedLayout = true
				fork.SetStatusThreadSafe(session.StatusIdle)
				issue3639Select(t, h, fork.ID)
			},
			draw: func(h *Home) string { return h.renderPreviewPane(100, 30) },
		},
		{
			name: "group preview",
			draw: func(h *Home) string { return h.renderGroupPreview(h.groupTree.Groups["lab"], 100, 30) },
		},
		{
			name: "group header stats",
			draw: func(h *Home) string {
				_ = h.buildGroupRenderStats(h.getSessionRenderSnapshot())
				return ""
			},
		},
		{
			name: "picker open (x) from the fork, origin a target",
			setup: func(t *testing.T, h *Home, _, fork, _ *session.Instance) {
				issue3639Select(t, h, fork.ID)
			},
			draw: func(h *Home) string {
				h.Update(issue3639Key('x'))
				return h.sessionPickerDialog.View()
			},
		},
		{
			name: "picker open (x) from the origin, origin the source",
			setup: func(t *testing.T, h *Home, origin, _, _ *session.Instance) {
				issue3639Select(t, h, origin.ID)
			},
			draw: func(h *Home) string {
				h.Update(issue3639Key('x'))
				return h.sessionPickerDialog.View()
			},
		},
		{
			name: "picker View, opened before the lock was taken",
			setup: func(t *testing.T, h *Home, origin, _, _ *session.Instance) {
				issue3639Select(t, h, origin.ID)
				h.Update(issue3639Key('x'))
				if !h.sessionPickerDialog.IsVisible() {
					t.Fatal("picker did not open")
				}
			},
			draw: func(h *Home) string { return h.sessionPickerDialog.View() },
		},
		{
			name: "search open and View",
			draw: func(h *Home) string {
				h.Update(issue3639Key('/'))
				return h.search.View()
			},
		},
		{
			name: "search with a typed query",
			draw: func(h *Home) string {
				h.Update(issue3639Key('/'))
				for _, r := range "exp" {
					h.Update(issue3639Key(r))
				}
				return h.search.View()
			},
		},
		{
			name: "remote fork preview",
			setup: func(t *testing.T, h *Home, _, _, _ *session.Instance) {
				setIsolatedAgentDeckDir(t)
				h.embeddedLayout = false
				h.remoteSessions = map[string][]session.RemoteSessionInfo{"lab": {issue3639RemoteOrigin, issue3639RemoteFork}}
				h.remoteFetchedAt = map[string]time.Time{"lab": time.Now()}
				fork := issue3639RemoteFork
				fork.RemoteName = "lab"
				h.flatItems = []session.Item{{Type: session.ItemTypeRemoteSession, RemoteName: "lab", RemoteSession: &fork}}
				h.cursor = 0
			},
			draw: func(h *Home) string { return h.renderPreviewPane(100, 30) },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, origin, fork, other := issue3639Home(t)
			t.Cleanup(h.cancel)
			other.SetStatusThreadSafe(session.StatusIdle)
			h.search.SetSize(100, 30)
			// The origin was added after the last snapshot refresh.
			h.refreshSessionRenderSnapshot([]*session.Instance{fork, other})
			if tc.setup != nil {
				tc.setup(t, h, origin, fork, other)
			}

			release := origin.HoldLockForTest()
			done := make(chan string, 1)
			go func() { done <- tc.draw(h) }()
			select {
			case <-done:
				release()
			case <-time.After(issue3639DrawLimit):
				release()
				<-done
				t.Errorf("%s waited > %s on the origin's lock (#1753)", tc.name, issue3639DrawLimit)
			}
		})
	}
}
