package ui

// The web menu in `agent-deck web` (TUI + web in one process) serves the
// snapshot the TUI publishes. A full publish (rebuildFlatItems) copies each
// session's LatestPrompt; between full publishes only status is pushed
// (publishWebSessionStates), and only when a status changed. A prompt the
// status pass read from the transcript after the last full publish therefore
// stayed off the web until some later rebuild: with a session that stayed
// running under fresh hooks that was the next remote fetch round, ~16s later
// (release QA of v1.16.44, #3445 follow-up).

import (
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/menudata"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// webLatestPrompt returns the latestPrompt the web menu serves for id.
func webLatestPrompt(t *testing.T, menuData *menudata.MemoryMenuData, id string) string {
	t.Helper()
	snap, err := menuData.LoadMenuSnapshot()
	if err != nil {
		t.Fatalf("LoadMenuSnapshot: %v", err)
	}
	for _, item := range snap.Items {
		if item.Type == menudata.MenuItemTypeSession && item.Session != nil && item.Session.ID == id {
			return item.Session.LatestPrompt
		}
	}
	t.Fatalf("session %s missing from the web menu snapshot", id)
	return ""
}

// newHomeWithWebMenu returns a Home holding inst whose web menu snapshot
// was published with inst's current LatestPrompt.
func newHomeWithWebMenu(t *testing.T, inst *session.Instance) (*Home, *menudata.MemoryMenuData) {
	t.Helper()
	home := NewHome()
	home.width, home.height = 120, 40
	home.initialLoading = false
	instances := []*session.Instance{inst}
	home.instancesMu.Lock()
	home.instances = instances
	home.instanceByID[inst.ID] = inst
	home.instancesMu.Unlock()
	home.groupTree = session.NewGroupTree(instances)
	// nil fallback: what the web serves must come from the TUI publish path.
	menuData := menudata.NewMemoryMenuData(nil)
	home.SetWebMenuData(menuData)
	home.rebuildFlatItems()
	return home, menuData
}

// The status push must carry the latest prompt: it is the only publish
// between full rebuilds.
func TestPublishWebSessionStates_CarriesLatestPrompt(t *testing.T) {
	inst := session.NewInstanceWithTool("lp", "/tmp/lp", "claude")
	inst.Status = session.StatusRunning
	inst.LatestPrompt = "prompt TWO"
	home, menuData := newHomeWithWebMenu(t, inst)
	if got := webLatestPrompt(t, menuData, inst.ID); got != "prompt TWO" {
		t.Fatalf("setup: web latestPrompt = %q, want %q", got, "prompt TWO")
	}

	// The status pass read a newer prompt from the transcript.
	inst.LatestPrompt = "prompt THREE"
	home.publishWebSessionStates([]*session.Instance{inst})

	if got := webLatestPrompt(t, menuData, inst.ID); got != "prompt THREE" {
		t.Fatalf("web latestPrompt = %q after a status publish, want %q", got, "prompt THREE")
	}
}

// A sweep in which only the latest prompt changed (the status stays the
// same) must still publish it to the web.
func TestBackgroundStatusUpdate_PublishesLatestPromptWithoutStatusChange(t *testing.T) {
	newClaimsTestDB(t)
	fakeTmuxOnPath(t)
	tmux.SetServerAliveForTest(t, true)

	inst := session.NewInstanceWithTool("lp", "/tmp/lp", "claude")
	inst.Status = session.StatusRunning
	inst.LatestPrompt = "prompt TWO"
	home, menuData := newHomeWithWebMenu(t, inst)
	// Settle the status first (this sweep may change it and publish), so
	// the sweep under test changes the prompt alone.
	home.backgroundStatusUpdate()
	settled := inst.GetStatusThreadSafe()
	home.rebuildFlatItems()
	if got := webLatestPrompt(t, menuData, inst.ID); got != "prompt TWO" {
		t.Fatalf("setup: web latestPrompt = %q, want %q", got, "prompt TWO")
	}

	// The prompt the status pass reads from the transcript after the last
	// full publish (here set directly, as refreshClaudeLatestPrompt does).
	inst.LatestPrompt = "prompt THREE"
	home.backgroundStatusUpdate()

	if st := inst.GetStatusThreadSafe(); st != settled {
		t.Fatalf("setup: the sweep changed status %q -> %q; this test needs a sweep where only the prompt changed", settled, st)
	}
	if got := webLatestPrompt(t, menuData, inst.ID); got != "prompt THREE" {
		t.Fatalf("web latestPrompt = %q after a sweep, want %q (stale until the next full rebuild)", got, "prompt THREE")
	}
}
