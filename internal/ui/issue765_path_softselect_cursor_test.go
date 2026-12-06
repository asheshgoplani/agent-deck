package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
)

// Regression for #765: while the New Session path field was soft-selected
// (pre-filled, highlighted, "type to replace") the dialog rendered the value
// as one static highlighted string, dropping the text input's cursor, so the
// user could not see where they were editing. The soft-select render must
// still draw the cursor: moving the cursor must change what is drawn, and
// every cursor position must render differently.
func TestRegression_Issue765_PathSoftSelectKeepsCursor(t *testing.T) {
	oldProfile := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(oldProfile) })

	const value = "/srv/issue765/project"
	positions := []struct {
		name string
		pos  int // -1 = end of value
	}{
		{"issue765 cursor at end", -1},
		{"issue765 cursor at start", 0},
		{"issue765 cursor mid-path", 5},
		{"issue765 cursor on last char", len(value) - 1},
	}
	render := func(t *testing.T, pos int) string {
		t.Helper()
		d := NewNewDialog()
		d.SetSize(100, 40)
		d.Show()
		d.focusIndex = 2
		d.updateFocus()
		if d.currentTarget() != focusPath {
			t.Fatalf("focus target = %v, want path", d.currentTarget())
		}
		d.pathInput.SetValue(value)
		if pos < 0 {
			d.pathInput.CursorEnd()
		} else {
			d.pathInput.SetCursor(pos)
		}
		d.pathSoftSelected = true
		view := d.View()
		for _, line := range strings.Split(view, "\n") {
			if strings.Contains(line, "Path:") {
				if !strings.Contains(stripAnsi(line), value) {
					t.Fatalf("soft-selected path value missing from the path line: %q", stripAnsi(line))
				}
				return line
			}
		}
		t.Fatalf("no Path: line in dialog view:\n%s", view)
		return ""
	}

	seen := map[string]string{} // rendered line -> row that produced it
	for _, tc := range positions {
		t.Run(tc.name, func(t *testing.T) {
			line := render(t, tc.pos)
			if prev, dup := seen[line]; dup {
				t.Errorf("cursor at %d renders exactly like %q: the soft-selected path field shows no cursor; line: %q", tc.pos, prev, line)
			}
			seen[line] = tc.name
		})
	}
}
