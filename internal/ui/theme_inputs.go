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

// restyleTextInput re-applies the placeholder colour after a live theme
// switch, for inputs built once and kept.
func restyleTextInput(ti *textinput.Model) {
	ti.PlaceholderStyle = lipgloss.NewStyle().Foreground(ColorTextDim)
}

// restyleTextarea re-applies the placeholder colour after a live theme
// switch and re-points the active style at the updated copy, keeping the
// current focus state.
func restyleTextarea(ta *textarea.Model) {
	ta.FocusedStyle.Placeholder = lipgloss.NewStyle().Foreground(ColorTextDim)
	ta.BlurredStyle.Placeholder = lipgloss.NewStyle().Foreground(ColorTextDim)
	if ta.Focused() {
		ta.Focus()
	} else {
		ta.Blur()
	}
}

// restylePlaceholders re-applies the placeholder colour to every input Home
// keeps for the whole session, after InitTheme switches the palette live.
// Inputs built when their dialog opens (ask, edit session) start fresh.
func (h *Home) restylePlaceholders() {
	restyleTextarea(&h.notesEditor)
	for _, d := range []interface{ restylePlaceholders() }{
		h.search, h.globalSearch, h.newDialog, h.groupDialog, h.forkDialog,
		h.editPathsDialog, h.setupWizard, h.promptInputDialog,
		h.worktreeFinishDialog, h.feedbackDialog, h.reportDialog,
		h.whatsNewDialog, h.zoxidePicker, h.todosPanel,
	} {
		d.restylePlaceholders()
	}
}
