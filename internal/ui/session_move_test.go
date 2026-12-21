package ui

import (
	"errors"
	"strings"
	"testing"
	"time"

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

func TestShiftMMoveUsesCapturedSourceAfterCursorMoves(t *testing.T) {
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
	first := &session.Instance{
		ID: "local-source-a", Title: "source A", ProjectPath: "/tmp/a", GroupPath: "work", Tool: "claude",
	}
	second := &session.Instance{
		ID: "local-source-b", Title: "source B", ProjectPath: "/tmp/b", GroupPath: "work", Tool: "claude",
	}
	home.instances = []*session.Instance{first, second}
	home.flatItems = []session.Item{
		{Type: session.ItemTypeSession, Session: first},
		{Type: session.ItemTypeSession, Session: second},
	}
	home.cursor = 0
	if _, _ = home.handleMainKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'M'}}); !home.groupDialog.IsVisible() {
		t.Fatal("M on a local session did not open the move menu")
	}
	source := home.groupDialog.GetMoveSource()
	if source == nil || source.LocalSessionID != first.ID {
		t.Fatalf("captured move source = %+v, want %s", source, first.ID)
	}

	// The cursor now points at B and A disappears before Enter. The move must
	// refuse rather than silently moving B.
	home.instances = []*session.Instance{second}
	home.flatItems = home.flatItems[1:]
	home.cursor = 0
	home.groupDialog.selected = len(home.groupDialog.groupPaths)
	_, cmd := home.handleGroupDialogKey(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd != nil {
		t.Fatal("removed captured source still started a move")
	}
	if home.err == nil || !strings.Contains(home.err.Error(), "no longer exists") {
		t.Fatalf("error = %v, want missing captured source refusal", home.err)
	}
}

func TestSessionMoveResultPreservesUnrelatedPendingConfirmation(t *testing.T) {
	withTempAgentDeckHome(t, "")
	home := NewHome()
	home.width = 120
	home.height = 40
	home.initialLoading = false
	intentA := sessionMoveIntent{direction: moveSessionToRemote, remoteName: "lab", localSessionID: "move-a", title: "A"}
	intentB := sessionMoveIntent{direction: moveSessionFromRemote, remoteName: "lab", remoteSessionID: "move-b", title: "B"}
	home.pendingSessionMove = &intentB
	_, _ = home.handleSessionMoveResult(sessionMoveResultMsg{intent: intentA, err: errors.New("boom")})
	if home.pendingSessionMove == nil || !home.pendingSessionMove.same(intentB) {
		t.Fatalf("unrelated pending confirmation was cleared: %+v", home.pendingSessionMove)
	}
}

func TestSessionMoveTracksInFlightStateAndBlocksRestart(t *testing.T) {
	withTempAgentDeckHome(t, "")
	home := NewHome()
	home.width = 120
	home.height = 40
	home.initialLoading = false
	intent := sessionMoveIntent{direction: moveSessionToRemote, remoteName: "missing-remote", localSessionID: "missing-session", title: "missing"}
	cmd := home.moveSessionCmd(intent, false)
	if cmd == nil {
		t.Fatal("moveSessionCmd returned nil")
	}
	if len(home.movingSessions) != 1 || !home.sessionActionInFlight() {
		t.Fatalf("move not tracked as in-flight: %+v", home.movingSessions)
	}
	if reason := home.restartBlockReason(); !strings.Contains(reason, "session action") {
		t.Fatalf("restart reason = %q, want in-flight session action block", reason)
	}
	msg, ok := cmd().(sessionMoveResultMsg)
	if !ok {
		t.Fatalf("move cmd returned unexpected message %T", msg)
	}
	_, _ = home.handleSessionMoveResult(msg)
	if len(home.movingSessions) != 0 || home.sessionActionInFlight() {
		t.Fatalf("completed move still tracked as in-flight: %+v", home.movingSessions)
	}
}

