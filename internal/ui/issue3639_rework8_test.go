package ui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/menudata"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/sessionref"
)

// Rework 8 of #3639: regression tests ported from the final reviews of
// 3457d51a (final2 and r8). Each one failed on 3457d51a.

// --- Action paths take the stored value, never the display fallback ---

// 'r' on a session whose lock is busy (status sweep) and that is not yet in
// the render snapshot used to prefill the rename box with the ID; Enter then
// stored the ID as the title (TitleLocked).
func TestIssue3639_RenamePrefillIDWhenLockBusy(t *testing.T) {
	h, _, fork, _ := issue3639Home(t)
	t.Cleanup(h.cancel)
	h.publishSessionRenderSnapshot(map[string]sessionRenderState{})
	issue3639Select(t, h, fork.ID)
	release := fork.HoldLockForTest()
	go func() { time.Sleep(50 * time.Millisecond); release() }()
	h.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	if got := h.groupDialog.GetValue(); got != "experiment base (fork)" {
		t.Errorf("rename box prefilled with %q, want the stored title", got)
	}
	h.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if got := fork.GetTitleThreadSafe(); got != "experiment base (fork)" {
		t.Errorf("Enter on the unchanged rename box rewrote the title to %q", got)
	}
}

// A web rename lands after the snapshot; the lock is busy when 'r' is pressed.
// The prefill used to be the snapshot's stale title, and Enter reverted the
// web rename.
func TestIssue3639_RenamePrefillStaleSnapshotKeepsWebRename(t *testing.T) {
	h, _, fork, _ := issue3639Home(t)
	t.Cleanup(h.cancel)
	h.refreshSessionRenderSnapshot(nil)
	issue3639Select(t, h, fork.ID)
	if _, _, err := session.SetField(fork, session.FieldTitle, "renamed on web", nil); err != nil {
		t.Fatal(err)
	}
	release := fork.HoldLockForTest()
	go func() { time.Sleep(50 * time.Millisecond); release() }()
	h.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'r'}})
	if got := h.groupDialog.GetValue(); got != "renamed on web" {
		t.Errorf("rename box prefilled with %q, want the stored title", got)
	}
	h.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if got := fork.GetTitleThreadSafe(); got != "renamed on web" {
		t.Errorf("unchanged rename box reverted the web rename to %q", got)
	}
}

// issue3639HoldBriefly holds inst's lock as a writer (as a status sweep
// does) and releases it after a short while, so an action that waits for
// the stored value completes, and one that takes the display fallback
// shows it.
func issue3639HoldBriefly(inst *session.Instance) {
	release := inst.HoldLockForTest()
	go func() { time.Sleep(50 * time.Millisecond); release() }()
}

// The fork dialog (Shift+F) was prefilled from the display fallback: with
// the lock busy and no snapshot entry, the name was " (fork)" and the path "".
func TestIssue3639_ForkDialogPrefillUsesStoredValues(t *testing.T) {
	h, _, fork, _ := issue3639Home(t)
	t.Cleanup(h.cancel)
	h.publishSessionRenderSnapshot(map[string]sessionRenderState{})
	issue3639HoldBriefly(fork)
	h.forkSessionWithDialog(fork)
	if name, _ := h.forkDialog.GetValues(); name != "experiment base (fork) (fork)" {
		t.Errorf("fork dialog name prefilled with %q", name)
	}
	if h.forkDialog.projectPath != "/tmp/exp" {
		t.Errorf("fork dialog path prefilled with %q, want the stored path", h.forkDialog.projectPath)
	}
}

// The conductor a dialog submit makes the parent stores that conductor's
// path: it was the label copy, "" when the conductor's lock was busy as the
// dialog opened.
func TestIssue3639_ConductorParentPathIsStored(t *testing.T) {
	cond := session.NewInstanceWithGroupAndTool("conductor-x", "/tmp/cond", "lab", "claude")
	cond.ID = "cond-3639"
	cond.IsConductor = true
	d := NewForkDialog()
	issue3639HoldBriefly(cond)
	d.Show("base", "/tmp/exp", "lab", []*session.Instance{cond}, "")
	d.conductorCursor = 1
	if got := d.GetParentProjectPath(); got != "/tmp/cond" {
		t.Errorf("parent project path %q, want the conductor's stored path", got)
	}
}

