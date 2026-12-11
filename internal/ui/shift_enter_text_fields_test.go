package ui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// TestShiftEnterMarker_InsertsNewlineInTextFields: Bubble Tea v1 has no
// Shift+Enter key, so the CSI u / modifyOtherKeys reader relays it as
// shiftEnterMarker (issue #1093). Only the home list mapped the marker back;
// every multi-line text field got the raw U+E5E5 rune typed into it instead of
// a line break (the prompt bar's `case "shift+enter"` arm was unreachable).
func TestShiftEnterMarker_InsertsNewlineInTextFields(t *testing.T) {
	shiftEnter := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{shiftEnterMarker}}
	cases := []struct {
		name string
		run  func(t *testing.T) string
	}{
		{"prompt input", func(t *testing.T) string {
			d := NewPromptInputDialog()
			d.Show("target", "session")
			typeInto(d, "a")
			d.Update(shiftEnter)
			typeInto(d, "b")
			return d.input.Value()
		}},
		{"report dialog field", func(t *testing.T) string {
			d := NewReportDialog()
			d.Show("claude")
			for _, k := range []tea.KeyMsg{
				{Type: tea.KeyRunes, Runes: []rune{'a'}},
				shiftEnter,
				{Type: tea.KeyRunes, Runes: []rune{'b'}},
			} {
				d, _ = d.Update(k)
			}
			if d.step != reportStepForm {
				t.Fatalf("Shift+Enter left the form, step = %d", d.step)
			}
			return d.what.Value()
		}},
		{"session notes editor", func(t *testing.T) string {
			home := NewHome()
			home.storage = nil
			inst := &session.Instance{ID: "notes-shift-enter", Title: "Notes", Tool: "claude"}
			home.flatItems = []session.Item{{Type: session.ItemTypeSession, Session: inst}}
			home.cursor = 0
			home.instanceByID[inst.ID] = inst
			home.beginNotesEditing(inst)
			for _, k := range []tea.KeyMsg{
				{Type: tea.KeyRunes, Runes: []rune{'a'}},
				shiftEnter,
				{Type: tea.KeyRunes, Runes: []rune{'b'}},
			} {
				home.handleNotesEditorKey(k)
			}
			return home.notesEditor.Value()
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.run(t); got != "a\nb" {
				t.Fatalf("value after a, Shift+Enter, b = %q, want %q", got, "a\nb")
			}
		})
	}
}
