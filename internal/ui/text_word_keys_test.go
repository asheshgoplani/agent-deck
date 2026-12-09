package ui

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

// wordKeyCase is one editing key and what it must leave in a field holding
// wordKeysValue. The cursor is put at the end first, or at the start when
// startAtHome is set; typeAfter is typed after the key so a cursor move shows
// up in the value.
type wordKeyCase struct {
	name        string
	msg         tea.KeyMsg
	startAtHome bool
	typeAfter   rune
	want        string
}

const wordKeysValue = "one two three"

var wordKeyCases = []wordKeyCase{
	{"alt+left moves a word back", tea.KeyMsg{Type: tea.KeyLeft, Alt: true}, false, 'X', "one two Xthree"},
	{"ctrl+left moves a word back", tea.KeyMsg{Type: tea.KeyCtrlLeft}, false, 'X', "one two Xthree"},
	{"alt+b moves a word back", tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'b'}, Alt: true}, false, 'X', "one two Xthree"},
	{"alt+right moves a word forward", tea.KeyMsg{Type: tea.KeyRight, Alt: true}, true, 'X', "oneX two three"},
	{"ctrl+right moves a word forward", tea.KeyMsg{Type: tea.KeyCtrlRight}, true, 'X', "oneX two three"},
	{"alt+f moves a word forward", tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'f'}, Alt: true}, true, 'X', "oneX two three"},
	{"ctrl+w deletes a word back", tea.KeyMsg{Type: tea.KeyCtrlW}, false, 0, "one two "},
	{"alt+backspace deletes a word back", tea.KeyMsg{Type: tea.KeyBackspace, Alt: true}, false, 0, "one two "},
	{"alt+delete deletes a word forward", tea.KeyMsg{Type: tea.KeyDelete, Alt: true}, true, 0, " two three"},
	{"alt+d deletes a word forward", tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}, Alt: true}, true, 0, " two three"},
	// Ctrl+Backspace arrives as ctrl+h on most terminals; it must stay a
	// one-character delete, like plain backspace.
	{"backspace deletes one character", tea.KeyMsg{Type: tea.KeyBackspace}, false, 0, "one two thre"},
	{"ctrl+h deletes one character", tea.KeyMsg{Type: tea.KeyCtrlH}, false, 0, "one two thre"},
}

// sendWordKey runs one wordKeyCase through update, a field's key handler.
func sendWordKey(c wordKeyCase, update func(tea.KeyMsg)) {
	if c.startAtHome {
		update(tea.KeyMsg{Type: tea.KeyHome})
	} else {
		update(tea.KeyMsg{Type: tea.KeyEnd})
	}
	update(c.msg)
	if c.typeAfter != 0 {
		update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{c.typeAfter}})
	}
}

// TestWordKeys_SharedInputs checks that every field built by newTextInput or
// newTextarea moves and deletes by word with the same keys, including
// Ctrl+Left/Right in a textarea, which bubbles leaves unbound.
func TestWordKeys_SharedInputs(t *testing.T) {
	for _, c := range wordKeyCases {
		t.Run("textinput/"+c.name, func(t *testing.T) {
			ti := newTextInput()
			ti.Focus()
			ti.SetValue(wordKeysValue)
			sendWordKey(c, func(m tea.KeyMsg) { ti, _ = ti.Update(m) })
			if got := ti.Value(); got != c.want {
				t.Errorf("value = %q, want %q", got, c.want)
			}
		})
		t.Run("textarea/"+c.name, func(t *testing.T) {
			ta := newTextarea()
			ta.Focus()
			ta.SetValue(wordKeysValue)
			sendWordKey(c, func(m tea.KeyMsg) { ta, _ = ta.Update(m) })
			if got := ta.Value(); got != c.want {
				t.Errorf("value = %q, want %q", got, c.want)
			}
		})
	}
}

