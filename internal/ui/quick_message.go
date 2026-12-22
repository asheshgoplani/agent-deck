package ui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/remotechat"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

type promptDeliveryMsg struct {
	notice string
	err    error
}

// quickMessageCmd uses the session-bound API for OpenCode 2 queueing, and
// session send's readiness, draft protection, and reporting for terminal delivery.
// Other queue requests wait for turn end rather than using durable delivery retry.
func quickMessageCmd(profile string, inst *session.Instance, msg promptSubmitMsg) tea.Cmd {
	tool := inst.GetToolThreadSafe()                 // a web PATCH writes it under the lock (#3639)
	openCode2 := inst.SupportsOpenCodeQueueFor(tool) // the tool read above, never live (#3639)
	args := quickMessageArgs(profile, msg)
	if msg.queue && session.IsClaudeCompatible(tool) {
		// Enter is Claude's native queue action, even during generation.
		args = quickMessageArgs(profile, promptSubmitMsg{instanceID: msg.instanceID})
	}
	return func() tea.Msg {
		if msg.queue && openCode2 {
			// A session-bound API request cannot drift to another tmux pane or
			// submit into a replacement shell. Never fall back to terminal keys.
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			return promptDeliveryMsg{err: inst.QueueOpenCodePrompt(ctx, msg.text)}
		}
		// Send never interrupts: a busy Claude composer queues the message, as
		// `o` did before this composer existed (#1410, #2652). session send owns
		// the draft guard and the per-session send lock, so no keys are sent here.
		if err := quickMessageRunSend(args, msg.text); err != nil {
			return promptDeliveryMsg{err: err}
		}
		return promptDeliveryMsg{}
	}
}

// quickRemoteMessageCmd sends a message to a session on a configured remote
// through the shared remotechat SSH delivery path (`o` -> SendNow,
// `Q` -> SendQueued with an idempotency key). It reuses remotechat's status
// classification (sent, pending, refused, unknown after timeout) and never
// retries automatically.
func quickRemoteMessageCmd(remoteName string, rs *session.RemoteSessionInfo, msg promptSubmitMsg) tea.Cmd {
	if rs == nil || !validRemoteTargetID(msg.remoteSessionID) {
		return func() tea.Msg {
			return promptDeliveryMsg{err: fmt.Errorf("message delivery failed: invalid remote session id %q", msg.remoteSessionID)}
		}
	}
	title := rs.Title
	return func() tea.Msg {
		notice, err := runRemoteQuickMessage(remoteName, title, msg.remoteSessionID, msg.queue, msg.text)
		return promptDeliveryMsg{notice: notice, err: err}
	}
}

// validRemoteTargetID enforces both session.ValidRemoteSessionID and no
// leading '-' so an id can never be mistaken for a CLI flag or rejected by
// remotechat.
func validRemoteTargetID(sessionID string) bool {
	return session.ValidRemoteSessionID(sessionID) && !strings.HasPrefix(sessionID, "-")
}

// remoteSendTimeout bounds one remote send/draft SSH invocation so a stuck
// link cannot hold a goroutine and ssh child forever. Variable for tests.
var remoteSendTimeout = 2 * time.Minute

const (
	// remoteSendCaptureLimit caps the stderr kept for error reporting.
	remoteSendCaptureLimit = 64 << 10
	remoteSendErrorWidth   = 240
)

// runRemoteQuickMessage executes one non-retrying remote `o` or `Q` delivery
// through remotechat.SSHRemote. Variable so unit tests can intercept without SSH.
var runRemoteQuickMessage = func(remoteName, targetTitle, sessionID string, queue bool, text string) (string, error) {
	runner, err := remoteRunnerFor(remoteName)
	if err != nil {
		return "", fmt.Errorf("message delivery failed: %w", err)
	}
	client := &remotechat.SSHRemote{Runner: runner}
	ctx, cancel := context.WithTimeout(context.Background(), remoteSendTimeout)
	defer cancel()

	var res remotechat.DeliveryResult
	if queue {
		key, keyErr := remotechat.NewIntentID(time.Now())
		if keyErr != nil {
			return "", fmt.Errorf("message delivery failed: %w", keyErr)
		}
		res = client.SendQueued(ctx, sessionID, text, key)
	} else {
		res = client.SendNow(ctx, sessionID, text)
	}
	return formatRemoteDeliveryOutcome(remoteName, targetTitle, false, res)
}

