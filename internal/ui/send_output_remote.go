package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/remotechat"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

const (
	// remoteOutputTimeout bounds one remote source-content fetch (response plus
	// pane fallback) so a hung link cannot hold the command forever.
	remoteOutputTimeout = 2 * time.Minute
	// remoteOutputCaptureLimit caps the raw JSON stdout buffered when reading
	// a remote session's output or pane (500 KiB transfer limit can expand up
	// to ~6x under JSON escaping). Oversized answers fail closed without
	// retrying through an unbounded transport.
	remoteOutputCaptureLimit = 4 << 20
	// crossHostDraftLockWait bounds waiting for a local target's send lock
	// before pasting untrusted cross-host output as a draft.
	crossHostDraftLockWait = 5 * time.Second
)

var errRemoteOutputTooLarge = errors.New("remote output exceeds capture limit")

// remoteStrictBuffer fails a write past max so an oversized remote answer
// stops buffering immediately instead of growing without bound.
type remoteStrictBuffer struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (b *remoteStrictBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.max {
		b.over = true
		return 0, errRemoteOutputTooLarge
	}
	return b.buf.Write(p)
}

func (b *remoteStrictBuffer) Bytes() []byte { return b.buf.Bytes() }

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
// remote has no transcript response yet. Both reads cap captured bytes and
// reject an answer that names a different session_id. It is a variable so
// tests can observe the source fetch without SSH.
var fetchRemoteOutputContent = func(remoteName, sessionID string) (string, error) {
	if !validRemoteTargetID(sessionID) {
		return "", fmt.Errorf("invalid remote session id %q", sessionID)
	}
	runner, err := remoteRunnerFor(remoteName)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), remoteOutputTimeout)
	defer cancel()

	content, fatal, outputErr := fetchBoundedRemoteSessionOutput(ctx, runner, remoteName, sessionID, false)
	if outputErr == nil && strings.TrimSpace(content) != "" {
		return content, nil
	}
	if fatal {
		return "", outputErr
	}
	pane, paneFatal, paneErr := fetchBoundedRemoteSessionOutput(ctx, runner, remoteName, sessionID, true)
	if paneErr == nil {
		pane = strings.TrimSpace(termtext.CleanText(pane))
		if pane != "" {
			return pane, nil
		}
	}
	if paneFatal {
		return "", paneErr
	}
	if outputErr != nil {
		return "", boundedRemoteError("fetching output", remoteName, outputErr)
	}
	if paneErr != nil {
		return "", boundedRemoteError("fetching output", remoteName, paneErr)
	}
	return "", fmt.Errorf("no output available for this session")
}

func fetchBoundedRemoteSessionOutput(ctx context.Context, runner *session.SSHRunner, remoteName, sessionID string, pane bool) (content string, fatal bool, err error) {
	args := []string{"session", "output", "--json"}
	if pane {
		args = append(args, "--pane")
	}
	args = append(args, "--", sessionID)
	out := &remoteStrictBuffer{max: remoteOutputCaptureLimit}
	errOut := &remoteCappedBuffer{max: remoteSendCaptureLimit}
	runErr := runner.RunIO(ctx, nil, out, errOut, args...)
	if out.over {
		return "", true, fmt.Errorf("fetching output from %s: response exceeded %d byte limit", termtext.CleanField(remoteName), remoteOutputCaptureLimit)
	}
	if ctx.Err() != nil {
		return "", true, fmt.Errorf("fetching output from %s timed out after %s", termtext.CleanField(remoteName), remoteOutputTimeout)
	}
	if runErr != nil {
		detail := remoteSendErrorDetail(errOut.String(), string(out.Bytes()))
		if detail != "" {
			return "", false, errors.New(detail)
		}
		return "", false, runErr
	}
	trimmed := bytes.TrimSpace(out.Bytes())
	if len(trimmed) == 0 {
		return "", false, nil
	}
	var parsed struct {
		SessionID string `json:"session_id"`
		Content   string `json:"content"`
	}
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return "", false, fmt.Errorf("failed to parse remote session output: %w", err)
	}
	if parsed.SessionID != "" && parsed.SessionID != sessionID {
		return "", true, fmt.Errorf("fetching output from %s: remote returned session %q instead of %q", termtext.CleanField(remoteName), termtext.CleanField(parsed.SessionID), sessionID)
	}
	return termtext.CleanText(parsed.Content), false, nil
}