func TestFinalShutdownWaitsForInFlightSessionMove(t *testing.T) {
	withTempAgentDeckHome(t, "")
	home := NewHome()
	home.width = 120
	home.height = 40
	home.initialLoading = false
	home.sessionMoveWG.Add(1)
	shutdown := home.performFinalShutdown(false)
	done := make(chan struct{})
	go func() {
		_ = shutdown()
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("shutdown returned while a move command was still in flight")
	case <-time.After(50 * time.Millisecond):
	}
	home.sessionMoveWG.Done()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not finish after the in-flight move ended")
	}
}

func TestSessionMoveIntentKeyUsesLocalSourceNotDestination(t *testing.T) {
	a := sessionMoveIntent{direction: moveSessionToRemote, remoteName: "lab-a", localSessionID: "local-same"}
	b := sessionMoveIntent{direction: moveSessionToRemote, remoteName: "lab-b", localSessionID: "local-same"}
	if a.key() != b.key() {
		t.Fatalf("local source keys differ by destination: %q vs %q", a.key(), b.key())
	}
	if a.same(b) {
		t.Fatal("same() must stay destination-sensitive")
	}
}

func TestSessionMoveClosedRejectsLateProbeAndStart(t *testing.T) {
	withTempAgentDeckHome(t, "")
	home := NewHome()
	home.width = 120
	home.height = 40
	home.initialLoading = false
	home.sessionMoveClosed = true
	intent := sessionMoveIntent{direction: moveSessionToRemote, remoteName: "lab", localSessionID: "late-id", title: "late"}
	info := session.SessionTransferInfo{ID: "late-id", Title: "late", Tool: "shell", Running: true, Busy: true, Activity: "shell"}
	if _, cmd := home.handleSessionMoveProbe(sessionMoveProbeMsg{intent: intent, info: info}); cmd != nil {
		t.Fatal("late probe started a move after admission closed")
	}
	if home.confirmDialog.IsVisible() || home.pendingSessionMove != nil || len(home.movingSessions) != 0 {
		t.Fatalf("late probe changed shutdown state: visible=%v pending=%+v moving=%+v", home.confirmDialog.IsVisible(), home.pendingSessionMove, home.movingSessions)
	}
	if cmd := home.moveSessionCmd(intent, false); cmd == nil {
		t.Fatal("closed moveSessionCmd returned nil cmd")
	} else if msg, ok := cmd().(sessionMoveResultMsg); !ok || !msg.notRegistered {
		t.Fatalf("closed move result = %#v, want notRegistered", msg)
	}
	if len(home.movingSessions) != 0 {
		t.Fatalf("closed move registered in-flight work: %+v", home.movingSessions)
	}
}

func TestSessionMoveDefersBusyPromptUntilOpenConfirmationCloses(t *testing.T) {
	withTempAgentDeckHome(t, "")
	home := NewHome()
	home.width = 120
	home.height = 40
	home.initialLoading = false
	home.confirmDialog.ShowRemoveSession("other-session", "Other")
	intent := sessionMoveIntent{direction: moveSessionToRemote, remoteName: "lab", localSessionID: "busy-a", title: "Busy A"}
	info := session.SessionTransferInfo{ID: "busy-a", Title: "Busy A", Tool: "shell", Running: true, Busy: true, Activity: "shell"}
	if _, cmd := home.handleSessionMoveProbe(sessionMoveProbeMsg{intent: intent, info: info}); cmd != nil {
		t.Fatal("busy probe started a move")
	}
	if home.confirmDialog.GetConfirmType() != ConfirmRemoveSession {
		t.Fatalf("open confirmation was replaced: type=%v", home.confirmDialog.GetConfirmType())
	}
	if home.pendingSessionMove != nil {
		t.Fatal("deferred busy prompt attached before its dialog was shown")
	}
	_, _ = home.handleConfirmDialogKey(tea.KeyMsg{Type: tea.KeyEsc})
	if !home.confirmDialog.IsVisible() || home.confirmDialog.GetConfirmType() != ConfirmMoveSessionBusy {
		t.Fatalf("deferred busy prompt not shown after close: visible=%v type=%v", home.confirmDialog.IsVisible(), home.confirmDialog.GetConfirmType())
	}
	if home.pendingSessionMove == nil || !home.pendingSessionMove.same(intent) {
		t.Fatalf("pending move = %+v, want deferred busy intent", home.pendingSessionMove)
	}
}

