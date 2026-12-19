package desknotify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/childenv"
)

// commandTimeout bounds one run of the user's [notifications] command hook,
// and soundTimeout one run of the configured sound player. Both run off the
// daemon's poll loop, so these bound how long a stuck program can keep a
// goroutine (and a process) alive, not how long the daemon waits. A var so
// tests can shorten it.
var (
	commandTimeout = 10 * time.Second
	soundTimeout   = 10 * time.Second
)

// waitDelay bounds how long Wait keeps reading the pipes after the process
// was killed, in case a grandchild still holds them open.
const waitDelay = 2 * time.Second

// maxCapturedOutput caps what is kept of a hook's stdout and stderr. The
// output is only logged; a chatty hook must not grow the daemon's memory.
const maxCapturedOutput = 4096

// Event is the JSON document a [notifications] command hook receives on stdin.
//
// Title and Message are text the agent can influence (Claude's conversation
// name sync sets titles; Message is the agent's own last reply), so a
// receiver must treat them as untrusted input: never pass them to a shell or
// eval them. Nothing from a session is ever placed in the hook's argv.
type Event struct {
	// Version is the payload schema version, 1 today.
	Version int `json:"version"`
	// Event is the kind of alert: "attention" (a session needs the operator).
	Event           string `json:"event"`
	ID              string `json:"id"`
	Title           string `json:"title"`
	Profile         string `json:"profile"`
	From            string `json:"from,omitempty"`
	To              string `json:"to"`
	ParentSessionID string `json:"parent_session_id,omitempty"`
	TmuxSession     string `json:"tmux_session,omitempty"`
	Tool            string `json:"tool,omitempty"`
	Timestamp       string `json:"timestamp,omitempty"`
	// Message is the session's last assistant reply when it could be read,
	// truncated. Untrusted text.
	Message string `json:"message,omitempty"`
}

// JSON renders the event with Version and Event filled in.
func (e Event) JSON() ([]byte, error) {
	if e.Version == 0 {
		e.Version = 1
	}
	if e.Event == "" {
		e.Event = "attention"
	}
	return json.Marshal(e)
}

// CommandResult is what a hook run produced, for logging only.
type CommandResult struct {
	Stdout string
	Stderr string
}

// killGroupOnCancel runs cmd as the leader of its own process group and makes
// the context's cancel SIGKILL the whole group, so a timed-out wrapper script
// cannot leave its player or helper children running. Cancel only fires
// before Wait has reaped the leader, so the group id cannot have been reused.
func killGroupOnCancel(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = waitDelay
}

// runBounded runs cmd and folds the outcomes a caller cares about into one
// error: nil for a clean exit, including a program that exited 0 but left a
// background child holding its output open (exec.ErrWaitDelay), and a
// timeout error when ctx expired.
func runBounded(ctx context.Context, cmd *exec.Cmd, timeout time.Duration, what string) error {
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return fmt.Errorf("%s timed out after %s: %w", what, timeout, ctx.Err())
	}
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// cappedBuffer keeps the first max bytes written and drops the rest.
type cappedBuffer struct {
	buf bytes.Buffer
	max int
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); room > 0 {
		if len(p) > room {
			c.buf.Write(p[:room])
		} else {
			c.buf.Write(p)
		}
	}
	return len(p), nil
}

// RunCommand runs the user's hook argv with payload on stdin. No shell is
// involved: argv[0] is executed directly and the remaining elements are
// passed unchanged. The run is bounded by commandTimeout. An empty argv is a
// no-op. The result is for logging; callers must not show it to the user.
func RunCommand(argv []string, payload []byte) (CommandResult, error) {
	if len(argv) == 0 || argv[0] == "" {
		return CommandResult{}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), commandTimeout)
	defer cancel()

	stdout := &cappedBuffer{max: maxCapturedOutput}
	stderr := &cappedBuffer{max: maxCapturedOutput}
	// #nosec G204 -- argv is the operator's own [notifications] command from
	// config.toml, executed without a shell. Session data goes to stdin only.
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin = bytes.NewReader(payload)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.Env = childenv.WithoutClaudeJobDir()
	killGroupOnCancel(cmd)
	err := runBounded(ctx, cmd, commandTimeout, "running notification command")
	return CommandResult{Stdout: stdout.buf.String(), Stderr: stderr.buf.String()}, err
}

// PlaySound runs the configured player argv with sound appended as its last
// argument, e.g. ["pw-play"] + "/usr/share/sounds/done.oga". No shell, bounded
// by soundTimeout, output discarded. Empty argv or empty sound is a no-op, so
// sound = "" turns sound off.
func PlaySound(argv []string, sound string) error {
	if len(argv) == 0 || argv[0] == "" || sound == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), soundTimeout)
	defer cancel()
	args := append(append([]string{}, argv[1:]...), sound)
	// #nosec G204 -- argv is the operator's own sound_command; the sound value
	// is their own config too, passed as one argv element without a shell.
	cmd := exec.CommandContext(ctx, argv[0], args...)
	cmd.Env = childenv.WithoutClaudeJobDir()
	killGroupOnCancel(cmd)
	return runBounded(ctx, cmd, soundTimeout, "playing notification sound")
}
