package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func TestSwitchHarnessHotkeyIsOptInAndResolvesByte(t *testing.T) {
	if got := ResolvedSwitchHarnessByte(nil); got != 0 {
		t.Fatalf("default switch harness byte = %#x, want 0 (opt-in)", got)
	}
	bindings := resolveHotkeys(map[string]string{"switch_harness": "ctrl+h"})
	if bindings[hotkeySwitchHarness] != "ctrl+h" {
		t.Fatalf("switch_harness binding = %q, want ctrl+h", bindings[hotkeySwitchHarness])
	}
	if got := ResolvedSwitchHarnessByte(map[string]string{"switch_harness": "ctrl+h"}); got != 0x08 {
		t.Fatalf("configured switch harness byte = %#x, want 0x08", got)
	}
	if got := ResolvedSwitchHarnessByte(map[string]string{"handoff": "ctrl+x"}); got != 0x18 {
		t.Fatalf("handoff alias byte = %#x, want 0x18 (ctrl+x)", got)
	}
	if got := ResolvedSwitchHarnessByte(map[string]string{"switch_harness": "ctrl+tab"}); got != 0 {
		t.Fatalf("non-portable switch harness chord = %#x, want 0", got)
	}
}

func TestAttachOptionsCarryConfiguredHandoffShortcut(t *testing.T) {
	withTempAgentDeckHome(t, `
[hotkeys]
switch_harness = "ctrl+h"
`)
	home := &Home{}
	opts := home.attachOptions(nil)
	if opts.HandoffKeyByte != 0x08 {
		t.Fatalf("attach HandoffKeyByte = %#x, want 0x08", opts.HandoffKeyByte)
	}
	if opts.DetachByte == opts.HandoffKeyByte {
		t.Fatal("detach and handoff bytes unexpectedly collide")
	}
}

func TestEmbeddedInputRouterRoutesHandoffByteToDashboard(t *testing.T) {
	r := &SessionInputRouter{switchByte: 0x13, handoffByte: 0x08}
	r.rawBuf = []byte{0x08}
	dashboard, child := r.routeEmbeddedLocked(true)
	if string(dashboard) != "\x08" {
		t.Fatalf("dashboard bytes = %q, want ctrl+h", dashboard)
	}
	if len(child) != 0 {
		t.Fatalf("handoff byte leaked to child pane: %q", child)
	}
}

func TestInSessionHandoffShortcutOpensEditSessionForFocusedSession(t *testing.T) {
	withTempAgentDeckHome(t, `
[hotkeys]
switch_harness = "ctrl+h"
`)
	inst := session.NewInstanceWithTool("handoff-focused", t.TempDir(), "gemini")
	home := NewHome()
	home.width, home.height = 120, 40
	home.instances = []*session.Instance{inst}
	home.instanceByID = map[string]*session.Instance{inst.ID: inst}
	home.groupTree = session.NewGroupTree(home.instances)
	home.rebuildFlatItems()

	// Non-embedded insert mode: the configured shortcut leaves insert mode
	// and opens the same dialog Shift+P opens on the main screen.
	home.insertMode = true
	home.insertModeSessionID = inst.ID
	_, _ = home.handleInsertModeKey(tea.KeyMsg{Type: tea.KeyCtrlH})
	if home.insertMode {
		t.Fatal("handoff shortcut did not leave insert mode")
	}
	if !home.editSessionDialog.IsVisible() || home.editSessionDialog.SessionID() != inst.ID {
		t.Fatalf("handoff shortcut did not open the edit dialog for %q (visible=%v session=%q)", inst.ID, home.editSessionDialog.IsVisible(), home.editSessionDialog.SessionID())
	}
	if got := stripAnsi(home.editSessionDialog.View()); !strings.Contains(got, "Harness") {
		t.Fatalf("opened dialog is not the harness/Edit Session dialog:\n%s", got)
	}

	// Embedded mode follows the same path.
	home.editSessionDialog.Hide()
	home.embeddedMode = true
	home.insertMode = true
	home.insertModeSessionID = inst.ID
	_, _ = home.handleInsertModeKey(tea.KeyMsg{Type: tea.KeyCtrlH})
	if !home.editSessionDialog.IsVisible() || home.editSessionDialog.SessionID() != inst.ID {
		t.Fatalf("embedded handoff shortcut did not open the edit dialog")
	}
}

