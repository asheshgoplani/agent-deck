package ui

import (
	"math"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

// A fork cue must not add an allocation per row to the classic list.
func TestPerf_RuntimeHealthClassicListForkCue(t *testing.T) {
	if testutil.RaceEnabled {
		t.Skip("race builds randomly discard pooled objects, so identical frames can exceed the allocation budget; perf-smoke checks it without -race")
	}
	// NewHome can register its storage globally. Keep later headless
	// status fixtures on the same database they had before this test.
	previousDB := statedb.GetGlobal()
	t.Cleanup(func() { statedb.SetGlobal(previousDB) })
	previous := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(previous) })

	const width, height = 58, 38
	// Under load we saw up to 5 extra allocations per frame (#3683).
	// At 58x38 about two thirds of the visible rows are forks, so even
	// one allocation per fork adds well over 8.
	const slack = 8
	for _, set := range []string{"ascii", "unicode"} {
		h := issue3639AllocListHome(t, issue3639BenchTitleSets[set])
		h.refreshSessionRenderSnapshot(nil)
		h.viewOffset = 0
		// Classic rows use one line each, with one line reserved for scrolling.
		visibleForks := 0
		for _, item := range h.flatItems[:min(len(h.flatItems), height-1)] {
			if item.Type == session.ItemTypeSession && item.Session.ForkedFrom != "" {
				visibleForks++
			}
		}
		if visibleForks <= slack {
			t.Fatalf("%s: %d visible forks, need more than the allocation slack of %d", set, visibleForks, slack)
		}

		// Swap with empty links, then swap back to restore the fixture.
		links := make([]string, len(h.instances))
		toggleForks := func() {
			h.instancesMu.Lock()
			defer h.instancesMu.Unlock()
			for i, inst := range h.instances {
				inst.ForkedFrom, links[i] = links[i], inst.ForkedFrom
			}
		}
		render := func() { _ = h.renderSessionList(width, height) }
		for range 2 {
			for range 3 {
				render()
			}
			toggleForks()
		}

		// Interleave the samples so both states see similar load. Keep the
		// minimum for each to discount transient background allocations.
		minWith, minWithout := math.Inf(1), math.Inf(1)
		for range 5 {
			minWith = math.Min(minWith, testing.AllocsPerRun(50, render))
			toggleForks()
			minWithout = math.Min(minWithout, testing.AllocsPerRun(50, render))
			toggleForks()
		}
		if minWith > minWithout+slack {
			t.Errorf("%s: classic list allocs with fork cues = %.0f, without = %.0f, slack = %d (%d visible forks)", set, minWith, minWithout, slack, visibleForks)
		}
	}
}

func issue3639AllocListHome(t *testing.T, titles []string) *Home {
	t.Helper()
	return issue3639BuildListHome(titles, false)
}