// formatRemoteDeliveryOutcome turns remotechat's four delivery states (sent,
// pending, refused, unknown) into one consistent footer notice or error.
func formatRemoteDeliveryOutcome(remoteName, targetTitle string, isDraft bool, res remotechat.DeliveryResult) (string, error) {
	cleanRemote := termtext.CleanField(remoteName)
	cleanTitle := termtext.CleanField(targetTitle)
	noun := "message"
	if isDraft {
		noun = "draft"
	}
	switch res.State {
	case remotechat.DeliverySent:
		if isDraft {
			return "", nil
		}
		if res.Unconfirmed {
			if cleanTitle != "" {
				return fmt.Sprintf("Sent message to '%s' on %s (not confirmed)", cleanTitle, cleanRemote), nil
			}
			return fmt.Sprintf("Sent message on %s (not confirmed)", cleanRemote), nil
		}
		if cleanTitle != "" {
			return fmt.Sprintf("Sent message to '%s' on %s", cleanTitle, cleanRemote), nil
		}
		return fmt.Sprintf("Sent message on %s", cleanRemote), nil
	case remotechat.DeliveryPending:
		if res.SendID != "" {
			if cleanTitle != "" {
				return fmt.Sprintf("Queued message for '%s' on %s (pending, id %s)", cleanTitle, cleanRemote, res.SendID), nil
			}
			return fmt.Sprintf("Queued message on %s (pending, id %s)", cleanRemote, res.SendID), nil
		}
		if cleanTitle != "" {
			return fmt.Sprintf("Queued message for '%s' on %s (pending)", cleanTitle, cleanRemote), nil
		}
		return fmt.Sprintf("Queued message on %s (pending)", cleanRemote), nil
	case remotechat.DeliveryRefused:
		if errors.Is(res.Err, remotechat.ErrUnsupported) {
			if isDraft {
				return "", fmt.Errorf("cannot guarantee a draft on %s; update agent-deck on %s (agent-deck remote update %s)", cleanRemote, cleanRemote, cleanRemote)
			}
			return "", fmt.Errorf("cannot send to %s; update agent-deck on %s (agent-deck remote update %s)", cleanRemote, cleanRemote, cleanRemote)
		}
		detail := firstRemoteErrorLine(res.Detail)
		if detail != "" {
			return "", fmt.Errorf("%s refused on %s: %s", noun, cleanRemote, detail)
		}
		return "", fmt.Errorf("%s refused on %s", noun, cleanRemote)
	default: // remotechat.DeliveryUnknown
		if errors.Is(res.Err, context.DeadlineExceeded) {
			return "", fmt.Errorf("no answer from %s within %s; the %s may or may not have arrived — check the remote session before sending again", cleanRemote, remoteSendTimeout, noun)
		}
		detail := firstRemoteErrorLine(res.Detail)
		if detail != "" {
			return "", fmt.Errorf("%s delivery to %s unknown (%s); the %s may or may not have arrived — check the remote session before sending again", noun, cleanRemote, detail, noun)
		}
		return "", fmt.Errorf("%s delivery to %s unknown; the %s may or may not have arrived — check the remote session before sending again", noun, cleanRemote, noun)
	}
}

// remoteMessageSHA256 is the digest --message-sha256 expects: the remote
// trims trailing newlines when it reads --message-file.
func remoteMessageSHA256(text string) string {
	sum := sha256.Sum256([]byte(strings.TrimRight(text, "\r\n")))
	return hex.EncodeToString(sum[:])
}

// remoteCappedBuffer keeps at most max bytes and accepts the rest without
// storing it, so a chatty remote cannot grow memory unboundedly.
type remoteCappedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *remoteCappedBuffer) Write(p []byte) (int, error) {
	if b.max <= 0 {
		b.max = remoteSendCaptureLimit
	}
	if room := b.max - b.buf.Len(); room > 0 {
		if len(p) > room {
			_, _ = b.buf.Write(p[:room])
		} else {
			_, _ = b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *remoteCappedBuffer) String() string { return b.buf.String() }

// remoteSendErrorDetail picks the first non-empty line the remote printed,
// cleaned of terminal controls and bounded for the footer.
func remoteSendErrorDetail(stderr, stdout string) string {
	if line := firstRemoteErrorLine(stderr); line != "" {
		return line
	}
	return firstRemoteErrorLine(stdout)
}

func firstRemoteErrorLine(raw string) string {
	for _, line := range strings.Split(termtext.CleanText(raw), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			return truncateDisplay(line, remoteSendErrorWidth, "…")
		}
	}
	return ""
}

// boundedRemoteError builds a single-line remote error preserving the remote
// name and the start of its diagnostic, without wrapping raw multi-line text.
func boundedRemoteError(prefix, remoteName string, err error) error {
	if line := firstRemoteErrorLine(err.Error()); line != "" {
		return fmt.Errorf("%s from %s: %s", prefix, remoteName, line)
	}
	return fmt.Errorf("%s from %s: %w", prefix, remoteName, err)
}

// quickMessageRunSend runs `agent-deck session send` with the message on
// stdin. It is a variable so tests can observe delivery without a subprocess.
var quickMessageRunSend = func(args []string, text string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, args...)
	cmd.Stdin = strings.NewReader(text)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("message delivery failed: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}

// quickMessageArgs chooses immediate delivery or turn-end deferral for session send.
func quickMessageArgs(profile string, msg promptSubmitMsg) []string {
	args := []string{"--profile", profile, "session", "send", msg.instanceID, "--message-file", "-"}
	if msg.queue {
		return append(args, "--defer-if-busy")
	}
	return append(args, "--no-wait")
}
