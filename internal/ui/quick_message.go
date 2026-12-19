package ui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

type promptDeliveryMsg struct{ err error }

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
// through that remote's own `agent-deck session send` over SSH. Send delivers
// with --no-wait; Queue uses the remote's durable --queue so the SSH call
// returns at once and the queued send lives on the remote host.
func quickRemoteMessageCmd(remoteName string, rs *session.RemoteSessionInfo, msg promptSubmitMsg) tea.Cmd {
	if rs == nil || !session.ValidRemoteSessionID(msg.remoteSessionID) {
		return func() tea.Msg {
			return promptDeliveryMsg{err: fmt.Errorf("message delivery failed: invalid remote session id %q", msg.remoteSessionID)}
		}
	}
	args := quickRemoteMessageArgs(msg.remoteSessionID, msg.queue, msg.text)
	return func() tea.Msg {
		if err := runRemoteSessionSend(remoteName, args, msg.text); err != nil {
			return promptDeliveryMsg{err: err}
		}
		return promptDeliveryMsg{}
	}
}

// quickRemoteMessageArgs builds the remote `session send` argv. The message
// digest guards against a cut stdin upload; flags stay before `--` so a
// session id can never be read as an option on the remote.
func quickRemoteMessageArgs(sessionID string, queue bool, text string) []string {
	args := []string{"session", "send"}
	if queue {
		args = append(args, "--queue")
	} else {
		args = append(args, "--no-wait")
	}
	args = append(args, "--message-sha256="+remoteMessageSHA256(text))
	return append(args, "--message-file", "-", "--", sessionID)
}

const (
	// remoteSendTimeout bounds one remote send/draft SSH invocation so a stuck
	// link cannot hold a goroutine and ssh child forever.
	remoteSendTimeout = 2 * time.Minute
	// remoteSendCaptureLimit caps the stdout/stderr kept for error reporting.
	remoteSendCaptureLimit = 64 << 10
	remoteSendErrorWidth   = 240
)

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

// runRemoteSessionSend runs a remote agent-deck command with a message on
// stdin. It is a variable so tests can observe delivery without SSH.
var runRemoteSessionSend = func(remoteName string, args []string, text string) error {
	runner, err := remoteRunnerFor(remoteName)
	if err != nil {
		return fmt.Errorf("message delivery failed: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), remoteSendTimeout)
	defer cancel()
	stdout := &remoteCappedBuffer{max: remoteSendCaptureLimit}
	stderr := &remoteCappedBuffer{max: remoteSendCaptureLimit}
	runErr := runner.RunIO(ctx, strings.NewReader(text), stdout, stderr, args...)
	if runErr == nil {
		return nil
	}
	detail := remoteSendErrorDetail(stderr.String(), stdout.String())
	if detail != "" {
		return fmt.Errorf("message delivery failed on %s: %w: %s", remoteName, runErr, detail)
	}
	return fmt.Errorf("message delivery failed on %s: %w", remoteName, runErr)
}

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
