package ui

import (
	"errors"
	"path/filepath"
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

// The create asks about a missing directory first. "No" brings the form back
// unchanged; cancelling it then leaves nothing for the next opening. "Yes"
// creates the session, so its command is kept.
func TestNewDialogMissingDirectoryAnswerDecidesTheCommand(t *testing.T) {
	for _, tc := range []struct {
		answer, then, want string
	}{
		{answer: "n", then: "esc", want: ""},
		{answer: "y", want: "mytool --x"},
	} {
		t.Run(tc.answer, func(t *testing.T) {
			env := newOnboardingEnv(t)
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
			h.newDialog.SetPath(filepath.Join(env.home, "does-not-exist"))
			h.Update(tea.KeyMsg{Type: tea.KeyEnter})
			if !h.confirmDialog.IsVisible() {
				t.Fatalf("no missing-directory question: %q", h.newDialog.validationErr)
			}
			h.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(tc.answer)})
			if tc.then == "esc" {
				if !h.newDialog.IsVisible() {
					t.Fatal("the form did not come back after No")
				}
				h.Update(tea.KeyMsg{Type: tea.KeyEsc})
			}
			open()
			if got := h.newDialog.commandInput.Value(); got != tc.want {
				t.Fatalf("command on the next opening = %q, want %q", got, tc.want)
			}
		})
	}
}

// A create on a remote that answers "missing directory", turned down with
// "No", created nothing: the next opening starts empty.
func TestNewDialogRemoteMissingDirectoryNoLeavesNoCommand(t *testing.T) {
	newOnboardingEnv(t)
	stubToolInstalled(t)
	h := NewHome()
	h.Update(tea.WindowSizeMsg{Width: 140, Height: 50})
	capture := &remoteCreateCapture{}
	h.remoteCreateSink = capture.sink
	open := func() {
		if probe := h.openLocalNewSessionDialog(); probe != nil {
			h.Update(probe())
		}
	}
	open()
	h.Update(tea.KeyMsg{Type: tea.KeyTab})
	h.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("mytool --x")})
	h.newDialog.SetWhereChoices([]whereChoice{{kind: whereLocal, label: "this machine"}, {kind: whereRemote, name: "lab", label: "lab"}})
	h.newDialog.whereCursor = 1
	h.newDialog.nameInput.SetValue("demo")
	h.newDialog.pathInput.SetValue("/srv/work")
	h.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	if capture.calls != 1 || h.newDialog.IsVisible() {
		t.Fatalf("remote create not sent: calls=%d err=%q", capture.calls, h.newDialog.validationErr)
	}
	h.Update(remoteCreateDirNeededMsg{remoteName: "lab", opts: capture.opts, err: errors.New("path does not exist")})
	h.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("n")})
	if capture.calls != 1 || h.confirmDialog.IsVisible() {
		t.Fatal("No must create nothing")
	}
	open()
	if got := h.newDialog.commandInput.Value(); got != "" {
		t.Fatalf("command on the next opening = %q, want empty", got)
	}
}