// X (registry remove) is gated on the stored status, not the snapshot's
// older copy: a session that stopped since the last snapshot can be removed.
func TestIssue3639_RemoveGateReadsStoredStatus(t *testing.T) {
	h, _, fork, _ := issue3639Home(t)
	t.Cleanup(h.cancel)
	fork.SetStatusThreadSafe(session.StatusRunning)
	h.refreshSessionRenderSnapshot(nil)
	fork.SetStatusThreadSafe(session.StatusStopped)
	issue3639Select(t, h, fork.ID)
	issue3639HoldBriefly(fork)
	h.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'X'}})
	if !h.confirmDialog.IsVisible() {
		t.Errorf("X refused a stopped session from the snapshot's stale status: %v", h.err)
	}
}

// --- Draws never wait on the selected session's own lock ---

// The classic preview and the info card read CachedSubstate, ExitCode and
// BackgroundWork; the Antigravity help bar asks whether the session can fork.
// None may wait for the selected session's lock.
func TestIssue3639_NoDrawWaitsOnSelectedSessionLock(t *testing.T) {
	cases := []struct {
		name  string
		setup func(h *Home, fork *session.Instance)
		draw  func(*Home)
	}{
		{"classic preview", func(h *Home, _ *session.Instance) { h.embeddedLayout = false },
			func(h *Home) { _ = h.renderPreviewPane(100, 30) }},
		{"embedded preview", func(h *Home, _ *session.Instance) { h.embeddedLayout = true },
			func(h *Home) { _ = h.renderPreviewPane(100, 30) }},
		{"info card", nil,
			func(h *Home) { _ = h.renderSessionInfoCard(h.getSelectedSession(), 100, 30) }},
		{"help bar", nil, func(h *Home) { _ = h.renderHelpBarMinimal() }},
		{"antigravity help bar", func(_ *Home, fork *session.Instance) { fork.Tool = "antigravity" },
			func(h *Home) { _ = h.renderHelpBarMinimal() }},
		{"antigravity full view", func(_ *Home, fork *session.Instance) { fork.Tool = "antigravity" },
			func(h *Home) { _ = h.View() }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, _, fork, _ := issue3639Home(t)
			t.Cleanup(h.cancel)
			if tc.setup != nil {
				tc.setup(h, fork)
			}
			issue3639Select(t, h, fork.ID)
			h.refreshSessionRenderSnapshot(nil)
			release := fork.HoldLockForTest()
			done := make(chan struct{})
			go func() {
				defer close(done)
				tc.draw(h)
			}()
			select {
			case <-done:
				release()
			case <-time.After(300 * time.Millisecond):
				release()
				<-done
				t.Fatalf("%s waited for the selected session's lock", tc.name)
			}
		})
	}
}

// The picker keeps a target whose live state was unreadable at open, and the
// send rechecks it once readable.
func TestIssue3639_PickerRechecksAfterContention(t *testing.T) {
	h, origin, _, other := issue3639Home(t)
	t.Cleanup(h.cancel)
	other.SetStatusThreadSafe(session.StatusIdle)
	h.refreshSessionRenderSnapshot(nil)
	other.SetStatusThreadSafe(session.StatusStopped)
	release := other.HoldLockForTest()
	h.sessionPickerDialog.Show(origin, []*session.Instance{other})
	release()
	if h.sessionPickerDialog.GetSelected() != other {
		t.Fatal("expected the picker to retain the target while its live state was unavailable")
	}
	got, ok := h.sendOutputToEndpoint(localOutputEndpoint(origin), localOutputEndpoint(other))().(sendOutputResultMsg)
	if !ok || got.err == nil || got.err.Error() != "target session is stopped" {
		t.Fatalf("send should reject the now-readable stopped target, got %+v", got)
	}
}

