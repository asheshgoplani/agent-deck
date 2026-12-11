package ui

import (
	"strings"
	"testing"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// startClaudeConfigDirEdit opens the text editor on the Claude config dir
// field without Show(), so no user config is loaded from HOME.
func startClaudeConfigDirEdit(t *testing.T, value string) *SettingsPanel {
	t.Helper()
	panel := NewSettingsPanel()
	panel.visible = true
	panel.cursor = int(SettingClaudeConfigDir)
	panel.claudeConfigDir = value
	panel.startTextEdit()
	if !panel.editingText {
		t.Fatal("text edit did not start on SettingClaudeConfigDir")
	}
	return panel
}

func TestSettingsPanel_TextEdit_BackspaceRemovesWholeRune(t *testing.T) {
	panel := startClaudeConfigDirEdit(t, "/home/u/Документы")
	panel.Update(tea.KeyMsg{Type: tea.KeyBackspace})
	panel.Update(tea.KeyMsg{Type: tea.KeyEnter})

	if !utf8.ValidString(panel.claudeConfigDir) {
		t.Fatalf("invalid UTF-8 after backspace: %q", panel.claudeConfigDir)
	}
	if want := "/home/u/Документ"; panel.claudeConfigDir != want {
		t.Fatalf("got %q, want %q", panel.claudeConfigDir, want)
	}
}

func TestSettingsPanel_TextEdit_TypesNonASCIIRunes(t *testing.T) {
	panel := startClaudeConfigDirEdit(t, "/home/u/")
	panel.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("é")})
	panel.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a")})
	panel.Update(tea.KeyMsg{Type: tea.KeySpace, Runes: []rune(" ")})
	panel.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("Док")})
	panel.Update(tea.KeyMsg{Type: tea.KeyEnter})

	if want := "/home/u/éa Док"; panel.claudeConfigDir != want {
		t.Fatalf("got %q, want %q", panel.claudeConfigDir, want)
	}
}

// TestSettingsPanel_TextEdit_KeepsOldRules checks that moving the field to a
// textinput kept what the hand-built buffer did: Enter saves, Esc drops the
// edit, and Alt+letter chords and pastes type nothing.
func TestSettingsPanel_TextEdit_KeepsOldRules(t *testing.T) {
	const start = "/home/u/.claude"
	cases := []struct {
		name string
		keys []tea.KeyMsg
		want string
	}{
		{"enter saves typed text", []tea.KeyMsg{{Type: tea.KeyRunes, Runes: []rune("-x")}, {Type: tea.KeyEnter}}, start + "-x"},
		{"esc drops typed text", []tea.KeyMsg{{Type: tea.KeyRunes, Runes: []rune("-x")}, {Type: tea.KeyEsc}}, start},
		{"alt+letter types nothing", []tea.KeyMsg{{Type: tea.KeyRunes, Runes: []rune("x"), Alt: true}, {Type: tea.KeyEnter}}, start},
		{"bracketed paste types nothing", []tea.KeyMsg{{Type: tea.KeyRunes, Runes: []rune("/p"), Paste: true}, {Type: tea.KeyEnter}}, start},
		{"ctrl+v reads no clipboard", []tea.KeyMsg{{Type: tea.KeyCtrlV}, {Type: tea.KeyEnter}}, start},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			panel := startClaudeConfigDirEdit(t, start)
			for _, k := range c.keys {
				if _, cmd, _ := panel.Update(k); cmd != nil {
					t.Errorf("%v returned a command; the field must not start any", k)
				}
			}
			if panel.editingText {
				t.Error("still editing after enter/esc")
			}
			if panel.claudeConfigDir != c.want {
				t.Errorf("config dir = %q, want %q", panel.claudeConfigDir, c.want)
			}
		})
	}
}

// TestSettingsPanel_TextEdit_ShowsCursorWhereItIs checks that the field draws
// the text around the cursor after a word move, not always at the end.
func TestSettingsPanel_TextEdit_ShowsCursorWhereItIs(t *testing.T) {
	panel := startClaudeConfigDirEdit(t, "/home/u/my conf")
	panel.Update(tea.KeyMsg{Type: tea.KeyCtrlLeft})
	panel.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("X")})
	view := ansi.Strip(panel.View())
	if !strings.Contains(view, "[/home/u/my Xconf") {
		t.Errorf("view does not show the edited value in brackets:\n%s", view)
	}
	panel.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if got, want := panel.claudeConfigDir, "/home/u/my Xconf"; got != want {
		t.Errorf("config dir = %q, want %q", got, want)
	}
}
