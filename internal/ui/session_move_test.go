package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func TestShiftMMoveMenuOffersAttachedRemoteForLocalSession(t *testing.T) {
	withTempAgentDeckHome(t, `
[remotes.lab]
host = "alice@lab.example"
agent_deck_path = "/usr/local/bin/agent-deck"
profile = "work"
`)
	home := NewHome()
	home.width = 120
	home.height = 40
	home.initialLoading = false
	inst := &session.Instance{
		ID:          "local-move-001",
		Title:       "local session",
		ProjectPath: "/tmp/local-proj",
		GroupPath:   "work",
		Tool:        "claude",
	}
	home.instances = []*session.Instance{inst}
	home.flatItems = []session.Item{{Type: session.ItemTypeSession, Session: inst}}
	home.cursor = 0

	if _, _ = home.handleMainKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'M'}}); !home.groupDialog.IsVisible() {
		t.Fatal("M on a local session did not open the move menu")
	}
	if len(home.groupDialog.moveExtras) != 1 {
		t.Fatalf("moveExtras = %+v, want one remote move target", home.groupDialog.moveExtras)
	}
	target := home.groupDialog.moveExtras[0]
	if target.Kind != MoveTargetRemote || target.RemoteName != "lab" || !strings.Contains(target.Label, "lab") {
		t.Fatalf("remote move target = %+v", target)
	}

	// Selecting the remote entry and confirming probes the source instead of
	// moving within the local group tree.
	home.groupDialog.selected = len(home.groupDialog.groupPaths)
	model, cmd := home.handleGroupDialogKey(tea.KeyMsg{Type: tea.KeyEnter})
	if _, ok := model.(*Home); !ok {
		t.Fatalf("unexpected model type %T", model)
	}
	if cmd == nil {
		t.Fatal("Enter on remote move target returned a nil probe cmd")
	}
	if home.groupDialog.IsVisible() {
		t.Fatal("move menu stayed open after selecting a remote target")
	}
	if home.instances[0].GroupPath != "work" {
		t.Fatalf("local group mutated by cross-host selection: %q", home.instances[0].GroupPath)
	}
}

func TestShiftMMoveMenuOffersLocalForRemoteSession(t *testing.T) {
	home := armHomeWithOneRemoteSessionInGroups(t)

	if _, _ = home.handleMainKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'M'}}); !home.groupDialog.IsVisible() {
		t.Fatal("M on a remote session did not open the move menu")
	}
	if len(home.groupDialog.moveExtras) != 1 {
		t.Fatalf("moveExtras = %+v, want one local move target", home.groupDialog.moveExtras)
	}
	target := home.groupDialog.moveExtras[0]
	if target.Kind != MoveTargetLocal || !strings.Contains(target.Label, "local") {
		t.Fatalf("local move target = %+v", target)
	}

	home.groupDialog.selected = len(home.groupDialog.groupPaths)
	_, cmd := home.handleGroupDialogKey(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("Enter on local move target returned a nil probe cmd")
	}
	if home.groupDialog.IsVisible() {
		t.Fatal("move menu stayed open after selecting local target")
	}
}

func TestSessionMoveBusyProbeAsksBeforeCancellingShellCommand(t *testing.T) {
	withTempAgentDeckHome(t, "")
	home := NewHome()
	home.width = 120
	home.height = 40
	home.initialLoading = false
	intent := sessionMoveIntent{
		direction:       moveSessionFromRemote,
		remoteName:      "lab",
		remoteSessionID: "remote-id-xyz",
		title:           "remote session",
	}
	info := session.SessionTransferInfo{
		ID:       intent.remoteSessionID,
		Title:    intent.title,
		Tool:     "shell",
		Status:   string(session.StatusRunning),
		Running:  true,
		Busy:     true,
		Activity: "shell",
	}
	if _, cmd := home.handleSessionMoveProbe(sessionMoveProbeMsg{intent: intent, info: info}); cmd != nil {
		t.Fatal("busy probe started the move before confirmation")
	}
	if !home.confirmDialog.IsVisible() || home.confirmDialog.GetConfirmType() != ConfirmMoveSessionBusy {
		t.Fatalf("confirm dialog visible=%v type=%v, want busy-move confirmation", home.confirmDialog.IsVisible(), home.confirmDialog.GetConfirmType())
	}
	if home.pendingSessionMove == nil {
		t.Fatal("pending move was not retained for confirmation")
	}
	view := stripAnsi(home.confirmDialog.View())
	if !strings.Contains(view, "running a shell command") || !strings.Contains(view, "Cancel Command & Move") {
		t.Fatalf("busy shell confirmation missing its activity/action:\n%s", view)
	}
	cmd := home.confirmAction()
	if cmd == nil {
		t.Fatal("confirming the busy move returned a nil move cmd")
	}
	if home.confirmDialog.IsVisible() || home.pendingSessionMove != nil {
		t.Fatal("confirmation did not clear after confirming")
	}
}

func TestSessionMoveProbeNotBusyStartsMoveWithoutConfirmation(t *testing.T) {
	withTempAgentDeckHome(t, "")
	home := NewHome()
	home.width = 120
	home.height = 40
	home.initialLoading = false
	intent := sessionMoveIntent{
		direction:      moveSessionToRemote,
		remoteName:     "lab",
		localSessionID: "local-idle-1",
		title:          "idle session",
	}
	info := session.SessionTransferInfo{
		ID:     intent.localSessionID,
		Title:  intent.title,
		Tool:   "shell",
		Status: string(session.StatusIdle),
	}
	if _, cmd := home.handleSessionMoveProbe(sessionMoveProbeMsg{intent: intent, info: info}); cmd == nil {
		t.Fatal("idle probe did not start the move")
	}
	if home.confirmDialog.IsVisible() {
		t.Fatal("idle probe opened a confirmation")
	}
}

func TestSessionMoveBusyProbeAsksBeforeCancellingTurn(t *testing.T) {
	withTempAgentDeckHome(t, "")
	home := NewHome()
	home.width = 120
	home.height = 40
	home.initialLoading = false
	intent := sessionMoveIntent{
		direction:      moveSessionToRemote,
		remoteName:     "lab",
		localSessionID: "local-1",
		title:          "local session",
	}
	info := session.SessionTransferInfo{
		ID:       intent.localSessionID,
		Title:    intent.title,
		Tool:     "claude",
		Status:   string(session.StatusRunning),
		Running:  true,
		Busy:     true,
		Activity: "turn",
	}
	if _, cmd := home.handleSessionMoveProbe(sessionMoveProbeMsg{intent: intent, info: info}); cmd != nil {
		t.Fatal("busy probe started the move before confirmation")
	}
	view := stripAnsi(home.confirmDialog.View())
	if !strings.Contains(view, "mid-turn") || !strings.Contains(view, "Cancel Turn & Move") {
		t.Fatalf("busy turn confirmation missing its activity/action:\n%s", view)
	}
	home.dismissConfirmDialog()
	if home.pendingSessionMove != nil || home.confirmDialog.IsVisible() {
		t.Fatal("dismissing busy confirmation did not clear pending move")
	}
}