// sendRemoteDraft pre-fills a remote agent composer through remotechat.SSHRemote.SendDraft
// (probing --draft, --require-input-prompt, and --message-sha256 first) and
// formats any refusal or unknown-after-timeout cleanly. Variable for tests.
var sendRemoteDraft = func(remoteName, sessionID, targetTitle, text string) error {
	runner, err := remoteRunnerFor(remoteName)
	if err != nil {
		return fmt.Errorf("draft delivery failed: %w", err)
	}
	client := &remotechat.SSHRemote{Runner: runner}
	ctx, cancel := context.WithTimeout(context.Background(), remoteSendTimeout)
	defer cancel()
	res := client.SendDraft(ctx, sessionID, text)
	_, err = formatRemoteDeliveryOutcome(remoteName, targetTitle, true, res)
	return err
}

// sendWrappedOutputToEndpoint places wrapped session content into the
// target's composer without submitting. Cross-host deliveries enforce a
// verified draft-capable agent composer on both local and remote destinations,
// use framed-only draft paste locally under the per-session send lock, and
// run guarded `session send --draft --require-input-prompt` remotely after
// confirming remote capability.
func sendWrappedOutputToEndpoint(target sendOutputEndpoint, wrapped string, crossHost bool) error {
	if !target.isRemote() {
		if target.local == nil {
			return fmt.Errorf("target session has no tmux pane")
		}
		tool := target.local.GetToolThreadSafe()
		if crossHost {
			if !session.SupportsDraftComposer(tool) {
				return fmt.Errorf("target session %q (%s) has no verified draft composer; cross-host output must stay a draft", termtext.CleanField(target.title()), termtext.CleanField(tool))
			}
			if err := target.local.PromptDeliveryError(); err != nil {
				return err
			}
		}
		tmuxSession := target.local.GetTmuxSession()
		if tmuxSession == nil {
			return fmt.Errorf("target session has no tmux pane")
		}
		if crossHost {
			lock, err := session.AcquireSendLock(target.local.ID, crossHostDraftLockWait)
			if err != nil {
				return fmt.Errorf("target session is busy: %w", err)
			}
			defer lock.Release()
			if err := pasteDraftInto(tmuxSession, tool, wrapped); err != nil {
				return fmt.Errorf("draft refused: %w", err)
			}
			return nil
		}
		if err := pasteOutputInto(tmuxSession, tool, wrapped); err != nil {
			return fmt.Errorf("send failed: %w", err)
		}
		return nil
	}
	if !target.valid() || !validRemoteTargetID(target.remote.ID) {
		return fmt.Errorf("invalid remote session id")
	}
	if !session.SupportsDraftComposer(target.remote.Tool) {
		return fmt.Errorf("target session %q on %s (%s) has no verified draft composer; cross-host output must stay a draft",
			termtext.CleanField(target.title()), termtext.CleanField(target.remoteName), termtext.CleanField(target.remote.Tool))
	}
	return sendRemoteDraft(target.remoteName, target.remote.ID, target.title(), wrapped)
}

// snapshotRemoteSessionsForOutput copies the cached remote session rows for
// the send-output picker without holding the cache lock while the dialog runs.
// Remotes currently in offline backoff are omitted as targets.
// remoteLatencyMu is sampled and released before remoteSessionsMu is acquired
// so the method never holds two locks at once or nests remoteSessionsMu.RLock().
func (h *Home) snapshotRemoteSessionsForOutput() map[string][]session.RemoteSessionInfo {
	h.remoteLatencyMu.RLock()
	var linkDown map[string]bool
	if len(h.remoteLatency) > 0 {
		linkDown = make(map[string]bool, len(h.remoteLatency))
		for name, lat := range h.remoteLatency {
			if lat.Offline && !lat.MeasuredAt.IsZero() && time.Since(lat.MeasuredAt) <= remoteLinkUpFreshness {
				linkDown[name] = true
			}
		}
	}
	h.remoteLatencyMu.RUnlock()

	h.remoteSessionsMu.RLock()
	defer h.remoteSessionsMu.RUnlock()
	if len(h.remoteSessions) == 0 {
		return nil
	}
	out := make(map[string][]session.RemoteSessionInfo, len(h.remoteSessions))
	for name, rows := range h.remoteSessions {
		if linkDown[name] {
			if _, offline := h.remoteOfflineLocked(name); offline {
				continue
			}
		}
		out[name] = append([]session.RemoteSessionInfo(nil), rows...)
	}
	return out
}
