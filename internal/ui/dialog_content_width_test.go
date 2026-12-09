package ui

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// rowsHolding returns the rendered rows (ANSI stripped) that contain want.
func rowsHolding(view, want string) []string {
	var rows []string
	for _, line := range strings.Split(stripAnsi(view), "\n") {
		if strings.Contains(line, want) {
			rows = append(rows, line)
		}
	}
	return rows
}

// assertNoRowWiderThan fails when any rendered row is wider than the terminal.
func assertNoRowWiderThan(t *testing.T, view string, termWidth int) {
	t.Helper()
	for i, line := range strings.Split(stripAnsi(view), "\n") {
		if w := cellWidth(line); w > termWidth {
			t.Fatalf("row %d is %d cells wide on a %d-cell terminal: %q", i, w, termWidth, line)
		}
	}
}

// Feedback: "Pop-up panels are too small - group change wraps lines". The move
// dialog was a fixed 44 cells wide on every terminal, so an ordinary nested
// group path broke across rows even with 160 columns free. It now grows with
// its content (capped), and still clamps to narrow terminals.
func TestGroupDialogMove_GroupPathsStayOnOneRow(t *testing.T) {
	const (
		nested   = "work/clients/acme-corp/backend-services"
		deeper   = "personal/side-projects/agent-deck-experiments/tui"
		veryLong = "archive/2026/q4/customers/enterprise-accounts/northwind-traders/platform-migration/infrastructure/terraform-modules/networking"
	)
	tests := []struct {
		name          string
		width, height int
		paths         []string
		whole         []string // must each appear unbroken on exactly one row
		leaf          string   // must appear on one row (long paths keep their end)
	}{
		{"wide terminal, nested paths", 160, 40, []string{"work", nested, deeper}, []string{nested, deeper}, ""},
		{"80x24, nested paths", 80, 24, []string{"work", nested, deeper}, []string{nested, deeper}, ""},
		{"wide terminal, path longer than the cap", 160, 40, []string{"work", veryLong}, nil, "terraform-modules/networking"},
		{"narrow split pane", 50, 30, []string{"work", nested}, nil, "backend-services"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewGroupDialog()
			g.SetSize(tt.width, tt.height)
			g.ShowMove(tt.paths)
			view := g.View()

			for _, p := range tt.whole {
				if rows := rowsHolding(view, p); len(rows) != 1 {
					t.Errorf("group path %q should sit whole on one row, found on %d rows:\n%s", p, len(rows), stripAnsi(view))
				}
			}
			if tt.leaf != "" {
				if rows := rowsHolding(view, tt.leaf); len(rows) != 1 {
					t.Errorf("end of the long path %q should stay on one row, found on %d rows:\n%s", tt.leaf, len(rows), stripAnsi(view))
				}
			}
			assertNoRowWiderThan(t, view, tt.width)
		})
	}
}

// Sibling of the move dialog: the "send output to" session picker used the
// same fixed 44-cell box, so a descriptive session title wrapped on any
// terminal.
func TestSessionPickerDialog_TitlesStayOnOneRow(t *testing.T) {
	const title = "billing-service-refactor-with-migrations"
	tests := []struct {
		name          string
		width, height int
	}{
		{"wide terminal", 160, 40},
		{"80x24", 80, 24},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := NewSessionPickerDialog()
			d.SetSize(tt.width, tt.height)
			d.Show(
				&session.Instance{ID: "src", Title: "source", Tool: "claude", Status: session.StatusRunning},
				[]*session.Instance{
					{ID: "src", Title: "source", Tool: "claude", Status: session.StatusRunning},
					{ID: "dst", Title: title, Tool: "claude", Status: session.StatusWaiting},
				},
			)
			view := d.View()
			if rows := rowsHolding(view, title+" (claude)"); len(rows) != 1 {
				t.Errorf("session row %q should sit whole on one row, found on %d rows:\n%s", title, len(rows), stripAnsi(view))
			}
			assertNoRowWiderThan(t, view, tt.width)
		})
	}
}
