package ui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// Regression for #1366: fetchSelectedPreview skips the tmux capture in
// single-column layout (no preview pane to fill), so a resize that reveals the
// preview pane must fetch it, or the preview stays empty until the user
// navigates. Resizing within the single-column layout must still not fetch.
func TestRegression_Issue1366_ResizeIntoPreviewLayoutRefetchesPreview(t *testing.T) {
	cases := []struct {
		name      string
		from, to  int
		wantFetch bool
	}{
		{"single column to dual", 45, 120, true},
		{"dual to wider dual", 120, 160, true},
		{"single column stays single", 45, 40, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := armHomeOneSessionForPreview(t)
			h.width = tc.from
			_, cmd := h.updateInner(tea.WindowSizeMsg{Width: tc.to, Height: 40})
			if got := cmd != nil; got != tc.wantFetch {
				t.Fatalf("resize %d -> %d returned a fetch command = %v, want %v", tc.from, tc.to, got, tc.wantFetch)
			}
		})
	}
}
