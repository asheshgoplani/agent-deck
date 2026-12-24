package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	tea "github.com/charmbracelet/bubbletea"
)

func TestEditSessionDialog_GeminiAndOpenCodeSourcesUsePortableHandoffConfirmation(t *testing.T) {
	for _, sourceTool := range []string{"gemini", "opencode"} {
		t.Run(sourceTool, func(t *testing.T) {
			withAccountsConfig(t, "work")
			fakeBin := t.TempDir()
			if err := os.WriteFile(filepath.Join(fakeBin, "codex"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

			home := NewHome()
			home.width, home.height = 120, 40
			inst := session.NewInstanceWithTool("portable-"+sourceTool, t.TempDir(), sourceTool)
			if sourceTool == "gemini" {
				inst.GeminiSessionID = "196a60d9-6cfb-4069-8443-a78a64cedff5"
			} else {
				inst.OpenCodeSessionID = "ses_41edf7088ffezWqCkbEE66oiGT"
			}
			home.instancesMu.Lock()
			home.instances = []*session.Instance{inst}
			home.instanceByID[inst.ID] = inst
			home.instancesMu.Unlock()
			home.groupTree = session.NewGroupTree(home.instances)
			home.rebuildFlatItems()

			home.editSessionDialog.SetSize(home.width, home.height)
			home.editSessionDialog.Show(inst)
			toolIdx := -1
			for i := range home.editSessionDialog.fields {
				if home.editSessionDialog.fields[i].key == session.FieldTool {
					toolIdx = i
					break
				}
			}
			if toolIdx < 0 {
				t.Fatal("missing harness field")
			}
			home.editSessionDialog.focusIndex = toolIdx
			for tries := 0; tries < len(home.editSessionDialog.fields[toolIdx].pillOptions); tries++ {
				if home.editSessionDialog.fields[toolIdx].pillOptions[home.editSessionDialog.fields[toolIdx].pillCursor] == "codex" {
					break
				}
				home.editSessionDialog.Update(tea.KeyMsg{Type: tea.KeyRight})
			}
			if got := home.editSessionDialog.fields[toolIdx].pillOptions[home.editSessionDialog.fields[toolIdx].pillCursor]; got != "codex" {
				t.Fatalf("selected harness = %q, want codex", got)
			}
			_, cmd := home.handleEditSessionDialogKey(tea.KeyMsg{Type: tea.KeyEnter})
			if cmd != nil {
				t.Fatal("portable handoff must require confirmation before switching")
			}
			if home.confirmDialog.GetConfirmType() != ConfirmCrossHarnessTransfer {
				t.Fatalf("confirm type = %v, want ConfirmCrossHarnessTransfer", home.confirmDialog.GetConfirmType())
			}
			view := stripAnsi(home.confirmDialog.View())
			for _, want := range []string{"tool output is omitted by default", "only exact-ID local transcript formats", "native session state"} {
				if !strings.Contains(view, want) {
					t.Fatalf("%s source confirmation missing %q:\n%s", sourceTool, want, view)
				}
			}
			if inst.Tool != sourceTool {
				t.Fatalf("confirmation mutated source tool to %q", inst.Tool)
			}
		})
	}
}

func TestMainMenuShiftPOpensHarnessSwitcherForEveryBuiltinSource(t *testing.T) {
	withTempAgentDeckHome(t, "")
	for _, sourceTool := range []string{
		"antigravity", "claude", "codex", "gemini", "opencode", "opencode2",
		"pi", "omp", "copilot", "crush", "muse", "cursor",
		"hermes", "deepseek", "devin", "kimi",
	} {
		t.Run(sourceTool, func(t *testing.T) {
			home := NewHome()
			home.width, home.height = 120, 40
			home.initialLoading = false
			inst := session.NewInstanceWithTool("shift-p-"+sourceTool, t.TempDir(), sourceTool)
			home.instancesMu.Lock()
			home.instances = []*session.Instance{inst}
			home.instanceByID = map[string]*session.Instance{inst.ID: inst}
			home.instancesMu.Unlock()
			home.groupTree = session.NewGroupTree(home.instances)
			home.rebuildFlatItems()
			home.moveCursorToSession(inst.ID)
			if home.cursor < 0 || home.cursor >= len(home.flatItems) || home.flatItems[home.cursor].Session == nil || home.flatItems[home.cursor].Session.ID != inst.ID {
				t.Fatalf("cursor not on source row: cursor=%d items=%#v", home.cursor, home.flatItems)
			}
			_, _ = home.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'P'}})
			if !home.editSessionDialog.IsVisible() || home.editSessionDialog.SessionID() != inst.ID {
				t.Fatalf("Shift+P did not open Edit Session for %s (visible=%v session=%q)", sourceTool, home.editSessionDialog.IsVisible(), home.editSessionDialog.SessionID())
			}
			view := stripAnsi(home.editSessionDialog.View())
			if !strings.Contains(view, "Harness (choose destination first)") {
				t.Fatalf("Shift+P dialog for %s has no destination harness picker:\n%s", sourceTool, view)
			}
			_, _ = home.Update(tea.KeyMsg{Type: tea.KeyEsc})
			if home.editSessionDialog.IsVisible() {
				t.Fatalf("Esc did not close Edit Session for %s", sourceTool)
			}
		})
	}
}
