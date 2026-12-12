package ui

import (
	"testing"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/lipgloss"
)

// The bubbles textarea default paints the cursor line with a fixed adaptive
// background (light "255", dark "0"). It does not follow agent-deck's palette:
// with the light theme on a terminal that reports a dark background the
// active line is a black bar, and text typed in the light theme's dark
// foreground disappears (Remote Chat composer, feedback comment box). Fields
// built through newTextarea, and restyled after a live theme switch, carry
// no cursor-line background of their own.
func TestTextareaCursorLineHasNoFixedBackground(t *testing.T) {
	isolateDialogFitHome(t)
	InitTheme("light")
	t.Cleanup(func() { InitTheme("dark") })

	assertNoCursorLineBackground := func(t *testing.T, ta textarea.Model) {
		t.Helper()
		for name, st := range map[string]textarea.Style{"focused": ta.FocusedStyle, "blurred": ta.BlurredStyle} {
			if bg := st.CursorLine.GetBackground(); bg != (lipgloss.NoColor{}) {
				t.Errorf("%s cursor line has background %#v; it must not override the palette", name, bg)
			}
		}
	}

	t.Run("newTextarea", func(t *testing.T) {
		ta := newTextarea()
		ta.Focus()
		ta.SetValue("typed text")
		assertNoCursorLineBackground(t, ta)
	})

	t.Run("restyleTextarea after a live theme switch", func(t *testing.T) {
		ta := textarea.New() // bubbles defaults, as a field built before the fix
		ta.Focus()
		ta.SetValue("typed text")
		InitTheme("dark")
		InitTheme("light")
		restyleTextarea(&ta)
		assertNoCursorLineBackground(t, ta)
		if !ta.Focused() {
			t.Error("restyleTextarea changed the focus state")
		}
	})
}