// TestWordKeys_Dialogs sends the word keys through real dialogs, the way
// Home routes them, so a dialog that swallows a key fails here.
func TestWordKeys_Dialogs(t *testing.T) {
	for _, c := range wordKeyCases {
		t.Run("feedback comment via Home/"+c.name, func(t *testing.T) {
			h := newTestHomeWithItems(120, 40, nil)
			d, _ := newDialogWithFakeSender(t, "1.0.0")
			d.step = stepComment
			d.commentInput.Focus()
			d.commentInput.SetValue(wordKeysValue)
			h.feedbackDialog = d
			sendWordKey(c, func(m tea.KeyMsg) { _, _ = h.Update(m) })
			if got := h.feedbackDialog.commentInput.Value(); got != c.want {
				t.Errorf("comment = %q, want %q", got, c.want)
			}
		})
		t.Run("settings config dir/"+c.name, func(t *testing.T) {
			panel := startClaudeConfigDirEdit(t, wordKeysValue)
			sendWordKey(c, func(m tea.KeyMsg) { panel.Update(m) })
			panel.Update(tea.KeyMsg{Type: tea.KeyEnter})
			if got := panel.claudeConfigDir; got != c.want {
				t.Errorf("config dir = %q, want %q", got, c.want)
			}
		})
		t.Run("group rename/"+c.name, func(t *testing.T) {
			g := NewGroupDialog()
			g.ShowRename("work", "work")
			g.nameInput.SetValue(wordKeysValue)
			sendWordKey(c, func(m tea.KeyMsg) { g, _ = g.Update(m) })
			if got := g.nameInput.Value(); got != c.want {
				t.Errorf("name = %q, want %q", got, c.want)
			}
		})
	}
}

// TestWordKeys_PathFieldsDeleteBySegment checks that Alt+Backspace in a path
// field deletes one path segment, like Ctrl+W there (#896), instead of the
// whole spaceless path.
func TestWordKeys_PathFieldsDeleteBySegment(t *testing.T) {
	const path = "/Users/dmitry/code/foo"
	const want = "/Users/dmitry/code/"
	keys := []struct {
		name string
		msg  tea.KeyMsg
	}{
		{"ctrl+w", tea.KeyMsg{Type: tea.KeyCtrlW}},
		{"alt+backspace", tea.KeyMsg{Type: tea.KeyBackspace, Alt: true}},
	}
	for _, k := range keys {
		t.Run("new session path/"+k.name, func(t *testing.T) {
			d := NewNewDialog()
			d.Show()
			for d.currentTarget() != focusPath {
				d.focusIndex++
				if d.focusIndex >= len(d.focusTargets) {
					t.Fatal("focusPath not reachable from default focus targets")
				}
			}
			d.updateFocus()
			d.pathSoftSelected = false
			d.pathInput.Focus()
			d.pathInput.SetValue(path)
			d.pathInput.SetCursor(len(path))
			d, _ = d.Update(k.msg)
			if got := d.pathInput.Value(); got != want {
				t.Errorf("pathInput = %q, want %q", got, want)
			}
		})
		t.Run("new session branch/"+k.name, func(t *testing.T) {
			d := NewNewDialog()
			d.Show()
			d.worktreeEnabled = true
			d.rebuildFocusTargets()
			for d.currentTarget() != focusBranch {
				d.focusIndex++
				if d.focusIndex >= len(d.focusTargets) {
					t.Fatal("focusBranch not reachable")
				}
			}
			d.updateFocus()
			d.branchInput.Focus()
			d.branchInput.SetValue("feature/issue-896")
			d.branchInput.SetCursor(len("feature/issue-896"))
			d, _ = d.Update(k.msg)
			if got, want := d.branchInput.Value(), "feature/"; got != want {
				t.Errorf("branchInput = %q, want %q", got, want)
			}
		})
		t.Run("settings config dir/"+k.name, func(t *testing.T) {
			panel := startClaudeConfigDirEdit(t, path)
			panel.Update(k.msg)
			panel.Update(tea.KeyMsg{Type: tea.KeyEnter})
			if got := panel.claudeConfigDir; got != want {
				t.Errorf("config dir = %q, want %q", got, want)
			}
		})
		t.Run("edit paths/"+k.name, func(t *testing.T) {
			d := NewEditPathsDialog()
			d.SetSize(80, 40)
			d.Show(newTestMultiRepoInstance([]string{"/tmp/repo-a", "/tmp/repo-b"}), nil)
			d.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
			if !d.editing {
				t.Fatal("setup: 'a' did not start editing a path")
			}
			d.pathInput.SetValue(path)
			d.pathInput.SetCursor(len(path))
			d.Update(k.msg)
			if got := d.pathInput.Value(); got != want {
				t.Errorf("pathInput = %q, want %q", got, want)
			}
		})
	}
}
