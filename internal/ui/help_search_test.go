package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestHelpSearchFromShortView(t *testing.T) {
	h := NewHelpOverlay()
	h.SetSize(80, 24)
	h.Show()
	for _, r := range "/MOVE session" {
		key := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}
		if r == ' ' {
			key.Type = tea.KeySpace
		}
		h.Update(key)
	}
	view := stripAnsi(h.View())
	if !strings.Contains(view, "Move session up") || !strings.Contains(view, "Move session down") || strings.Contains(view, "Remove") || strings.Contains(view, "New session") {
		t.Fatalf("expected only matching shortcuts:\n%s", view)
	}
	h.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if !strings.Contains(h.View(), "5 KEYS TO START") {
		t.Fatal("Esc should return to short help")
	}
}

func TestHelpSearchFromScrolledList(t *testing.T) {
	h := NewHelpOverlay()
	h.SetSize(80, 24)
	h.ShowAll()
	h.Update(tea.KeyMsg{Type: tea.KeyPgDown})
	before := h.View()
	for _, r := range "/shift+↑x" {
		h.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	if !strings.Contains(h.View(), "No matches") {
		t.Fatal("missing empty result message")
	}
	h.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	if !strings.Contains(h.View(), "Move session up") {
		t.Fatal("expected a match on the key column after backspace")
	}
	h.Update(tea.KeyMsg{Type: tea.KeyEnter})
	h.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	if !strings.Contains(h.View(), "Move session up") {
		t.Fatal("j should scroll results after Enter")
	}
	h.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if h.View() != before {
		t.Fatal("Esc should restore the previous scroll position")
	}
}