func TestSessionMoveUnresolvedShowsRetryIDUntilDismissed(t *testing.T) {
	withTempAgentDeckHome(t, "")
	home := NewHome()
	home.width, home.height = 90, 30
	intent := sessionMoveIntent{direction: moveSessionToRemote, remoteName: "lab", localSessionID: "moving-1", title: "work"}
	unresolved := &session.TransferUnresolvedError{TransferID: "transfer-123456789", Cause: errors.New("status unavailable")}
	_, _ = home.handleSessionMoveResult(sessionMoveResultMsg{intent: intent, err: unresolved})
	if !home.confirmDialog.IsVisible() || home.confirmDialog.GetConfirmType() != ConfirmNotice ||
		!strings.Contains(home.confirmDialog.noticeBody, "--transfer-id "+unresolved.TransferID) {
		t.Fatalf("missing persistent retry notice: %q", home.confirmDialog.noticeBody)
	}
}

func TestSessionMoveKeepsRemoteRowOnCleanupRefusalAndDefersWarnings(t *testing.T) {
	withTempAgentDeckHome(t, "")
	home := NewHome()
	home.width = 120
	home.height = 40
	home.initialLoading = false
	home.remoteSessions = map[string][]session.RemoteSessionInfo{
		"lab": {{ID: "remote-row-1", Title: "Remote Row"}},
	}
	home.confirmDialog.ShowRemoveSession("other-session", "Other")
	intent := sessionMoveIntent{
		direction: moveSessionFromRemote, remoteName: "lab", remoteSessionID: "remote-row-1", title: "Remote Row",
	}
	result := &session.SessionTransferResult{
		Success: true, ID: "remote-row-1", Title: "Remote Row", From: "remote:lab", To: "local",
		SourceRemoved: false, Warnings: []string{"source row on lab was not removed"},
	}
	_, _ = home.handleSessionMoveResult(sessionMoveResultMsg{intent: intent, result: result})
	if home.confirmDialog.GetConfirmType() != ConfirmRemoveSession {
		t.Fatalf("open confirmation was replaced by move warning: type=%v", home.confirmDialog.GetConfirmType())
	}
	if len(home.remoteSessions["lab"]) != 1 || home.remoteSessions["lab"][0].ID != "remote-row-1" {
		t.Fatalf("remote row dropped despite unconfirmed cleanup: %+v", home.remoteSessions["lab"])
	}
	_, _ = home.handleConfirmDialogKey(tea.KeyMsg{Type: tea.KeyEsc})
	if home.confirmDialog.GetConfirmType() != ConfirmNotice || !strings.Contains(home.confirmDialog.noticeBody, "not removed") {
		t.Fatalf("deferred warning notice = %+v", home.confirmDialog)
	}
}

func TestSessionMoveDropsRemoteRowOnlyWhenSourceRemoved(t *testing.T) {
	withTempAgentDeckHome(t, "")
	home := NewHome()
	home.width = 120
	home.height = 40
	home.initialLoading = false
	home.remoteSessions = map[string][]session.RemoteSessionInfo{
		"lab": {{ID: "remote-row-2", Title: "Remote Row"}},
	}
	intent := sessionMoveIntent{
		direction: moveSessionFromRemote, remoteName: "lab", remoteSessionID: "remote-row-2", title: "Remote Row",
	}
	result := &session.SessionTransferResult{
		Success: true, ID: "remote-row-2", Title: "Remote Row", From: "remote:lab", To: "local",
		SourceRemoved: true,
	}
	_, _ = home.handleSessionMoveResult(sessionMoveResultMsg{intent: intent, result: result})
	if len(home.remoteSessions["lab"]) != 0 {
		t.Fatalf("remote row not dropped after confirmed cleanup: %+v", home.remoteSessions["lab"])
	}
}
