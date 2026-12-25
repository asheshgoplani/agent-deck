package ui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// A custom command that created a session is still in the field when New
// Session opens again, as before; a cancelled one is not.
func TestNewDialogKeepsTheCommandOfACreatedSession(t *testing.T) {
	newOnboardingEnv(t)
	stubToolInstalled(t)
	h := NewHome()
	h.Update(tea.WindowSizeMsg{Width: 140, Height: 50})
	open := func() {
		if probe := h.openLocalNewSessionDialog(); probe != nil {
			h.Update(probe())
		}
	}

	open()
	h.Update(tea.KeyMsg{Type: tea.KeyTab})
	h.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("mytool --x")})
	if _, create := h.Update(tea.KeyMsg{Type: tea.KeyEnter}); create == nil || h.newDialog.IsVisible() {
		t.Fatalf("Enter did not create the session: %q", h.newDialog.validationErr)
	}

	open()
	if got := h.newDialog.commandInput.Value(); got != "mytool --x" {
		t.Fatalf("command after a create = %q, want mytool --x", got)
	}

	h.Update(tea.KeyMsg{Type: tea.KeyEsc})
	open()
	if got := h.newDialog.commandInput.Value(); got != "" {
		t.Fatalf("command after a cancel = %q, want empty", got)
	}
}