// --- Web-edited fields read by the TUI under -race ---

func issue3639WebEditLoop(t *testing.T, m *WebMutator, ids []string, extra func(i int) map[string]string) (stop func()) {
	stopc, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stopc:
				return
			default:
			}
			id := ids[i%len(ids)]
			u := map[string]string{
				session.FieldTitle: fmt.Sprintf("t %s %d", id, i),
				session.FieldNotes: fmt.Sprintf("n %d", i),
			}
			for k, v := range extra(i) {
				u[k] = v
			}
			if _, _, err := m.UpdateSession(id, u); err != nil {
				t.Errorf("web edit: %v", err)
				return
			}
		}
	}()
	return func() { close(stopc); <-done }
}

// With the web UI attached, every list rebuild publishes the web menu
// snapshot; it read Title, Notes and Color without the session's lock.
func TestIssue3639_WebMenuSnapshotVsWebEdits(t *testing.T) {
	setIsolatedAgentDeckDir(t)
	h, origin, fork, other := issue3639Home(t)
	t.Cleanup(h.cancel)
	h.SetWebMenuData(menudata.NewMemoryMenuData(nil))
	m := NewWebMutator(h)
	stop := issue3639WebEditLoop(t, m, []string{origin.ID, fork.ID, other.ID}, func(i int) map[string]string {
		return map[string]string{session.FieldColor: []string{"#ff0000", "42", ""}[i%3]}
	})
	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		h.rebuildFlatItems()
	}
	stop()
}

// The selected claude session's preview draws the model line from
// ToolOptionsJSON while a web PATCH toggles skip_permissions.
func TestIssue3639_PreviewModelLineVsWebSkipPermissions(t *testing.T) {
	setIsolatedAgentDeckDir(t)
	h, _, fork, _ := issue3639Home(t)
	t.Cleanup(h.cancel)
	h.refreshSessionRenderSnapshot(nil)
	issue3639Select(t, h, fork.ID)
	m := NewWebMutator(h)
	stop := issue3639WebEditLoop(t, m, []string{fork.ID}, func(i int) map[string]string {
		return map[string]string{session.FieldSkipPermissions: []string{"true", "false"}[i%2]}
	})
	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		_ = h.View()
	}
	stop()
}

// --- Remote "(deleted)" needs fresh, complete evidence ---

// Absence confirmed, origin restored (undo, still archived), never seen by any
// listing, then unarchived between one poll's two scope requests. The old gone
// mark was reused without a new exact lookup.
func TestFinal2GoneEvidenceReusedAfterRestore(t *testing.T) {
	origin := session.RemoteSessionInfo{ID: "origin-r", Title: "remote base", Status: "idle", Archived: true}
	fork := session.RemoteSessionInfo{ID: "fork-r", Title: "fork", Status: "idle", ForkedFrom: "origin-r"}
	runner := newFakeSyncRunner([]session.RemoteSessionInfo{fork}, nil, nil)
	h := newSyncHome(t, runner)
	t.Cleanup(h.cancel)
	h.remoteFocusPrimed = map[string]bool{"dev": true}
	h.changeStatusFilter(FilterModeArchived)
	_, cmd := h.Update(pollDev(h))
	issue3639RunLookups(t, h, cmd)
	if got := h.remoteForkOriginLine("dev", &fork); got != forkGlyph+" fork of "+forkOriginDeletedLabel {
		t.Fatalf("initial absence was not confirmed: %q", got)
	}
	*runner.archived = []session.RemoteSessionInfo{origin}
	h.newRemoteFetchRunner = func(string, session.RemoteConfig) remoteFetchRunner {
		return review3639MovingOriginRunner{runner}
	}
	_, cmd = h.Update(pollDev(h))
	if got := h.remoteForkOriginLine("dev", &fork); got == forkGlyph+" fork of "+forkOriginDeletedLabel {
		t.Errorf("origin exists on the remote but shows (deleted) from reused gone evidence")
	}
	// A fresh lookup then finds it.
	issue3639RunLookups(t, h, cmd)
	if got := h.remoteForkOriginLine("dev", &fork); got == forkGlyph+" fork of "+forkOriginDeletedLabel {
		t.Errorf("after the fresh lookup the restored origin still reads (deleted): %q", got)
	}
}

