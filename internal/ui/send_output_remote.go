package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// getSendOutputContent reads the last response (or pane fallback) of a local
// or remote source session for the "x" send-output action.
func getSendOutputContent(source sendOutputEndpoint, peers []*session.Instance) (string, error) {
	if source.isRemote() {
		if !source.valid() {
			return "", fmt.Errorf("no output available for this session")
		}
		return fetchRemoteOutputContent(source.remoteName, source.remote.ID)
	}
	if source.local == nil {
		return "", fmt.Errorf("no output available for this session")
	}
	return getSessionContent(source.local, peers)
}

// fetchRemoteOutputContent fetches a remote session's last response through
// `session output --json`, falling back to its cleaned pane text when the
// remote has no transcript response yet. It is a variable so tests can observe
// the source fetch without SSH.
var fetchRemoteOutputContent = func(remoteName, sessionID string) (string, error) {
	if !session.ValidRemoteSessionID(sessionID) {
		return "", fmt.Errorf("invalid remote session id %q", sessionID)
	}
	runner, err := remoteRunnerFor(remoteName)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), remoteOutputTimeout)
	defer cancel()
	content, outputErr := runner.FetchSessionOutput(ctx, sessionID)
	if outputErr == nil && strings.TrimSpace(content) != "" {
		return content, nil
	}
	pane, paneErr := runner.FetchSessionPane(ctx, sessionID)
	if paneErr == nil {
		pane = strings.TrimSpace(termtext.CleanText(pane))
		if pane != "" {
			return pane, nil
		}
	}
	if outputErr != nil {
		return "", boundedRemoteError("fetching output", remoteName, outputErr)
	}
	if paneErr != nil {
		return "", boundedRemoteError("fetching output", remoteName, paneErr)
	}
	return "", fmt.Errorf("no output available for this session")
}

// remoteOutputTimeout bounds one remote source-content fetch (response plus
// pane fallback) so a hung link cannot hold the command forever.
const remoteOutputTimeout = 2 * time.Minute

// sendWrappedOutputToEndpoint places wrapped session content into the
// target's composer without submitting. Local targets use the same tmux
// transport as before; remote targets run the remote's own
// `session send --draft` over SSH with the text on stdin.
func sendWrappedOutputToEndpoint(target sendOutputEndpoint, wrapped string) error {
	if !target.isRemote() {
		if target.local == nil {
			return fmt.Errorf("target session has no tmux pane")
		}
		tmuxSession := target.local.GetTmuxSession()
		if tmuxSession == nil {
			return fmt.Errorf("target session has no tmux pane")
		}
		if err := pasteOutputInto(tmuxSession, target.local.Tool, wrapped); err != nil {
			return fmt.Errorf("send failed: %w", err)
		}
		return nil
	}
	if !target.valid() {
		return fmt.Errorf("invalid remote session id")
	}
	args := []string{
		"session", "send", "--draft",
		"--message-sha256=" + remoteMessageSHA256(wrapped),
		"--message-file", "-", "--", target.remote.ID,
	}
	return runRemoteSessionSend(target.remoteName, args, wrapped)
}

// snapshotRemoteSessionsForOutput copies the cached remote session rows for
// the send-output picker without holding the cache lock while the dialog runs.
func (h *Home) snapshotRemoteSessionsForOutput() map[string][]session.RemoteSessionInfo {
	h.remoteSessionsMu.RLock()
	defer h.remoteSessionsMu.RUnlock()
	if len(h.remoteSessions) == 0 {
		return nil
	}
	out := make(map[string][]session.RemoteSessionInfo, len(h.remoteSessions))
	for name, rows := range h.remoteSessions {
		out[name] = append([]session.RemoteSessionInfo(nil), rows...)
	}
	return out
}
