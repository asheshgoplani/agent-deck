package ui

import (
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func jumpRefreshHome(locals []*session.Instance) *Home {
	h := NewHome()
	h.width, h.height, h.initialLoading = 120, 40, false
	h.instances = locals
	h.groupTree = session.NewGroupTree(locals)
	h.rebuildFlatItems()
	return h
}

func jumpRefreshLocals(ids ...string) []*session.Instance {
	locals := make([]*session.Instance, 0, len(ids))
	for _, id := range ids {
		locals = append(locals, &session.Instance{ID: id, Title: id, GroupPath: "work", Status: session.StatusIdle})
	}
	return locals
}

// A rebuild that leaves every hint on the same row must not close jump mode
// or drop the letters typed so far.
func TestJumpModeSurvivesUnchangedRebuild(t *testing.T) {
	h := jumpRefreshHome(jumpRefreshLocals("one", "two", "three"))
	h.Update(tea.KeyMsg{Type: tea.KeySpace})
	if !h.jumpMode {
		t.Fatal("Space did not open jump mode")
	}
	h.jumpBuffer = "s"

	h.rebuildFlatItems()

	if !h.jumpMode || h.jumpBuffer != "s" {
		t.Fatalf("an unchanged rebuild closed jump mode: jumpMode=%v buffer=%q", h.jumpMode, h.jumpBuffer)
	}
	h.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if h.jumpMode {
		t.Fatal("Esc must still close jump mode")
	}
}

// The real trigger: with a grouped view on, every tick rebuilds the list.
func TestJumpModeSurvivesTickRebuild(t *testing.T) {
	h := jumpRefreshHome(jumpRefreshLocals("one", "two", "three"))
	h.groupViewMode = session.GroupViewActiveTop
	h.rebuildFlatItems()
	h.Update(tea.KeyMsg{Type: tea.KeySpace})
	if !h.jumpMode {
		t.Fatal("Space did not open jump mode")
	}

	now := time.Now()
	h.lastLogCheck, h.lastCachePrune = now, now
	h.agentsLoaded, h.agentsLastRefresh = true, now
	h.uiStateSaveTicks = 0
	h.Update(tickMsg(now))

	if !h.jumpMode {
		t.Fatal("a tick that changed no rows closed jump mode")
	}
}

// When a hint would now point at a different row, the open hints are stale
// and jump mode must close rather than send the next letter to the wrong row.
func TestJumpModeClosesWhenTargetsChange(t *testing.T) {
	h := jumpRefreshHome(jumpRefreshLocals("one", "two", "three"))
	h.Update(tea.KeyMsg{Type: tea.KeySpace})
	h.jumpBuffer = "s"

	locals := jumpRefreshLocals("zero", "one", "two", "three")
	h.instances = locals
	h.groupTree = session.NewGroupTree(locals)
	h.rebuildFlatItems()

	if h.jumpMode || h.jumpBuffer != "" {
		t.Fatalf("changed hint targets must close jump mode: jumpMode=%v buffer=%q", h.jumpMode, h.jumpBuffer)
	}
}
