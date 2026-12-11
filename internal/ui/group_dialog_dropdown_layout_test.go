package ui

import (
	"strings"
	"testing"
)

// Issue #3402: the Default Path suggestions menu must open under the Default
// Path row, never on top of it, in every layout of the create dialog. The
// toggle tabs, the Remote line, the Parent line and long (wrapped) names all
// move the row, so the test reads the rendered View() string.
func TestGroupDialogView_PathDropdownOpensBelowDefaultPathRow(t *testing.T) {
	const typed = "/home/me/agent"
	const suggestion = "/home/me/agent-deck"

	tests := []struct {
		name string
		show func(g *GroupDialog)
	}{
		{"root", func(g *GroupDialog) { g.Show() }},
		{"subgroup with parent", func(g *GroupDialog) { g.ShowCreateSubgroup("work", "Work") }},
		{"root with toggle", func(g *GroupDialog) { g.ShowCreateWithContextDefaultRoot("work", "Work") }},
		{"subgroup with toggle", func(g *GroupDialog) { g.ShowCreateWithContext("work", "Work") }},
		{"remote subgroup", func(g *GroupDialog) { g.ShowCreateRemoteWithContext("work", "Work", "box") }},
		{"remote root with toggle", func(g *GroupDialog) {
			g.ShowCreateRemoteWithContextDefaultRoot("work", "Work", "box")
		}},
		{"long parent name wraps", func(g *GroupDialog) {
			g.ShowCreateSubgroup("work", strings.Repeat("parent", 8))
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGroupDialog()
			g.SetSize(100, 40)
			tt.show(g)
			g.SetPathSuggestions([]string{suggestion})
			g.focusPath()
			for _, r := range typed {
				g.Update(keyRunes(string(r)))
			}
			if !g.IsPathDropdownVisible() {
				t.Fatal("dropdown should be visible with the path field focused")
			}

			lines := strings.Split(stripAnsi(g.View()), "\n")
			dump := strings.Join(lines, "\n")

			pathRow := -1
			for i, line := range lines {
				if strings.Contains(line, "Default Path:") {
					pathRow = i
				}
			}
			if pathRow < 0 {
				t.Fatalf("Default Path row is covered by the dropdown:\n%s", dump)
			}
			if !strings.Contains(lines[pathRow], typed) {
				t.Fatalf("typed path %q is not visible on the Default Path row %q:\n%s", typed, lines[pathRow], dump)
			}

			menuTop := -1
			for i := 0; i+1 < len(lines); i++ {
				if strings.Contains(lines[i], "╭") && strings.Contains(lines[i+1], suggestion) {
					menuTop = i
					break
				}
			}
			if menuTop != pathRow+1 {
				t.Fatalf("dropdown top border on row %d, want %d (right under Default Path):\n%s",
					menuTop, pathRow+1, dump)
			}
		})
	}
}