func TestSwitchHarnessHotkeyHelpRowWhenBound(t *testing.T) {
	overlay := fullHelpOverlay(resolveHotkeys(map[string]string{"switch_harness": "ctrl+h"}))
	found := false
	for _, section := range overlay.allKeySections() {
		for _, row := range section.items {
			if row[0] == "ctrl+h" && strings.Contains(row[1], "Switch harness") {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("configured switch_harness shortcut has no help-overlay row")
	}
}

func TestEmbeddedRemoteHandoffShortcutOpensRemoteEditDialog(t *testing.T) {
	withTempAgentDeckHome(t, `
[hotkeys]
switch_harness = "ctrl+h"
[remotes.lab]
host = "alice@lab.example"
`)
	home := NewHome()
	home.width, home.height = 120, 40
	info := session.RemoteSessionInfo{ID: "remote-id-xyz", Title: "remote session", Group: "work", Tool: "gemini", Status: "idle", RemoteName: "lab"}
	home.remoteSessions = map[string][]session.RemoteSessionInfo{"lab": {info}}
	home.embeddedMode = true
	home.insertMode = true
	home.insertModeRemoteName = "lab"
	home.insertModeRemoteID = "remote-id-xyz"

	if got := home.embeddedHandoffByte(); got != 0x08 {
		t.Fatalf("embedded remote handoff byte = %#x, want 0x08", got)
	}
	_, _ = home.handleInsertModeKey(tea.KeyMsg{Type: tea.KeyCtrlH})
	if home.insertMode || home.embeddedMode {
		t.Fatal("remote handoff shortcut did not leave embedded insert mode")
	}
	if !home.editSessionDialog.IsVisible() || !home.editSessionDialog.IsRemote() || home.editSessionDialog.RemoteName() != "lab" || home.editSessionDialog.SessionID() != "remote-id-xyz" {
		t.Fatalf("remote handoff shortcut dialog = visible:%v remote:%q session:%q, want lab/remote-id-xyz",
			home.editSessionDialog.IsVisible(), home.editSessionDialog.RemoteName(), home.editSessionDialog.SessionID())
	}
}

func TestSwitchHarnessUnboundDoesNotOpenEditDialogFromMainMenu(t *testing.T) {
	withTempAgentDeckHome(t, "")
	inst := session.NewInstanceWithTool("unbound-harness", t.TempDir(), "gemini")
	home := NewHome()
	home.width, home.height = 120, 40
	home.initialLoading = false
	home.instances = []*session.Instance{inst}
	home.instanceByID = map[string]*session.Instance{inst.ID: inst}
	home.groupTree = session.NewGroupTree(home.instances)
	home.rebuildFlatItems()
	home.moveCursorToSession(inst.ID)
	_, _ = home.Update(tea.KeyMsg{Type: tea.KeyCtrlH})
	if home.editSessionDialog.IsVisible() {
		t.Fatal("unconfigured switch_harness opened the dialog from its canonical default key")
	}
}

func TestSwitchHarnessConfiguredKeyOpensEditDialogFromMainMenu(t *testing.T) {
	withTempAgentDeckHome(t, `
[hotkeys]
switch_harness = "ctrl+h"
`)
	inst := session.NewInstanceWithTool("bound-harness", t.TempDir(), "gemini")
	home := NewHome()
	home.width, home.height = 120, 40
	home.initialLoading = false
	home.instances = []*session.Instance{inst}
	home.instanceByID = map[string]*session.Instance{inst.ID: inst}
	home.groupTree = session.NewGroupTree(home.instances)
	home.rebuildFlatItems()
	home.moveCursorToSession(inst.ID)
	_, _ = home.Update(tea.KeyMsg{Type: tea.KeyCtrlH})
	if !home.editSessionDialog.IsVisible() || home.editSessionDialog.SessionID() != inst.ID {
		t.Fatalf("configured switch_harness did not open Edit Session: visible=%v session=%q", home.editSessionDialog.IsVisible(), home.editSessionDialog.SessionID())
	}
}
