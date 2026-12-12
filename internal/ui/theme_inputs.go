package ui

import (
	bubbleskey "github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/lipgloss"
)

// Word keys shared by every text field, single and multi-line. bubbles binds
// Ctrl+Left/Right in textinput but not in textarea, so a dialog's comment box
// jumped by word only with Alt. Ctrl+Backspace is not bound: most terminals
// send it as ctrl+h (or as plain backspace), which must keep deleting one
// character. bubbletea v1 has no name for Ctrl+Delete, so it cannot be bound.
var (
	wordForwardKeys        = []string{"alt+right", "ctrl+right", "alt+f"}
	wordBackwardKeys       = []string{"alt+left", "ctrl+left", "alt+b"}
	deleteWordBackwardKeys = []string{"alt+backspace", "ctrl+w"}
	deleteWordForwardKeys  = []string{"alt+delete", "alt+d"}
)

// applyWordKeys gives a field the shared word keys. newTextInput and
// newTextarea call it, so every field built through them gets the same keys.
func applyWordKeys(wordForward, wordBackward, deleteWordBackward, deleteWordForward *bubbleskey.Binding) {
	wordForward.SetKeys(wordForwardKeys...)
	wordBackward.SetKeys(wordBackwardKeys...)
	deleteWordBackward.SetKeys(deleteWordBackwardKeys...)
	deleteWordForward.SetKeys(deleteWordForwardKeys...)
}

// newTextInput is textinput.New with the placeholder in ColorTextDim instead
// of the bubbles default (fixed 256-color 240), so a palette sets it too, and
// the shared word keys.
func newTextInput() textinput.Model {
	ti := textinput.New()
	km := &ti.KeyMap
	applyWordKeys(&km.WordForward, &km.WordBackward, &km.DeleteWordBackward, &km.DeleteWordForward)
	ti.PlaceholderStyle = lipgloss.NewStyle().Foreground(ColorTextDim)
	return ti
}

// newTextarea is textarea.New with the placeholder in ColorTextDim, focused
// or not, no cursor-line background of its own, and the shared word keys.
func newTextarea() textarea.Model {
	ta := textarea.New()
	km := &ta.KeyMap
	applyWordKeys(&km.WordForward, &km.WordBackward, &km.DeleteWordBackward, &km.DeleteWordForward)
	applyTextareaPalette(&ta)
	// New points the active style at its own blurred copy, so re-point it at
	// the styles set here. New starts blurred, so Blur changes nothing else.
	ta.Blur()
	return ta
}

// applyTextareaPalette sets the textarea styles that follow the palette.
// The placeholder is ColorTextDim. The cursor line gets no background: the
// bubbles default is a fixed adaptive colour (light "255", dark "0") chosen
// by the terminal's background, not by agent-deck's theme, so the light theme
// on a dark terminal drew the active line as a black bar under dark text.
func applyTextareaPalette(ta *textarea.Model) {
	ta.FocusedStyle.Placeholder = lipgloss.NewStyle().Foreground(ColorTextDim)
	ta.BlurredStyle.Placeholder = lipgloss.NewStyle().Foreground(ColorTextDim)
	ta.FocusedStyle.CursorLine = lipgloss.NewStyle()
	ta.BlurredStyle.CursorLine = lipgloss.NewStyle()
}

// restyleTextInput re-applies the placeholder colour after a live theme
// switch, for inputs built once and kept.
func restyleTextInput(ti *textinput.Model) {
	ti.PlaceholderStyle = lipgloss.NewStyle().Foreground(ColorTextDim)
}

// restyleTextarea re-applies the palette styles (applyTextareaPalette) after a live theme
// switch and re-points the active style at the updated copy, keeping the
// current focus state.
func restyleTextarea(ta *textarea.Model) {
	applyTextareaPalette(ta)
	if ta.Focused() {
		ta.Focus()
	} else {
		ta.Blur()
	}
}

// restylePlaceholders re-applies the placeholder colour to every input Home
// keeps for the whole session, after InitTheme switches the palette live.
// The ask and edit-session dialogs build their inputs when they open, so they
// are restyled too in case one is open during the switch.
func (h *Home) restylePlaceholders() {
	restyleTextarea(&h.notesEditor)
	for _, d := range []interface{ restylePlaceholders() }{
		h.search, h.globalSearch, h.newDialog, h.groupDialog, h.forkDialog,
		h.editPathsDialog, h.editSessionDialog, h.askDialog, h.setupWizard,
		h.promptInputDialog,
		h.worktreeFinishDialog, h.feedbackDialog, h.reportDialog,
		h.whatsNewDialog, h.zoxidePicker, h.todosPanel, h.remoteChatView,
	} {
		d.restylePlaceholders()
	}
}
