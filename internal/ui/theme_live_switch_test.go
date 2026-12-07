package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/bubbles/cursor"
	tea "github.com/charmbracelet/bubbletea"
)

// collectMsgs runs cmd and every command a tea.BatchMsg it yields carries,
// each with a timeout so a blocking command (the theme watcher listener)
// cannot hang the test, and returns the messages they produced.
func collectMsgs(cmd tea.Cmd, timeout time.Duration) []tea.Msg {
	if cmd == nil {
		return nil
	}
	ch := make(chan tea.Msg, 1)
	go func() { ch <- cmd() }()
	var msg tea.Msg
	select {
	case msg = <-ch:
	case <-time.After(timeout):
		return nil
	}
	batch, ok := msg.(tea.BatchMsg)
	if !ok {
		return []tea.Msg{msg}
	}
	results := make(chan []tea.Msg, len(batch))
	for _, c := range batch {
		go func(c tea.Cmd) { results <- collectMsgs(c, timeout) }(c)
	}
	var out []tea.Msg
	for range batch {
		out = append(out, <-results...)
	}
	return out
}

func TestSystemThemeSwitch_RestylesOpenEditSessionDialog(t *testing.T) {
	withThemeOverrides(t, ThemeDark, nil)
	t.Setenv("COLORFGBG", "15;0")
	home := NewHome()
	home.editSessionDialog.SetSize(120, 40)
	home.editSessionDialog.Show(sampleInstance())

	home.Update(systemThemeMsg{dark: false})

	view := home.editSessionDialog.View()
	if !strings.Contains(view, "5m") {
		t.Fatalf("edit session dialog does not show the wait timer placeholder:\n%s", view)
	}
	want := fgSeq(t, string(lightColors.TextDim))
	old := fgSeq(t, string(darkColors.TextDim))
	if strings.Contains(view, old) {
		t.Errorf("open edit session dialog still renders the dark text_dim %s after a live switch to light:\n%q", darkColors.TextDim, view)
	}
	if !strings.Contains(view, want) {
		t.Errorf("open edit session dialog placeholder not in the light text_dim %s after a live switch:\n%q", lightColors.TextDim, view)
	}
}

func TestSystemThemeSwitch_KeepsNotesEditorCursorBlinking(t *testing.T) {
	withThemeOverrides(t, ThemeDark, nil)
	t.Setenv("COLORFGBG", "15;0")
	home := NewHome()
	home.notesEditor.Focus()

	_, cmd := home.Update(systemThemeMsg{dark: false})

	for _, msg := range collectMsgs(cmd, 3*time.Second) {
		if _, ok := msg.(cursor.BlinkMsg); ok {
			return
		}
	}
	t.Error("a live theme switch with the notes editor focused returned no cursor blink command: the cursor stops blinking")
}
