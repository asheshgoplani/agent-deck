package ui

import (
	"strings"
	"testing"
)

// headerHintEnds returns the display column where hint ends on the first
// row of view holding title, and where the dashed divider below it ends.
func headerHintEnds(t *testing.T, view, title, hint string) (hintEnd, dividerEnd int) {
	t.Helper()
	rows := strings.Split(stripAnsi(view), "\n")
	for i, row := range rows {
		if !strings.Contains(row, title) {
			continue
		}
		at := strings.Index(row, hint)
		if at < 0 {
			t.Fatalf("header row has no %q:\n%s", hint, row)
		}
		hintEnd = cellWidth(row[:at+len(hint)])
		if i+1 >= len(rows) {
			t.Fatalf("no row below the header:\n%s", view)
		}
		div := rows[i+1]
		last := strings.LastIndex(div, "-")
		if last < 0 || !strings.Contains(div, "----") {
			t.Fatalf("row below the header is not the divider: %q", div)
		}
		return hintEnd, cellWidth(div[:last+1])
	}
	t.Fatalf("no header row with %q:\n%s", title, stripAnsi(view))
	return 0, 0
}

// #3494 widened the Gemini model picker with the terminal, but its header
// kept a fixed 12-space pad before "[Esc] Cancel", so on a wide terminal the
// hint sat stranded mid-line. The hint ends where the divider ends. The
// Settings panel has the same fixed-pad header; at its narrowest width the
// pad pushed the hint past the divider and wrapped the row.
func TestDialogHeaderHintRightAligned(t *testing.T) {
	isolateDialogFitHome(t)
	sizes := []struct{ w, h int }{{200, 50}, {120, 40}, {80, 24}, {60, 24}}
	for _, sz := range sizes {
		t.Run("gemini model", func(t *testing.T) {
			d := NewGeminiModelDialog()
			d.SetSize(sz.w, sz.h)
			_ = d.Show("inst-1", "gemini-2.5-pro")
			hintEnd, divEnd := headerHintEnds(t, d.View(), "Select Gemini Model", "[Esc] Cancel")
			if hintEnd != divEnd {
				t.Errorf("at %dx%d \"[Esc] Cancel\" ends at column %d, the divider at %d", sz.w, sz.h, hintEnd, divEnd)
			}
			assertNoRowWiderThan(t, d.View(), sz.w)
		})
		t.Run("settings", func(t *testing.T) {
			s := NewSettingsPanel()
			s.SetSize(sz.w, sz.h)
			s.Show()
			hintEnd, divEnd := headerHintEnds(t, s.View(), "Settings", "[Esc] Close")
			if hintEnd != divEnd {
				t.Errorf("at %dx%d \"[Esc] Close\" ends at column %d, the divider at %d", sz.w, sz.h, hintEnd, divEnd)
			}
		})
	}
}
