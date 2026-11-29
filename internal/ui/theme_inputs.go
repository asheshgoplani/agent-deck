package ui

import (
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/lipgloss"
)

// newTextInput is textinput.New with the placeholder in ColorTextDim instead
// of the bubbles default (fixed 256-color 240), so a palette sets it too.
func newTextInput() textinput.Model {
	ti := textinput.New()
	ti.PlaceholderStyle = lipgloss.NewStyle().Foreground(ColorTextDim)
	return ti
}

// newTextarea is textarea.New with the placeholder in ColorTextDim, focused
// or not.
func newTextarea() textarea.Model {
	ta := textarea.New()
	ta.FocusedStyle.Placeholder = lipgloss.NewStyle().Foreground(ColorTextDim)
	ta.BlurredStyle.Placeholder = lipgloss.NewStyle().Foreground(ColorTextDim)
	// New points the active style at its own blurred copy, so re-point it at
	// the styles set here. New starts blurred, so Blur changes nothing else.
	ta.Blur()
	return ta
}
