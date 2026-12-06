package ui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Regression for #398: reordering a group with K/J (and the shift/ctrl arrow
// and +/- aliases) moved the cursor by a fixed one row, so when the sibling it
// swapped with was expanded the cursor landed on one of that sibling's
// sessions instead of following the moved group header.
func TestRegression_Issue398_GroupReorderCursorFollowsGroup(t *testing.T) {
	runes := func(s string) tea.KeyMsg { return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)} }
	cases := []struct {
		name string
		key  tea.KeyMsg
		up   bool
	}{
		{"issue398 K", runes("K"), true},
		{"issue398 +", runes("+"), true},
		{"issue398 shift+up", tea.KeyMsg{Type: tea.KeyShiftUp}, true},
		{"issue398 ctrl+up", tea.KeyMsg{Type: tea.KeyCtrlUp}, true},
		{"issue398 J", runes("J"), false},
		{"issue398 -", runes("-"), false},
		{"issue398 shift+down", tea.KeyMsg{Type: tea.KeyShiftDown}, false},
		{"issue398 ctrl+down", tea.KeyMsg{Type: tea.KeyCtrlDown}, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var instances []*session.Instance
			for _, g := range []struct {
				path string
				n    int
			}{{"alpha", 3}, {"beta", 3}, {"gamma", 2}} {
				for i := 0; i < g.n; i++ {
					inst := session.NewInstanceWithTool(g.path+"-s"+string(rune('a'+i)), "/tmp/"+g.path, "claude")
					inst.GroupPath = g.path
					inst.Order = i
					instances = append(instances, inst)
				}
			}

			h := NewHome()
			h.width, h.height = 120, 40
			h.instancesMu.Lock()
			h.instances = instances
			for _, in := range instances {
				h.instanceByID[in.ID] = in
			}
			h.instancesMu.Unlock()
			h.groupTree = session.NewGroupTree(instances)
			h.rebuildFlatItems()

			headers := func() []string {
				var out []string
				for _, it := range h.flatItems {
					if it.Type == session.ItemTypeGroup {
						out = append(out, it.Path)
					}
				}
				return out
			}
			before := headers()
			if len(before) != 3 {
				t.Fatalf("expected 3 root group headers, got %v", before)
			}
			if len(h.flatItems) < 3+8 {
				t.Fatalf("precondition: groups must be expanded so a swap jumps several rows; flat items = %d", len(h.flatItems))
			}

			// Up: move the middle group above the expanded first group.
			// Down: move the first group below the expanded middle group.
			moved, wantIdx := before[1], 0
			if !tc.up {
				moved, wantIdx = before[0], 1
			}
			h.moveCursorToGroup(moved)

			h.handleMainKey(tc.key)

			after := headers()
			if after[wantIdx] != moved {
				t.Fatalf("group %q did not move: headers before %v, after %v", moved, before, after)
			}
			if h.cursor < 0 || h.cursor >= len(h.flatItems) {
				t.Fatalf("cursor %d out of range (%d items)", h.cursor, len(h.flatItems))
			}
			got := h.flatItems[h.cursor]
			if got.Type != session.ItemTypeGroup || got.Path != moved {
				title := ""
				if got.Session != nil {
					title = got.Session.Title
				}
				t.Fatalf("after reorder the cursor is on %v %q %q; want it on the moved group header %q (#398)",
					got.Type, got.Path, title, moved)
			}
		})
	}
}