// The remote's origin was switched to another harness. The remote's default
// list hides the archived superseded source, so listings and the exact
// lookup lack it; the replacement is present and names it in supersedes.
func TestFinal2SupersededRemoteOriginShowsDeleted(t *testing.T) {
	repl := session.RemoteSessionInfo{ID: "origin-b", Title: "base (switched)", Status: "idle", Supersedes: "origin-a"}
	fork := session.RemoteSessionInfo{ID: "fork-r", Title: "fork", Status: "idle", ForkedFrom: "origin-a"}
	runner := newFakeSyncRunner([]session.RemoteSessionInfo{fork, repl}, nil, nil)
	h := newSyncHome(t, runner)
	t.Cleanup(h.cancel)
	h.remoteFocusPrimed = map[string]bool{"dev": true}
	h.changeStatusFilter(FilterModeArchived)
	// The replacement names the origin, so no lookup is needed.
	h.Update(pollDev(h))
	got := h.remoteForkOriginLine("dev", &fork)
	if got != forkGlyph+" fork of base (switched)" {
		t.Errorf("switched (superseded) remote origin: got %q, want the live replacement named", got)
	}
}

// r8 shape: rows built from the canonical visible list, as the remote's
// list --json builds them (the superseded source hidden, the replacement
// carrying supersedes).
func TestIssue3639_RemoteOriginSupersededIsNotDeleted(t *testing.T) {
	origin := &session.Instance{ID: "origin-r", Title: "remote base", ArchivedAt: time.Now(), SupersededBy: "replacement-r"}
	replacement := &session.Instance{ID: "replacement-r", Title: "remote base after switch", Supersedes: "origin-r"}
	fork := &session.Instance{ID: "fork-r", Title: "remote fork", ForkedFrom: origin.ID}
	var rows []session.RemoteSessionInfo
	for _, inst := range session.VisibleInstances([]*session.Instance{origin, replacement, fork}) {
		rows = append(rows, session.RemoteSessionInfo{
			ID: inst.ID, Title: inst.Title, Status: "idle", Archived: inst.IsArchived(),
			ForkedFrom: session.LenientString(inst.ForkedFrom), Supersedes: session.LenientString(inst.Supersedes),
		})
	}
	runner := newFakeSyncRunner(rows, nil, nil)
	h := newSyncHome(t, runner)
	t.Cleanup(h.cancel)
	h.remoteFocusPrimed = map[string]bool{"dev": true}
	h.changeStatusFilter(FilterModeArchived)
	h.Update(pollDev(h))
	remoteFork := rows[len(rows)-1]
	if got := h.remoteForkOriginLine("dev", &remoteFork); got != forkGlyph+" fork of remote base after switch" {
		t.Errorf("a remote origin switched to another harness: got %q, want its live replacement", got)
	}
}

// --- Terminal text ---

// The session-ref success toast drew titles raw.
func TestIssue3639_SessionRefToastCleansTitles(t *testing.T) {
	h, _, _, _ := issue3639Home(t)
	t.Cleanup(h.cancel)
	h.handleSessionRefResult(sessionRefResultMsg{srcTitle: "a\x1b]52;c;SGVsbG8=\x07b", dstTitle: "d\x1b[2Je", res: &sessionref.Result{Inserted: true}})
	line := h.renderSessionRefToastOverHelpBar("help")
	if strings.Contains(line, "\x1b]52") || strings.Contains(line, "\x1b[2J") {
		t.Errorf("toast draws raw escape: %q", line)
	}
}
