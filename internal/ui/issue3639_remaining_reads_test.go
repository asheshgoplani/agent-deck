package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// The reads the first sweep left: a multi-repo session's path list (classic
// row badge, preview section, edit-paths dialog, copy-info payload), the
// restart-fresh and session-id rules of tools decided through the generic
// session id (Devin here), and the prompt-delivery check. A web edit writes
// the path and the tool under the session's lock while the TUI reads them, so
// every one of those reads must take the locked copy (#3639). Clean under
// -race.
func TestIssue3639_RemainingWebEditedReadsStress(t *testing.T) {
	setIsolatedAgentDeckDir(t)
	h, origin, fork, other := issue3639Home(t)
	t.Cleanup(h.cancel)
	origin.MultiRepoEnabled = true
	origin.AdditionalPaths = []string{"/tmp/exp-b"}
	other.Tool = "devin"
	other.SetStatusThreadSafe(session.StatusStopped)
	h.refreshSessionRenderSnapshot([]*session.Instance{origin, fork, other})
	h.embeddedLayout = false
	issue3639Select(t, h, origin.ID)
	if got := h.renderPreviewPane(100, 60); !strings.Contains(got, "Multi-Repo") {
		t.Fatalf("the origin's preview has no Multi-Repo section to exercise:\n%s", got)
	}

	dirs := []string{t.TempDir(), t.TempDir()}
	m := NewWebMutator(h)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if _, _, err := m.UpdateSession(origin.ID, map[string]string{session.FieldPath: dirs[i%len(dirs)]}); err != nil {
				t.Errorf("web path edit: %v", err)
				return
			}
			if _, _, err := m.UpdateSession(other.ID, map[string]string{session.FieldTool: "devin"}); err != nil {
				t.Errorf("web tool edit: %v", err)
				return
			}
		}
	}()

	deadline := time.Now().Add(time.Second)
	rounds := 0
	for time.Now().Before(deadline) {
		rounds++
		h.embeddedLayout = rounds%2 == 0
		_ = issue3639Rows(h)
		issue3639Select(t, h, origin.ID)
		_ = h.renderPreviewPane(100, 30)
		issue3639Select(t, h, other.ID)
		_ = h.renderPreviewPane(100, 30)
		_ = h.View()
		h.editPathsDialog.Show(origin, nil)
		h.editPathsDialog.Hide()
		h.openPromptInput(other)
		h.promptInputDialog.Hide()
		_ = buildSessionInfoForCopy(origin)
		_ = buildSessionInfoForCopy(other)
	}
	close(stop)
	<-done
	if rounds < 2 {
		t.Fatalf("only %d TUI rounds ran", rounds)
	}
}

// A list rebuild under a time filter reads each session's activity times on
// the update loop: from the copy, never waiting on a session's lock (#1753).
func TestIssue3639_TimeFilterRebuildNeverWaits(t *testing.T) {
	h, origin, fork, other := issue3639Home(t)
	t.Cleanup(h.cancel)
	h.refreshSessionRenderSnapshot([]*session.Instance{origin, fork, other})
	h.timeFilter = session.TimeFilter30Days
	h.keepEmptyFilter = true

	release := origin.HoldLockForTest()
	finished := make(chan struct{})
	go func() {
		h.rebuildFlatItems()
		close(finished)
	}()
	select {
	case <-finished:
		release()
	case <-time.After(issue3639DrawLimit):
		release()
		<-finished
		t.Errorf("a time-filtered list rebuild waited > %s on a session's lock", issue3639DrawLimit)
	}
}
