package ui

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// remoteMoveTargets lists every configured remote as a cross-host move
// destination for the local session's Shift+M menu.
func remoteMoveTargets() []MoveTarget {
	cfg, err := session.LoadUserConfig()
	if err != nil || cfg == nil || len(cfg.Remotes) == 0 {
		return nil
	}
	names := make([]string, 0, len(cfg.Remotes))
	for name := range cfg.Remotes {
		names = append(names, name)
	}
	sort.Strings(names)
	targets := make([]MoveTarget, 0, len(names))
	for _, name := range names {
		targets = append(targets, MoveTarget{
			Kind:       MoveTargetRemote,
			Label:      "Move to remote: " + name,
			RemoteName: name,
		})
	}
	return targets
}

// localMoveExtras lists the cross-host destinations offered on a remote
// session's Shift+M menu: bringing the session to this machine.
func (h *Home) localMoveExtras() []MoveTarget {
	return []MoveTarget{{
		Kind:  MoveTargetLocal,
		Label: "Move to this machine (local)",
	}}
}

// probeSessionMove checks the source session's activity before a cross-host
// move. The local probe runs off the UI goroutine; the remote one asks the
// remote deck for fresh status rather than trusting a cached listing.
func (h *Home) probeSessionMove(intent sessionMoveIntent) tea.Cmd {
	profile := h.profile
	return func() tea.Msg {
		if intent.direction == moveSessionFromRemote {
			runner, err := remoteRunnerFor(intent.remoteName)
			if err != nil {
				return sessionMoveProbeMsg{intent: intent, err: err}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			info, err := runner.TransferInfo(ctx, intent.remoteSessionID)
			if err != nil {
				return sessionMoveProbeMsg{intent: intent, err: err}
			}
			return sessionMoveProbeMsg{intent: intent, info: *info}
		}
		info, err := session.ProbeLocalSessionTransfer(profile, intent.localSessionID)
		return sessionMoveProbeMsg{intent: intent, info: info, err: err}
	}
}

// moveSessionCmd performs the cross-host move. cancelBusy is true only after
// the user confirmed cancelling an active turn or shell command.
func (h *Home) moveSessionCmd(intent sessionMoveIntent, cancelBusy bool) tea.Cmd {
	profile := h.profile
	if intent.direction == moveSessionFromRemote {
		h.setRemotePending(intent.remoteSessionID, "moving…")
	}
	return func() tea.Msg {
		opts := session.SessionTransferOptions{CancelBusy: cancelBusy}
		if intent.direction == moveSessionFromRemote {
			result, err := session.MoveRemoteSessionToLocal(context.Background(), profile, intent.remoteName, intent.remoteSessionID, opts)
			return sessionMoveResultMsg{intent: intent, result: result, err: err}
		}
		result, err := session.MoveLocalSessionToRemote(context.Background(), profile, intent.remoteName, intent.localSessionID, opts)
		return sessionMoveResultMsg{intent: intent, result: result, err: err}
	}
}

func (h *Home) promptBusySessionMove(intent sessionMoveIntent, info session.SessionTransferInfo) {
	h.pendingSessionMove = &intent
	h.confirmDialog.SetSize(h.width, h.height)
	h.confirmDialog.ShowMoveSessionBusy(intent.title, intent.fromLabel(), intent.toLabel(), info.Activity)
}

func (h *Home) handleSessionMoveProbe(msg sessionMoveProbeMsg) (tea.Model, tea.Cmd) {
	if msg.err != nil {
		h.setError(fmt.Errorf("cannot move %q: %w", msg.intent.title, msg.err))
		return h, nil
	}
	if msg.info.Busy {
		h.promptBusySessionMove(msg.intent, msg.info)
		return h, nil
	}
	return h, h.moveSessionCmd(msg.intent, false)
}

func (h *Home) handleSessionMoveResult(msg sessionMoveResultMsg) (tea.Model, tea.Cmd) {
	var busy *session.TransferBusyError
	if errors.As(msg.err, &busy) {
		if msg.intent.direction == moveSessionFromRemote {
			h.setRemotePending(msg.intent.remoteSessionID, "")
		}
		h.promptBusySessionMove(msg.intent, busy.Info)
		return h, nil
	}
	h.pendingSessionMove = nil
	if msg.intent.direction == moveSessionFromRemote {
		h.setRemotePending(msg.intent.remoteSessionID, "")
		h.noteRemoteActionSettled(msg.intent.remoteName)
	}
	if msg.err != nil {
		h.setError(fmt.Errorf("failed to move %q: %w", msg.intent.title, msg.err))
		if msg.intent.direction == moveSessionFromRemote {
			return h, h.fetchRemoteSessions
		}
		// The local source may have been stopped before the remote refused
		// the import; reload so the row shows its real state.
		state := h.preserveState()
		return h, h.sessionLoadCmd(&state, false)
	}
	if msg.result == nil {
		h.setError(fmt.Errorf("failed to move %q: no result", msg.intent.title))
		return h, nil
	}
	h.invalidatePreviewCache(msg.intent.localSessionID)
	h.invalidatePreviewCache(msg.intent.remoteSessionID)
	if msg.intent.direction == moveSessionFromRemote {
		h.dropRemoteSession(msg.intent.remoteName, msg.intent.remoteSessionID)
	}
	state := h.preserveState()
	cmd := tea.Batch(h.sessionLoadCmd(&state, false), h.fetchRemoteSessions)
	h.setNotice("moved %q from %s to %s", msg.result.Title, msg.result.From, msg.result.To)
	if len(msg.result.Warnings) > 0 {
		h.confirmDialog.SetSize(h.width, h.height)
		h.confirmDialog.ShowNotice("Session moved with warnings", strings.Join(msg.result.Warnings, "\n"))
	}
	return h, cmd
}
