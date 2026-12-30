package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/costs"
	"github.com/asheshgoplani/agent-deck/internal/optiming"
	"github.com/asheshgoplani/agent-deck/internal/sshcontrol"
	"github.com/asheshgoplani/agent-deck/internal/terminal"
	"github.com/asheshgoplani/agent-deck/internal/termreply"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/asheshgoplani/agent-deck/internal/update"
	"github.com/creack/pty"
	"golang.org/x/term"
)

// sshAttachReplyQuarantine matches attachReplyQuarantine in internal/tmux/pty.go.
// Keep these in sync — they cover the same class of terminal-reply bursts on
// their respective attach paths (local tmux vs SSH remote).
const sshAttachReplyQuarantine = 500 * time.Millisecond

// Bound draining pipes inherited by a surviving SSH ControlPersist process.
const sshWaitDelay = 100 * time.Millisecond

// sshMuxFallbackGrace is how long a read-only command waits, after the shared
// ControlMaster refuses its session, for OpenSSH's own in-call direct fallback
// before opening a dedicated connection (#2355). A healthy fallback lands in a
// few seconds even on a saturated master, and racing it only adds a login.
const sshMuxFallbackGrace = 8 * time.Second

// SSH ControlMaster sockets live in the per-user directory owned by
// internal/sshcontrol (/tmp/agent-deck-ssh-<uid>, verified private on every
// use) rather than the old shared /tmp/agent-deck-ssh.

// staleSocketProbeTimeout bounds the per-socket liveness dial in
// CleanStaleSSHSockets. It is deliberately short: a healthy master answers a
// Unix-socket connect essentially instantly (the listener is local), so a dial
// that does not connect within this window is treated as unreachable.
const staleSocketProbeTimeout = 250 * time.Millisecond

// CleanStaleSSHSockets removes orphaned SSH ControlMaster sockets from the
// control directory (#1421). When an SSH master process dies unexpectedly (remote
// agent-deck update restarts sshd, network drop, remote reboot), its
// ControlPath socket file is left behind on disk with no process listening on
// it. Because agent-deck uses ControlMaster=auto, the NEXT ssh invocation tries
// to reuse that stale socket and hangs indefinitely — ConnectTimeout only
// bounds the initial TCP dial, NOT the Unix-domain-socket connect to the mux.
// The result: fetchRemoteSessions (and `agent-deck remote sessions`) block
// forever and every remote session disappears from the TUI until restart.
//
// The cleanup probes each socket with a short net.DialTimeout. A live master
// answers the connect immediately; a stale socket cannot be connected to
// (connection refused — the listener is gone), so it is removed. Removing a
// stale socket is safe: the next ssh invocation simply opens a fresh master.
//
// Best-effort and fully defensive: an unreadable directory, a transient stat
// error, or a failed remove is swallowed (logged at debug), never fatal —
// leaving a socket in place is strictly better than blocking the caller.
// Non-socket files in the directory are ignored.
func CleanStaleSSHSockets() {
	if dir := sshcontrol.Dir(); dir != "" {
		cleanStaleSSHSocketsIn(dir)
	}
	// Masters started by an older release still sit in the shared legacy
	// directory. Sweep their stale sockets only when that directory is ours:
	// another user's directory is never read or written.
	if sshcontrol.OwnedByCurrentUser(sshcontrol.LegacyDir) {
		cleanStaleSSHSocketsIn(sshcontrol.LegacyDir)
	}
}

// cleanStaleSSHSocketsIn is the dir-parameterized core of CleanStaleSSHSockets,
// split out so tests can exercise the probe/remove logic against a temp dir
// instead of the per-user control directory (which a live agent-deck shares).
func cleanStaleSSHSocketsIn(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		// Directory missing (no remotes ever used) or unreadable: nothing to do.
		return
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		path := filepath.Join(dir, entry.Name())

		info, statErr := entry.Info()
		if statErr != nil {
			continue
		}
		// Only probe Unix sockets — skip regular files / anything unexpected.
		if info.Mode()&os.ModeSocket == 0 {
			continue
		}

		conn, dialErr := net.DialTimeout("unix", path, staleSocketProbeTimeout)
		if dialErr == nil {
			// A process is listening: the master is alive, keep the socket.
			_ = conn.Close()
			continue
		}
		// Only remove on a CONFIRMED-dead signal. A bare "dial failed" is not
		// enough: a timeout (busy master with a full accept backlog), EMFILE /
		// ENOMEM (local fd/memory exhaustion), or EACCES (transient permission)
		// do NOT prove the master is gone, and unlinking on those would tear
		// down a LIVE ControlMaster. ECONNREFUSED is the unambiguous "socket
		// file exists but nothing is listening" signal a dead master leaves;
		// ENOENT means it is already gone. Anything else: keep the socket and
		// log (#1421, Codex review).
		if !isStaleSocketDialErr(dialErr) {
			slog.Debug("ssh: ControlMaster socket probe inconclusive, keeping socket",
				slog.String("path", path), slog.String("err", dialErr.Error()))
			continue
		}
		// The listening master is gone. Remove the orphan so the next ssh
		// ControlMaster=auto opens a fresh master instead of hanging on it.
		if rmErr := os.Remove(path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			slog.Debug("ssh: failed to remove stale ControlMaster socket",
				slog.String("path", path), slog.String("err", rmErr.Error()))
		} else {
			slog.Debug("ssh: removed stale ControlMaster socket", slog.String("path", path))
		}
	}
}

// isStaleSocketDialErr reports whether a net.DialTimeout error against a Unix
// socket unambiguously means "the socket file exists but nothing is listening"
// — i.e. the SSH master is dead and the socket is safe to remove. Only
// ECONNREFUSED (no listener) and ENOENT (already gone) qualify. Timeouts and
// resource errors (EMFILE/ENOMEM/EACCES) are deliberately excluded: they can
// occur against a LIVE master, and removing on them would tear down a healthy
// ControlMaster (#1421).
func isStaleSocketDialErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENOENT) {
		return true
	}
	// A timeout is explicitly NOT stale: a busy master with a full accept
	// backlog can time out. Be conservative — keep the socket.
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return false
	}
	return false
}

// SSHRunner executes commands on a remote host via SSH.
type SSHRunner struct {
	Host          string // SSH destination (e.g., "user@host")
	AgentDeckPath string // Remote agent-deck binary path
	Profile       string // Remote profile name

	// commandTimeout bounds each remote command; zero means the 30s default.
	commandTimeout time.Duration

	// fastKeepalive gives the negotiated read/follow channel the voice
	// relay's keepalive (2 s x 3, connect 3 s) instead of the shared 15 s x
	// 3, for a stream whose dead link must be noticed in seconds
	// (WithFastKeepalive).
	fastKeepalive bool

	// configuredPath is the raw agent_deck_path from config ("" if unset). It
	// lets ResolveRemotePath decide whether to honor an explicit user path or
	// probe the remote's real binary location via $PATH (#1171).
	configuredPath string
	// installReport is where the last InstallBinary put the binary, for the
	// update report (#2244).
	installReport string

	// runFn lets tests stub out command execution. nil = real SSH.
	runFn func(ctx context.Context, args ...string) ([]byte, error)

	// runStdinFn lets tests stub runWithStdin and see the stdin it sends.
	// nil = runFn when that is set (argv-only stubs), else real SSH.
	runStdinFn func(ctx context.Context, stdin []byte, args ...string) ([]byte, error)

	// fetchSessionsFn lets tests stub FetchSessions's stdout+stderr directly
	// (needed because ListStats travels on stderr, which runFn does not
	// carry). nil = real SSH via run(), reading lastStderr.
	fetchSessionsFn func(ctx context.Context, args ...string) (stdout, stderr []byte, err error)

	// syncPageLimit and syncMaxPages override remoteSyncPageLimit and
	// remoteSyncMaxPages for SyncSessions (tests); zero for the defaults.
	syncPageLimit int
	syncMaxPages  int

	// lastStderr holds the most recent successful run()'s stderr (#2331):
	// FetchSessions reads it right after its own Run call returns, before
	// any concurrent call on this runner can overwrite it (fetchOneRemote
	// issues FetchSessions synchronously, then fans the version/stats/cost/
	// group calls out afterward). A pointer + its own mutex, not a plain
	// sync.Mutex field, because channelFor's `rc := *r` (remote_channel.go)
	// copies SSHRunner by value to capture a closure and copying a Mutex is
	// a vet error; a pointer copies safely and both copies still share it.
	lastStderr *lastStderrBox

	// name is the remote's config name; it keys the shared persistent
	// channel (#2174). Empty for runners built without a name.
	name string

	// cleanChannelSocketsFn isolates socket cleanup in subprocess tests.
	// nil uses the shared production ControlMaster directory.
	cleanChannelSocketsFn func()

	// dialChannelFn lets tests stub the persistent channel's ssh subprocess
	// (channelFor). nil = real SSH.
	dialChannelFn func(ctx context.Context) (io.WriteCloser, io.Reader, func(), error)

	// openStreamFn lets tests stub out the persistent-stream subprocess
	// without spawning real ssh. nil = real SSH (#1112 bug 2).
	openStreamFn func(ctx context.Context, args ...string) (io.WriteCloser, func() error, error)

	// remoteExecFn lets tests stub raw remote shell execution used by the
	// update/deploy path (ResolveRemotePath, DeployBinary, version checks)
	// without spawning a real ssh/scp subprocess. nil = real SSH (#1171).
	remoteExecFn func(ctx context.Context, remoteCmd string, stdin []byte) ([]byte, error)

	// nudgeFn lets tests stub NudgeCheckNow without spawning ssh. nil = real SSH.
	nudgeFn func(ctx context.Context) error

	// transport and moshServer choose how interactive attaches reach the
	// host (see RemoteConfig.Transport). Empty transport means SSH.
	transport  string
	moshServer string

	// sshConfig is the remote's per-sandbox ssh_config (RemoteConfig.SSHConfig);
	// when set every ssh and mosh argv passes it with -F.
	sshConfig string
}

// NewSSHRunner creates an SSHRunner from a RemoteConfig.
func NewSSHRunner(name string, rc RemoteConfig) *SSHRunner {
	return &SSHRunner{
		Host:           rc.Host,
		AgentDeckPath:  rc.GetAgentDeckPath(),
		configuredPath: rc.AgentDeckPath,
		Profile:        rc.GetProfile(),
		commandTimeout: rc.GetCommandTimeout(),
		name:           name,
		lastStderr:     &lastStderrBox{},
		transport:      rc.GetTransport(),
		moshServer:     strings.TrimSpace(rc.MoshServer),
		sshConfig:      strings.TrimSpace(rc.SSHConfig),
	}
}

// Run executes an agent-deck command on the remote host and returns stdout.
func (r *SSHRunner) Run(ctx context.Context, args ...string) ([]byte, error) {
	timeout := r.commandTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	timeoutCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return r.run(timeoutCtx, args...)
}

// OpenStream spawns a single long-running remote `agent-deck <args...>`
// subprocess over SSH and returns its stdin pipe + a close function that
// terminates the subprocess. Used by #1112 bug 2's persistent insert-mode
// stream so 100 keystrokes amortize to one ssh fork+exec instead of 100.
//
// The returned WriteCloser is goroutine-safe at the OS pipe layer; the
// caller is responsible for serializing if it needs message-level
// ordering (RemoteKeySender does this with its own mutex).
func (r *SSHRunner) OpenStream(ctx context.Context, args ...string) (io.WriteCloser, func() error, error) {
	if r.openStreamFn != nil {
		return r.openStreamFn(ctx, args...)
	}
	if err := ValidateSSHHost(r.Host); err != nil {
		return nil, nil, err
	}
	_ = sshcontrol.Dir()

	remoteCmd := r.buildRemoteCommand(args...)
	sshArgs := r.sshBaseArgs(remoteCmd)

	cmd := newSSHCommand(ctx, sshArgs...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, fmt.Errorf("stream stdin pipe: %w", err)
	}
	// Drop the subprocess's stdout/stderr — `--stream` mode prints nothing
	// on success, and surfacing partial errors would require parsing the
	// CLIOutput JSON. Failures already surface via the stdin write erroring
	// when the remote exits.
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := startSSHCommand(cmd); err != nil {
		_ = stdin.Close()
		return nil, nil, fmt.Errorf("stream start: %w", err)
	}
	closeFn := func() error {
		_ = stdin.Close()
		// stdin close should make the remote loop exit; kill as backstop.
		killSSHGroup(cmd)
		_ = waitSSHCommand(cmd)
		return nil
	}
	return stdin, closeFn, nil
}

// run executes an agent-deck command on the remote host using the provided context directly.
func (r *SSHRunner) run(ctx context.Context, args ...string) ([]byte, error) {
	if r.runFn != nil {
		return r.runFn(ctx, args...)
	}
	// Persistent channel first (#2174): one ssh session per remote carries
	// every command. A transport failure falls through to a plain exec, so
	// the channel can only make things faster, never break them.
	if ch := channelFor(r); ch != nil && ch.Connected() && remoteChannelArgsSafe(args) {
		out, stderr, err := ch.RequestWithStderr(ctx, args)
		switch {
		case err == nil:
			r.setLastStderr(stderr)
			return out, nil
		case errors.Is(err, errChannelDown):
			// Never reached the agent: an exec is the same request.
		case errors.Is(err, errChannelInterrupted) && remoteVerbReadOnly(args):
			// Written, reply lost. Re-running a listing is harmless; a
			// mutating verb may already have run on the remote (#3), so
			// its error goes to the caller, who refetches.
		default:
			return out, err
		}
	}
	if err := ValidateSSHHost(r.Host); err != nil {
		return nil, err
	}
	_ = sshcontrol.Dir()

	readOnly := remoteVerbReadOnly(args)
	remoteCmd := r.buildRemoteCommand(args...)
	if readOnly {
		// Only a read may be ended remotely at the deadline. A slow
		// mutating verb (add, fork, restart, remove, ...) killed halfway
		// could leave a half-made worktree or session behind; it is still
		// killed locally, as a process group, on timeout or signal.
		remoteCmd = remoteCommandWithDeadline(ctx, remoteCmd)
	}
	return r.runExec(ctx, remoteCmd, nil, readOnly)
}

// runExec runs one remote command over the shared ControlMaster and, when the
// command is read-only and the master has no channels left, retries once on a
// dedicated connection.
//
// sshd caps concurrent channels per connection at MaxSessions. When its
// ControlMaster refuses a session, ssh reports that refusal on stderr (#2355).
//
// Only read-only verbs are retried. A refusal is not proof that nothing ran:
// OpenSSH can fall back to a direct connection within the same invocation, so a
// mutating verb that ran and then exited nonzero would be executed twice. This
// matches the read-only gate already used when a channel reply is lost
// (errChannelInterrupted). The status poll's commands (list, costs summary,
// group list) are all read-only, so this still covers the failure users see.
//
// stdin, when non-nil, is fed to every attempt from the start, so a retried
// read sees the same input as the refused one.
func (r *SSHRunner) runExec(ctx context.Context, remoteCmd string, stdin []byte, readOnly bool) ([]byte, error) {
	return r.runExecLimit(ctx, remoteCmd, stdin, readOnly, 0)
}

// runExecLimit is runExec with an optional stdout byte cap. A non-positive
// limit keeps the historical unbounded behavior. When output exceeds the cap,
// the local buffer stops growing and the SSH process is canceled.
func (r *SSHRunner) runExecLimit(ctx context.Context, remoteCmd string, stdin []byte, readOnly bool, outputLimit int64) ([]byte, error) {
	var stdout, stderr []byte
	var err error
	retried := false
	if readOnly {
		// OpenSSH may print the mux refusal, then try a fresh connection inside
		// the same ssh process. That fallback can consume the whole deadline.
		// Observe stderr while ssh runs so the dedicated attempt still has time.
		sharedCtx, cancel := context.WithCancel(ctx)
		type result struct {
			stdout, stderr []byte
			err            error
		}
		finished := make(chan result, 1)
		refused := make(chan struct{}, 1)
		go func() {
			out, detail, runErr := r.execSSH(sharedCtx, r.sshBaseArgs(remoteCmd), stdin, refused, outputLimit)
			finished <- result{out, detail, runErr}
		}()
	attempt:
		select {
		case first := <-finished:
			stdout, stderr, err = first.stdout, first.stderr, first.err
		case <-refused:
			// Give OpenSSH's own fallback a chance first. A shared attempt that
			// finishes inside the grace takes the completed-refusal path below,
			// so a healthy fallback never pays for an extra connection.
			grace := time.NewTimer(muxFallbackGrace(ctx))
			select {
			case first := <-finished:
				grace.Stop()
				stdout, stderr, err = first.stdout, first.stderr, first.err
				break attempt
			case <-grace.C:
			case <-ctx.Done():
				grace.Stop()
			}
			if ctx.Err() != nil {
				first := <-finished
				stdout, stderr, err = first.stdout, first.stderr, first.err
				break
			}
			retried = true
			dedicatedCtx, dedicatedCancel := context.WithCancel(ctx)
			dedicated := make(chan result, 1)
			go func() {
				out, detail, runErr := r.execSSH(dedicatedCtx, r.dedicatedSSHArgs(remoteCmd), stdin, nil, outputLimit)
				dedicated <- result{out, detail, runErr}
			}()
			var retry result
			sharedPending, dedicatedPending := true, true
			recovered := false
		recovery:
			for sharedPending || dedicatedPending {
				select {
				case first := <-finished:
					sharedPending = false
					if first.err == nil {
						dedicatedCancel()
						if dedicatedPending {
							<-dedicated
						}
						stdout, stderr, err = first.stdout, first.stderr, nil
						recovered = true
						break recovery
					}
				case retry = <-dedicated:
					dedicatedPending = false
					if retry.err == nil {
						cancel()
						if sharedPending {
							<-finished
						}
						stdout, stderr, err = retry.stdout, retry.stderr, nil
						recovered = true
						break recovery
					}
				}
			}
			if !recovered {
				stdout, stderr, err = retry.stdout, retry.stderr, retry.err
			}
			dedicatedCancel()
		}
		cancel()
	} else {
		stdout, stderr, err = r.execSSH(ctx, r.sshBaseArgs(remoteCmd), stdin, nil, outputLimit)
	}
	if !retried && err != nil && ctx.Err() == nil && readOnly && isSSHChannelExhaustion(string(stderr)) {
		out, retryStderr, retryErr := r.execSSH(ctx, r.dedicatedSSHArgs(remoteCmd), stdin, nil, outputLimit)
		if retryErr == nil {
			r.logSSHStderr(ctx, retryStderr, false)
			r.setLastStderr(retryStderr)
			return out, nil
		}
		// The dedicated attempt is the one that matters: report its result,
		// not the superseded shared-master failure it replaced.
		stdout, stderr, err = out, retryStderr, retryErr
	}
	r.logSSHStderr(ctx, stderr, err != nil)
	if err != nil {
		// The remote CLI reports refusals such as "path does not exist" on
		// stdout; fall back to it so the failure is not a bare exit status.
		// stdout is returned as well: a --json verb that exits non-zero
		// (switch-preview refusal, switch failure) still answered there.
		detail := stderr
		if strings.TrimSpace(string(detail)) == "" {
			detail = bytes.TrimSpace(stdout)
		}
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		// detail is the remote's text: whole escape sequences go, line
		// breaks stay (termtext.CleanLines), so the error is safe to print.
		return stdout, fmt.Errorf("ssh command failed: %w: %s", err, termtext.CleanLines(string(detail)))
	}

	r.setLastStderr(stderr)
	return stdout, nil
}

// muxFallbackGrace bounds the wait for OpenSSH's own fallback to half the
// remaining deadline, so the dedicated attempt keeps the other half.
func muxFallbackGrace(ctx context.Context) time.Duration {
	grace := sshMuxFallbackGrace
	if deadline, ok := ctx.Deadline(); ok {
		grace = min(grace, time.Until(deadline)/2)
	}
	return grace
}

// execSSH runs one ssh invocation and returns stdout, stderr and the exit error.
var errRemoteOutputTooLarge = errors.New("remote output exceeds size limit")

// limitedBuffer keeps at most limit bytes of command stdout. Once the limit is
// crossed it cancels the SSH command and discards the remainder so a hostile
// or broken remote cannot exhaust local memory. A limit <= 0 is unbounded.
type limitedBuffer struct {
	buf      bytes.Buffer
	limit    int64
	exceeded bool
	cancel   context.CancelFunc
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.limit > 0 {
		remaining := b.limit - int64(b.buf.Len())
		if int64(len(p)) > remaining {
			if remaining > 0 {
				_, _ = b.buf.Write(p[:remaining])
			}
			b.exceeded = true
			if b.cancel != nil {
				b.cancel()
			}
			return len(p), nil
		}
	}
	return b.buf.Write(p)
}

func (b *limitedBuffer) Bytes() []byte { return b.buf.Bytes() }

func (r *SSHRunner) execSSH(ctx context.Context, args []string, stdin []byte, refused chan<- struct{}, outputLimit int64) ([]byte, []byte, error) {
	if outputLimit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		var stdout limitedBuffer
		stdout.limit = outputLimit
		stdout.cancel = cancel
		cmd := newSSHCommand(ctx, args...)
		if stdin != nil {
			cmd.Stdin = bytes.NewReader(stdin)
		}
		stderrLimit := int64(64 << 10)
		if outputLimit < stderrLimit {
			stderrLimit = outputLimit
		}
		stderr := &sshStderrCapture{refused: refused, limit: stderrLimit, cancel: cancel}
		cmd.Stdout = &stdout
		cmd.Stderr = stderr
		err := runSSHCommand(cmd)
		if stdout.exceeded || stderr.exceeded {
			return stdout.Bytes(), stderr.buf.Bytes(), fmt.Errorf("%w: limit %d bytes", errRemoteOutputTooLarge, outputLimit)
		}
		return stdout.Bytes(), stderr.buf.Bytes(), err
	}
	cmd := newSSHCommand(ctx, args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout bytes.Buffer
	stderr := &sshStderrCapture{refused: refused}
	cmd.Stdout = &stdout
	cmd.Stderr = stderr
	err := runSSHCommand(cmd)
	return stdout.Bytes(), stderr.buf.Bytes(), err
}

type sshStderrCapture struct {
	buf      bytes.Buffer
	limit    int64 // <= 0 means unbounded
	exceeded bool
	cancel   context.CancelFunc
	refused  chan<- struct{}
	emitted  bool
}

func (s *sshStderrCapture) Write(p []byte) (int, error) {
	if s.limit > 0 {
		remaining := s.limit - int64(s.buf.Len())
		if remaining > 0 {
			take := p
			if int64(len(take)) > remaining {
				take = take[:remaining]
			}
			_, _ = s.buf.Write(take)
		}
		if remaining <= 0 || int64(len(p)) > remaining {
			s.exceeded = true
			if s.cancel != nil {
				s.cancel()
			}
		}
	} else if n, err := s.buf.Write(p); err != nil {
		return n, err
	}
	if !s.emitted && s.refused != nil && isSSHChannelExhaustion(s.buf.String()) {
		s.emitted = true
		s.refused <- struct{}{}
	}
	return len(p), nil
}

// logSSHStderr records an ssh run's stderr at debug (success) or warn (failure).
func (r *SSHRunner) logSSHStderr(ctx context.Context, stderr []byte, failed bool) {
	if detail := strings.TrimSpace(string(stderr)); detail != "" {
		level := slog.LevelDebug
		if failed {
			level = slog.LevelWarn
		}
		sessionLog.Log(ctx, level, "ssh_command_stderr", slog.String("remote", r.name), slog.String("stderr", detail))
	}
}

// dedicatedSSHArgs keeps the normal connection options and host config while
// disabling reuse of the saturated ControlMaster for this one attempt.
func (r *SSHRunner) dedicatedSSHArgs(remoteCmd string) []string {
	return append([]string{"-o", "ControlPath=none"}, r.sshBaseArgs(remoteCmd)...)
}

// isSSHChannelExhaustion recognizes the OpenSSH mux client's session-open
// refusal. Generic "open failed" can describe forwarding or other channels;
// "no more sessions" is an sshd log message, not proof in client stderr.
func isSSHChannelExhaustion(stderr string) bool {
	d := strings.ToLower(stderr)
	return strings.Contains(d, "mux_client_request_session: session request failed: session open refused by peer")
}

// lastStderrBox is lastStderr's storage: a pointer field on SSHRunner so
// copying the runner (channelFor's `rc := *r`) copies the pointer, not a
// lock, and every copy still shares the one box.
type lastStderrBox struct {
	mu   sync.Mutex
	data []byte
}

// setLastStderr records the stderr of the run() call that just succeeded.
// A runner built by a struct literal (tests, mainly) has a nil box, which
// this treats as "not tracked" — the same as an SSHRunner that predates
// this field.
func (r *SSHRunner) setLastStderr(stderr []byte) {
	if r.lastStderr == nil {
		return
	}
	r.lastStderr.mu.Lock()
	r.lastStderr.data = append([]byte(nil), stderr...)
	r.lastStderr.mu.Unlock()
}

// consumeLastStderr returns and clears the stderr captured by the most
// recent successful run(), so a later call on this runner does not see a
// stale value from an earlier command.
func (r *SSHRunner) consumeLastStderr() []byte {
	if r.lastStderr == nil {
		return nil
	}
	r.lastStderr.mu.Lock()
	defer r.lastStderr.mu.Unlock()
	data := r.lastStderr.data
	r.lastStderr.data = nil
	return data
}

// Attach connects interactively to a remote agent-deck session.
// Uses a local PTY so that SSH can detect the terminal dimensions and
// propagate them to the remote side. Handles SIGWINCH to keep the remote
// PTY in sync when the local terminal is resized, and sends SIGWINCH to
// self on detach so Bubble Tea re-queries the terminal size.
func (r *SSHRunner) Attach(sessionID string) error {
	return r.AttachWithShell(sessionID, "")
}

// AttachWithShell optionally opens a tmux split or window on the remote before attaching.
func (r *SSHRunner) AttachWithShell(sessionID, shellMode string) error {
	args := []string{"session", "attach"}
	switch shellMode {
	case ShellSplitTmux, ShellSplitWindow:
		args = append(args, "--shell="+shellMode)
	case "":
	default:
		return fmt.Errorf("invalid shell mode %q: expected tmux or window", shellMode)
	}
	done := optiming.StartResult("remote.attach")
	cmd, transport, err := r.attachCommand(append(args, sessionID)...)
	if err != nil {
		done(true)
		return err
	}
	err = runRemoteAttach(cmd, transport, r.imagePaste(sessionID))
	done(err != nil)
	return err
}

// imagePaste is the Ctrl+V image route for one attached remote session
// (remote_image_paste.go); nil when `[remote] paste_images = false`.
func (r *SSHRunner) imagePaste(sessionID string) *remoteImagePaste {
	if cfg, err := LoadUserConfig(); err == nil && cfg != nil && !cfg.Remote.PasteImagesEnabled() {
		return nil
	}
	return &remoteImagePaste{
		remote:    r.name,
		readImage: clipboardImage,
		upload: func(ctx context.Context, data []byte, ext string) (string, error) {
			return r.UploadImage(ctx, sessionID, data, ext)
		},
		target: func(ctx context.Context) (string, string, error) { return r.PasteTarget(ctx, sessionID) },
	}
}

// RunInteractiveCreation uses the same PTY flow as ordinary remote attach.
// All field/terminal checks must finish before the command reaches the host.
func (r *SSHRunner) RunInteractiveCreation(args ...string) error {
	if !term.IsTerminal(int(os.Stdin.Fd())) || !term.IsTerminal(int(os.Stdout.Fd())) {
		return fmt.Errorf("remote creation attach requires an interactive terminal")
	}
	return r.attachInteractive(args...)
}

// attachInteractive runs an agent-deck command on the remote in a local PTY,
// over the remote's configured transport.
func (r *SSHRunner) attachInteractive(args ...string) error {
	cmd, transport, err := r.attachCommand(args...)
	if err != nil {
		return err
	}
	return runRemoteAttach(cmd, transport, nil)
}

// moshServerProbeTimeout bounds the pre-attach check that the remote can
// start mosh-server. It runs over the ControlMaster, so it is normally one
// multiplexed round trip.
const moshServerProbeTimeout = 10 * time.Second

// attachCommand picks the interactive transport command for args. A mosh
// remote whose host cannot start mosh-server (not installed, or not on the
// non-login PATH) attaches over ssh instead of failing with mosh's bootstrap
// errors; a missing local mosh is still an error because only the user can
// fix it.
func (r *SSHRunner) attachCommand(args ...string) (*exec.Cmd, string, error) {
	if err := ValidateSSHHost(r.Host); err != nil {
		return nil, "", err
	}
	switch r.transport {
	case "", RemoteTransportSSH:
	case RemoteTransportMosh:
		mosh, err := exec.LookPath("mosh")
		if err != nil {
			return nil, "", fmt.Errorf("remote %q uses transport = \"mosh\", but mosh is not installed on this machine: %w", r.name, err)
		}
		if r.remoteHasMoshServer() {
			// #nosec G204 -- mosh is resolved from PATH and every operand is a
			// discrete argv element (no shell); the host was validated above.
			return exec.Command(mosh, r.moshAttachArgs(args...)...), RemoteTransportMosh, nil
		}
		sessionLog.Warn("mosh_server_unavailable_attaching_over_ssh", slog.String("remote", r.name))
	default:
		return nil, "", fmt.Errorf("remote %q has unknown transport %q (use \"ssh\" or \"mosh\")", r.name, r.transport)
	}
	_ = sshcontrol.Dir()
	// #nosec G204 -- fixed binary; the host was validated above and the
	// remote command is built from shellQuote'd operands.
	return exec.Command("ssh", r.sshAttachArgs(args...)...), RemoteTransportSSH, nil
}

// remoteHasMoshServer reports whether the remote can start mosh-server.
func (r *SSHRunner) remoteHasMoshServer() bool {
	ctx, cancel := context.WithTimeout(context.Background(), moshServerProbeTimeout)
	defer cancel()
	_, err := r.remoteExec(ctx, terminal.MoshServerProbe(r.moshServer), nil)
	return err == nil
}

// runRemoteAttach runs an interactive transport command (ssh or mosh) in a
// local PTY until it exits or the user detaches.
func runRemoteAttach(cmd *exec.Cmd, transport string, paste *remoteImagePaste) error {
	// Save original terminal state and set raw mode before the transport
	// starts. Bubble Tea hands the terminal over in cooked mode, where IXON
	// makes the tty swallow Ctrl+Q (0x11 is START) before any reader sees it;
	// same order as AttachWithOptions in internal/tmux/pty.go.
	oldState, err := term.MakeRaw(int(os.Stdin.Fd()))
	if err != nil {
		return fmt.Errorf("failed to set raw mode: %w", err)
	}
	defer func() { _ = term.Restore(int(os.Stdin.Fd()), oldState) }()

	// Start SSH with a local PTY pre-sized to the controlling terminal so the
	// remote tmux client connects full-width from frame one (#1167). A bare
	// pty.Start creates the PTY at the 80x24 default, which can size the remote
	// session's pane to ~half a wide terminal until an async SIGWINCH grows it.
	// Shares the local-attach helper so both paths size identically.
	ptmx, err := tmux.StartAttachPTY(cmd, os.Stdin)
	if err != nil {
		return fmt.Errorf("failed to start %s with pty: %w", transport, err)
	}
	// A mosh detach hands the PTY to a background quit (see below), which
	// closes it once mosh-client has exited.
	ptyHandedOff := false
	defer func() {
		if !ptyHandedOff {
			_ = ptmx.Close()
		}
	}()

	// Set the PTY slave to raw mode so all bytes pass through transparently.
	if _, err := term.MakeRaw(int(ptmx.Fd())); err != nil {
		return fmt.Errorf("failed to set pty raw mode: %w", err)
	}

	// Handle SIGWINCH to resize the PTY when the local terminal is resized.
	sigwinch := make(chan os.Signal, 1)
	signal.Notify(sigwinch, syscall.SIGWINCH)
	sigwinchDone := make(chan struct{})
	resizeDone := make(chan struct{})
	// stopResize stops the resize goroutine and waits for it, so no resize
	// touches the PTY after it is closed or handed off, or os.Stdin after the
	// attach returns. Bounded: the goroutine only blocks in its select.
	var stopResizeOnce sync.Once
	stopResize := func() {
		stopResizeOnce.Do(func() {
			signal.Stop(sigwinch)
			close(sigwinchDone)
			<-resizeDone
		})
	}
	defer stopResize()

	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(resizeDone)
		for {
			select {
			case <-sigwinchDone:
				return
			case _, ok := <-sigwinch:
				if !ok {
					return
				}
				if ws, err := pty.GetsizeFull(os.Stdin); err == nil {
					_ = pty.Setsize(ptmx, ws)
				}
			}
		}
	}()

	// Initial resize to propagate current terminal dimensions.
	sigwinch <- syscall.SIGWINCH

	detachCh := make(chan struct{})
	input := sshAttachInput{writer: ptmx}
	outputDone := make(chan struct{})
	output := &attachOutput{w: os.Stdout, bracketed: &bracketedPasteTracker{}}
	if paste != nil {
		paste.write = func(p []byte) error { _, err := ptmx.Write(p); return err }
		paste.bracketed = output.bracketed.enabled
		paste.notice = output.progress
		paste.alert = output.alert
		input.paste = paste
	}
	// Every exit puts the owner's title back (stopRemoteAttach does it on
	// the normal paths; this covers a panic). Registered before the sink so
	// the sink is cleared first.
	defer output.endNotices()
	// Notices from the local TUI (tmux.ShowAttachNotice) take the same title.
	defer tmux.SetAttachNoticeSink(output.notice)()

	// Copy PTY output to stdout.
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(outputDone)
		_, _ = io.Copy(output, ptmx)
	}()

	// Read stdin, intercept Ctrl+Q (all encodings), forward the rest.
	//
	// stdinReaderDone closes when this goroutine returns, and stdinReaderStop
	// tells it to. Both are required because the remote process can exit on its
	// own (the <-cmdDone branch below), and on that path nothing pressed Ctrl+Q
	// — without a stop signal the reader stays parked in a blocking
	// os.Stdin.Read that closing the PTY cannot interrupt. It would then be
	// queued on the same tty as Bubble Tea's reader when Attach returns, win the
	// next keystroke on FIFO wakeup order, and swallow it. Same defect and same
	// fix as the local tmux attach path (internal/tmux.attachStdinPump).
	stdinReaderDone := make(chan struct{})
	stdinReaderStop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(stdinReaderDone)
		buf := make([]byte, 256)
		fd := int(os.Stdin.Fd()) // #nosec G115 -- an OS file descriptor is a small positive int
		for {
			// Poll before reading so the stop signal is observable; a blocking
			// read on a tty inherited from the shell is not interruptible.
			select {
			case <-stdinReaderStop:
				return
			default:
			}
			if !tmux.PollFdReady(fd, tmux.AttachStdinPollInterval) {
				continue
			}
			// Re-check the stop signal: it can fire while this goroutine was
			// parked inside poll, and a keystroke can land in that same window.
			// Reading it here isn't user-visible today only because the
			// unconditional flush in QuiesceAttachInput discards it moments
			// later — an incidental backstop, not a reason to read stdin after
			// the caller already asked us to stop.
			select {
			case <-stdinReaderStop:
				return
			default:
			}

			n, err := os.Stdin.Read(buf)
			if err != nil {
				break
			}
			data := buf[:n]

			detached, err := input.forward(data)
			if detached {
				close(detachCh)
				return
			}
			if err != nil {
				break
			}
		}
	}()

	// Wait for SSH to exit.
	cmdDone := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		cmdDone <- cmd.Wait()
	}()

	// Block until detach or SSH exit.
	var attachErr error
	exited := false
	select {
	case <-detachCh:
	case attachErr = <-cmdDone:
		exited = true
	}

	// Cleanup: close PTY and wait for output to drain.
	// Stop the stdin reader first, before the PTY closes: a keystroke that
	// lands during the drain would otherwise be consumed and written to a
	// closed PTY, losing it. Mirrors cleanupAttach in internal/tmux/pty.go,
	// which cancels the pump before closing the PTY.
	close(stdinReaderStop)
	stopResize()
	ptyHandedOff = stopRemoteAttach(cmd, ptmx, cmdDone, outputDone, output, transport, exited, terminal.MoshQuitTimeout)
	// Hand stdin back to the TUI: drop whatever the remote's teardown left in
	// the input queue and arm the reply quarantine. The join-before-flush
	// ordering is the load-bearing invariant here, so this calls the same
	// tmux.QuiesceAttachInput the local attach path uses rather than
	// re-implementing it — that function's mutation-checked tests are what
	// protect the ordering, and an inline copy here would inherit none of them.
	tmux.QuiesceAttachInput(
		stdinReaderDone,
		tmux.AttachStdinReaderStopTimeout,
		func() { _ = tmux.FlushInput(int(os.Stdin.Fd())) }, // #nosec G115 -- fd is a small positive int
		func() { termreply.QuarantineFor(sshAttachReplyQuarantine) },
	)

	// Reset terminal styles that may have leaked from the remote session.
	_, _ = os.Stdout.WriteString("\x1b]8;;\x1b\\\x1b[0m\x1b[24m\x1b[39m\x1b[49m")

	// Send SIGWINCH to self so Bubble Tea re-queries terminal dimensions
	// and redraws the TUI with the correct layout on return.
	if p, err := os.FindProcess(os.Getpid()); err == nil {
		_ = p.Signal(syscall.SIGWINCH)
	}

	if attachErr = input.result(attachErr); attachErr != nil {
		return fmt.Errorf("%s attach failed: %w", transport, attachErr)
	}
	return nil
}

// stopRemoteAttach ends the transport once the attach loop has returned. It
// reports whether it handed the PTY to a background quit, which then owns
// closing it.
func stopRemoteAttach(cmd *exec.Cmd, ptmx *os.File, cmdDone <-chan error, outputDone <-chan struct{}, output *attachOutput, transport string, exited bool, quitTimeout time.Duration) bool {
	if transport == RemoteTransportMosh && !exited && cmd.Process != nil {
		// SIGTERM, not a kill (see terminal.MoshQuitTimeout). The quit takes a
		// network round trip, so finish it in the background with the output
		// discarded and hand the terminal back now.
		output.discard()
		output.endNotices()
		_ = cmd.Process.Signal(syscall.SIGTERM)
		go func() {
			select {
			case <-cmdDone:
			case <-time.After(quitTimeout):
				_ = cmd.Process.Kill()
			}
			_ = ptmx.Close()
		}()
		return true
	}
	_ = ptmx.Close()
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	select {
	case <-outputDone:
	case <-time.After(50 * time.Millisecond):
	}
	// The terminal goes back to the TUI now: a Ctrl+V upload still in flight
	// (remoteImagePaste.send) must not draw its notice over the dashboard,
	// and the owner's title comes back.
	output.discard()
	output.endNotices()
	return false
}

// attachOutput forwards attach output to the terminal until discard is
// called, after which it swallows it so a transport winding down in the
// background cannot draw over the dashboard. It also shows the attach's
// notices in the terminal title (notice, progress, alert).
type attachOutput struct {
	mu        sync.Mutex
	w         io.Writer
	discarded bool
	// bracketed follows the remote program's bracketed-paste mode (an image
	// path typed by a Ctrl+V paste is wrapped like a paste when it is on).
	bracketed *bracketedPasteTracker

	// hold is how long a notice or an alert stays (0: attachNoticeHold).
	hold time.Duration
	// titleSaved: the owner's title was pushed (titlePush) and is popped
	// when the notice clears, expires or the attach ends.
	titleSaved bool
	// noticeGen counts notices, so an older notice's timer leaves a newer
	// one alone.
	noticeGen uint64
	// ended: the attach is over (endNotices); no notice is shown after it.
	ended bool
	// expiry restores the title after hold; stopped by each newer notice and
	// by endNotices.
	expiry *time.Timer
}

// attachNoticeHold is how long a notice stays in the title, the same 15 s a
// local attach's notice stays on the tmux status line.
const attachNoticeHold = 15 * time.Second

// The owner's title is saved on the terminal's title stack before the first
// notice (XTWINOPS 22;2) and put back after it (23;2). The pop is preceded
// by an empty title: a terminal without a title stack (tmux among them) then
// shows its default title instead of a stale notice.
const (
	titlePush = "\x1b[22;2t"
	titlePop  = "\x1b]2;\x07\x1b[23;2t"
)

func (o *attachOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.bracketed != nil {
		o.bracketed.observe(p)
	}
	if o.discarded {
		return len(p), nil
	}
	return o.w.Write(p)
}

// notice shows one line in the terminal's title (OSC 2) for attachNoticeHold,
// then puts the owner's title back; "" puts it back at once. The title is
// used because no program in the attach draws over it and it leaves the
// screen and its saved cursor alone. The local TUI's notices (the update
// notice through tmux.SetAttachNoticeSink) come here.
func (o *attachOutput) notice(text string) { o.show(text, false, true) }

// progress is a notice that stays until the next notice replaces it (an
// upload's "uploading…" line, replaced by its result).
func (o *attachOutput) progress(text string) { o.show(text, false, false) }

// alert is a notice that also rings the bell: where the title is not shown
// (a local tmux pane, a terminal that hides it) the bell still says that
// Ctrl+V did something.
func (o *attachOutput) alert(text string) { o.show(text, true, true) }

func (o *attachOutput) show(text string, bell, expire bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.discarded || o.ended {
		return
	}
	o.noticeGen++
	o.stopExpiryLocked()
	if text == "" {
		o.restoreTitleLocked()
		return
	}
	// Every notice is cleaned here: a BEL or ESC in it would end the OSC
	// early and the rest would act in the owner's terminal.
	seq := "\x1b]2;" + stripControls(text) + "\x07"
	if !o.titleSaved {
		seq = titlePush + seq
		o.titleSaved = true
	}
	if bell {
		seq += "\a"
	}
	_, _ = o.w.Write([]byte(seq))
	if !expire {
		return
	}
	hold := o.hold
	if hold <= 0 {
		hold = attachNoticeHold
	}
	// The timer is stopped by the next notice and by endNotices; a callback
	// already running only takes the lock and, once the attach has ended or
	// a newer notice came, does nothing.
	gen := o.noticeGen
	o.expiry = time.AfterFunc(hold, func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		if o.noticeGen == gen && !o.discarded && !o.ended {
			o.restoreTitleLocked()
		}
	})
}

func (o *attachOutput) stopExpiryLocked() {
	if o.expiry != nil {
		o.expiry.Stop()
		o.expiry = nil
	}
}

func (o *attachOutput) restoreTitleLocked() {
	if !o.titleSaved {
		return
	}
	o.titleSaved = false
	_, _ = o.w.Write([]byte(titlePop))
}

// endNotices puts the owner's title back when the attach ends, discarded
// output or not, and turns every later notice into a no-op. Idempotent.
func (o *attachOutput) endNotices() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.ended = true
	o.noticeGen++
	o.stopExpiryLocked()
	o.restoreTitleLocked()
}

func (o *attachOutput) discard() {
	o.mu.Lock()
	o.discarded = true
	o.mu.Unlock()
}

// sshAttachInput owns input forwarding and intentional-detach state for one attach.
// Keeping the writer explicit allows blocked-write ordering to be exercised.
type sshAttachInput struct {
	writer          io.Writer
	detachRequested atomic.Bool
	// paste takes a lone Ctrl+V when this machine's clipboard holds an image
	// (nil: every key is forwarded as before).
	paste *remoteImagePaste
}

func (input *sshAttachInput) forward(data []byte) (bool, error) {
	if idx := tmux.IndexCtrlQ(data); idx >= 0 {
		// Record intent before forwarding can block or SSH can exit.
		input.detachRequested.Store(true)
		if idx > 0 {
			_, _ = input.writer.Write(data[:idx])
		}
		return true, nil
	}
	if input.paste.take(data) {
		return false, nil
	}
	_, err := input.writer.Write(data)
	return false, err
}

func (input *sshAttachInput) result(err error) error {
	if input.detachRequested.Load() {
		return nil
	}
	return err
}

// RunCommand executes an arbitrary agent-deck command on the remote.
func (r *SSHRunner) RunCommand(ctx context.Context, args ...string) ([]byte, error) {
	return r.Run(ctx, args...)
}

// nudgeDialTimeout bounds how long NudgeCheckNow waits for the SSH
// connection + fork to succeed. It is not how long the remote's own check
// takes — that runs backgrounded on the remote, detached from this SSH
// session, so the nudge returns as soon as the remote has launched it.
const nudgeDialTimeout = 10 * time.Second

// NudgeCheckNow tells the remote to check for an update right now, without
// transferring any bytes itself: the remote's own `agent-deck update
// --check-now` downloads and verifies on its own if a release is available.
// It is fire-and-forget — the remote command is backgrounded with nohup and
// disowned before this call returns, so a slow or stuck remote update never
// blocks the controller (which moves on to nudging the next remote) and a
// dropped SSH connection never interrupts it either.
func (r *SSHRunner) NudgeCheckNow(ctx context.Context) error {
	if err := ValidateSSHHost(r.Host); err != nil {
		return err
	}
	if r.nudgeFn != nil {
		return r.nudgeFn(ctx)
	}
	_, err := r.launchNudge(ctx, "--check-now", "nudge")
	return err
}

// FallbackUpdate uses the older flag but detaches like a regular nudge.
// A stale version cache may select this path for a modern host whose
// retry wait alone can exceed an hour. SSH only waits for the launch.
func (r *SSHRunner) FallbackUpdate(ctx context.Context) ([]byte, error) {
	return r.launchNudge(ctx, "--unattended", "nudge-fallback")
}

func (r *SSHRunner) launchNudge(ctx context.Context, flag, trigger string) ([]byte, error) {
	id, _ := ctx.Value(nudgeRunKey{}).(string)
	if !ValidNudgeRunID(id) {
		id = newNudgeRunID()
	}
	command := r.buildRemoteCommand("update", flag, "--trigger", trigger)
	background := fmt.Sprintf("nohup env %s=%s %s >/dev/null 2>&1 </dev/null & disown 2>/dev/null; true", NudgeRunIDEnv, id, command)
	timeoutCtx, cancel := context.WithTimeout(ctx, nudgeDialTimeout)
	defer cancel()
	return r.nudgeExec(timeoutCtx, background)
}

// SSH copies stdout and stderr concurrently. Give each stream a separate
// capped writer and cancel the process group on overflow, even if the
// sender keeps the pipe open. Do not retain or log remote diagnostics.
type nudgeStream struct {
	remaining int
	dst       io.Writer
	cancel    context.CancelFunc
}

func (w *nudgeStream) Write(p []byte) (int, error) {
	if len(p) > w.remaining {
		w.cancel()
		return 0, errors.New("remote nudge output exceeded limit")
	}
	w.remaining -= len(p)
	return w.dst.Write(p)
}

func (r *SSHRunner) nudgeExec(ctx context.Context, command string) ([]byte, error) {
	if err := ValidateSSHHost(r.Host); err != nil {
		return nil, errors.New("invalid remote host")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := newSSHCommand(ctx, r.sshBaseArgs(command)...)
	var out bytes.Buffer
	cmd.Stdout = &nudgeStream{maxRemoteUpdateLogBytes, &out, cancel}
	cmd.Stderr = &nudgeStream{maxRemoteUpdateLogBytes, io.Discard, cancel}
	if err := runSSHCommand(cmd); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("remote nudge command failed")
	}
	return out.Bytes(), nil
}

// FetchNudgeOutcome asks the remote to filter its own audit log. Older
// binaries reject the private flag and keep their launch status. Never
// fall back to transferring raw log lines.
func (r *SSHRunner) FetchNudgeOutcome(ctx context.Context, runID string) ([]byte, error) {
	if !ValidNudgeRunID(runID) {
		return nil, errors.New("invalid nudge run ID")
	}
	timeout := r.commandTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	timeoutCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return r.nudgeExec(timeoutCtx, r.buildRemoteCommand("update", "--nudge-outcome", runID)+" 2>/dev/null")
}

// buildRemoteCommand safely quotes each argument for execution through the remote shell.
func (r *SSHRunner) buildRemoteCommand(args ...string) string {
	parts := []string{shellQuote(r.AgentDeckPath)}
	if marksRemoteServed(args) {
		// The box applies its own [recall] enabled to a relayed transcript read.
		parts = append([]string{"env", RemoteServedEnv + "=1"}, parts...)
	}
	if r.Profile != "" && r.Profile != "default" {
		parts = append(parts, "-p", shellQuote(r.Profile))
	}
	for _, arg := range args {
		parts = append(parts, shellQuote(arg))
	}
	return strings.Join(parts, " ")
}

// RemoteServedEnv marks a command the relay runs on a remote box for
// `recall timeline|follow`; the box then refuses it when its own [recall]
// enabled is false. An older box ignores the variable.
const RemoteServedEnv = "AGENTDECK_FROM_REMOTE"

func marksRemoteServed(args []string) bool {
	return len(args) >= 2 && args[0] == "recall" && (args[1] == "timeline" || args[1] == "follow")
}

// remoteArgv is buildRemoteCommand's command as unquoted argv.
func (r *SSHRunner) remoteArgv(args ...string) []string {
	argv := []string{r.AgentDeckPath}
	if r.Profile != "" && r.Profile != "default" {
		argv = append(argv, "-p", r.Profile)
	}
	return append(argv, args...)
}

// FetchSessions retrieves the session list from the remote agent-deck
// instance (every session, archived included), along with the remote's own
// status-pass timing when it answered with one (#2331: an older remote, or a
// malformed line, simply yields a nil *ListStats; this is best-effort
// observability, never a fetch failure).
//
// It is SyncSessions for scope all, so after the first call only what
// changed crosses the link; the rows are the ones a plain `list --json`
// decode gives. A remote that predates --sync answers the plain call.
func (r *SSHRunner) FetchSessions(ctx context.Context) ([]RemoteSessionInfo, *ListStats, error) {
	res, err := r.SyncSessions(ctx, RemoteSyncScopeAll)
	if err != nil {
		return nil, nil, err
	}
	return res.Sessions, res.Stats, nil
}

// fetchLegacySessions is the plain `list --json [--stats]` poll, also its
// stdout size.
//
// #2333: every real remote at the time --stats shipped was still on
// v1.16.13, which rejects an unrecognized flag outright (Go's flag package,
// ExitOnError, before "list" ever runs) — sending --stats unconditionally
// broke polling of every remote fleet-wide until each one's binary caught
// up. So the flag is only sent once this remote is known to accept it
// (remoteSupportsStats, keyed to the remote's cached version so an upgrade
// forces one fresh probe); an unknown remote is still asked optimistically,
// but a rejection is detected, remembered, and retried without the flag in
// the same call instead of surfacing as a fetch failure.
func (r *SSHRunner) fetchLegacySessions(ctx context.Context) ([]RemoteSessionInfo, *ListStats, int, error) {
	sentStats := r.remoteSupportsStats()
	stdout, stderr, err := r.fetchSessionsOnce(ctx, sentStats)
	switch {
	case sentStats && err != nil && isStatsFlagRejected(err):
		r.recordStatsSupport(false)
		sentStats = false
		stdout, stderr, err = r.fetchSessionsOnce(ctx, false)
	case sentStats && err == nil:
		r.recordStatsSupport(true)
	}
	if err != nil {
		return nil, nil, 0, err
	}
	sessions, err := parseRemoteSessions(stdout)
	if err != nil {
		return nil, nil, 0, err
	}
	if !sentStats {
		return sessions, nil, len(stdout), nil
	}
	return sessions, parseListStats(stderr), len(stdout), nil
}

// fetchSessionsOnce runs one `list --json[--stats]` against the remote,
// through whichever transport this runner uses (test stub or real SSH).
func (r *SSHRunner) fetchSessionsOnce(ctx context.Context, withStats bool) (stdout, stderr []byte, err error) {
	args := []string{"list", "--json"}
	if withStats {
		args = append(args, ListStatsFlag)
	}
	return r.fetchListOnce(ctx, args)
}

// isStatsFlagRejected reports whether err is Go's flag package refusing
// --stats on `list`, i.e. a remote binary built before #2331 that has never
// heard of the flag (v1.16.13 and earlier). Any other error — unreachable
// host, timeout, a `list` that panicked — must not be read as "no stats
// support"; it just fails the poll as it always did.
func isStatsFlagRejected(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "flag provided but not defined") &&
		strings.Contains(msg, strings.TrimLeft(ListStatsFlag, "-"))
}

// remoteSupportsStats decides whether this poll should ask for --stats. An
// unknown remote (never probed, or probed at a version that has since
// changed) is asked optimistically; FetchSessions detects and remembers an
// actual rejection rather than this guessing from a version number, since
// "which release added --stats" is not something the controller should
// have to hardcode.
func (r *SSHRunner) remoteSupportsStats() bool {
	state, ok := LoadRemoteVersions()[r.name]
	if !ok || state.StatsSupported == nil {
		return true
	}
	return *state.StatsSupported
}

// recordStatsSupport persists this poll's --stats verdict against the
// remote's currently-known version (RecordRemoteStatsSupport drops it if
// that version has moved since, rather than pinning the wrong version).
func (r *SSHRunner) recordStatsSupport(supported bool) {
	version := LoadRemoteVersions()[r.name].Version
	_ = RecordRemoteStatsSupport(r.name, version, supported)
}

// parseRemoteSessions decodes `list --json` output; empty or non-JSON output
// (an older remote, or "No sessions found") is an empty list, not an error.
// ErrRemoteSessionsParse marks a remote `list --json` reply that is not
// valid JSON (callers test it with errors.Is, never by the message text).
var ErrRemoteSessionsParse = errors.New("failed to parse remote sessions")

func parseRemoteSessions(output []byte) ([]RemoteSessionInfo, error) {
	trimmed := bytes.TrimSpace(output)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, nil
	}
	var sessions []RemoteSessionInfo
	if err := json.Unmarshal(trimmed, &sessions); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRemoteSessionsParse, err)
	}
	// The rows are rendered in the TUI and printed by the CLI; an older or
	// compromised remote may send them with control characters. A row with
	// a missing or malformed ID is dropped, the others cleaned (remote_safe.go).
	return sanitizeRemoteSessions("", sessions), nil
}

// RemoteHostStats is one remote's `system stats --json` snapshot: the same
// load/memory/disk numbers the controller's own header shows for this Mac,
// gathered by the remote's own agent-deck (never a controller-side ssh to
// /proc). Ok is false when the remote could not be asked (older agent-deck
// without the `system stats` subcommand, or the call failed/timed out); the
// preview panel then renders "stats unknown" instead of a guess.
type RemoteHostStats struct {
	Ok bool

	CPUAvailable    bool
	CPUUsagePercent float64

	LoadAvailable bool
	Load1         float64
	Load5         float64
	Load15        float64

	MemAvailable    bool
	MemUsedBytes    uint64
	MemTotalBytes   uint64
	MemUsagePercent float64

	DiskAvailable    bool
	DiskUsedBytes    uint64
	DiskTotalBytes   uint64
	DiskUsagePercent float64

	// AccountsAvailable is false when the remote's `system stats --json`
	// omitted the accounts key entirely — an older agent-deck that predates
	// this field, distinct from a remote answering with zero configured
	// slots (AccountsAvailable true, Accounts empty).
	AccountsAvailable bool
	Accounts          []AccountUsage

	// SSHAvailable is false when the remote sent no ssh_sessions: an older
	// agent-deck (SSHError empty) or one that could not gather them
	// (SSHError says why). Never guessed.
	SSHAvailable bool
	SSHError     string
	SSHSessions  []RemoteSSHSession
}

// RemoteSSHSession is one user's live SSH logins on a remote host.
type RemoteSSHSession struct {
	User     string
	Count    int
	HasSince bool
	Since    time.Time
	From     string
}

// remoteHostStatsWire is the JSON shape `agent-deck system stats --json`
// prints (cmd/agent-deck/system_cmd.go); pointers are omitted fields a
// remote host could not collect (wrong platform, missing /proc, ...).
type remoteHostStatsWire struct {
	CPU *struct {
		UsagePercent float64 `json:"usage_percent"`
	} `json:"cpu,omitempty"`
	Load *struct {
		Load1  float64 `json:"load1"`
		Load5  float64 `json:"load5"`
		Load15 float64 `json:"load15"`
	} `json:"load,omitempty"`
	Memory *struct {
		UsedBytes    uint64  `json:"used_bytes"`
		TotalBytes   uint64  `json:"total_bytes"`
		UsagePercent float64 `json:"usage_percent"`
	} `json:"memory,omitempty"`
	Disk *struct {
		UsedBytes    uint64  `json:"used_bytes"`
		TotalBytes   uint64  `json:"total_bytes"`
		UsagePercent float64 `json:"usage_percent"`
	} `json:"disk,omitempty"`
	// Accounts is nil when the remote predates this field (backward
	// compatible: FetchSystemStats leaves RemoteHostStats.AccountsAvailable
	// false) and an empty, non-nil slice when the remote has this field but
	// no configured Claude account slots.
	Accounts *[]remoteAccountUsageWire `json:"accounts,omitempty"`
	// SSHSessions is nil when the remote predates the field or could not
	// gather it (SSHError set).
	SSHSessions *[]remoteSSHSessionWire `json:"ssh_sessions,omitempty"`
	SSHError    string                  `json:"ssh_error,omitempty"`
}

// remoteSSHSessionWire is one entry of remoteHostStatsWire.SSHSessions.
type remoteSSHSessionWire struct {
	User  string `json:"user"`
	Count int    `json:"count"`
	Since int64  `json:"since,omitempty"`
	From  string `json:"from,omitempty"`
}

// remoteAccountUsageWire is the JSON shape of one entry in
// remoteHostStatsWire.Accounts. Only the name and usage numbers travel: no
// config_dir, no credential, matching FetchAccounts' existing privacy
// contract for `accounts --json`.
type remoteAccountUsageWire struct {
	Name            string   `json:"name"`
	Known           bool     `json:"known"`
	UnknownReason   string   `json:"unknown_reason,omitempty"`
	UpdatedAt       int64    `json:"updated_at,omitempty"`
	FiveHourPercent *float64 `json:"five_hour_percent,omitempty"`
	SevenDayPercent *float64 `json:"seven_day_percent,omitempty"`
}

// FetchSystemStats asks the remote for its own `system stats --json`
// snapshot. An error (older remote without the subcommand, unreachable
// host, malformed output) is reported to the caller, which must degrade to
// RemoteHostStats{Ok: false} rather than block or fail the whole poll: the
// TUI hot path never waits on this beyond the poll it already runs.
func (r *SSHRunner) FetchSystemStats(ctx context.Context) (RemoteHostStats, error) {
	output, err := r.Run(ctx, "system", "stats", "--json")
	if err != nil {
		return RemoteHostStats{}, err
	}
	return parseRemoteHostStats(output)
}

// parseRemoteHostStats decodes `system stats --json` output; a field the
// remote omitted stays unavailable rather than zero.
func parseRemoteHostStats(output []byte) (RemoteHostStats, error) {
	trimmed := bytes.TrimSpace(output)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return RemoteHostStats{}, fmt.Errorf("unexpected remote system stats output: %q", string(trimmed))
	}
	var wire remoteHostStatsWire
	if err := json.Unmarshal(trimmed, &wire); err != nil {
		return RemoteHostStats{}, fmt.Errorf("failed to parse remote system stats: %w", err)
	}
	stats := RemoteHostStats{Ok: true}
	if wire.CPU != nil {
		stats.CPUAvailable = true
		stats.CPUUsagePercent = wire.CPU.UsagePercent
	}
	if wire.Load != nil {
		stats.LoadAvailable = true
		stats.Load1, stats.Load5, stats.Load15 = wire.Load.Load1, wire.Load.Load5, wire.Load.Load15
	}
	if wire.Memory != nil {
		stats.MemAvailable = true
		stats.MemUsedBytes, stats.MemTotalBytes, stats.MemUsagePercent = wire.Memory.UsedBytes, wire.Memory.TotalBytes, wire.Memory.UsagePercent
	}
	if wire.Disk != nil {
		stats.DiskAvailable = true
		stats.DiskUsedBytes, stats.DiskTotalBytes, stats.DiskUsagePercent = wire.Disk.UsedBytes, wire.Disk.TotalBytes, wire.Disk.UsagePercent
	}
	if wire.Accounts != nil {
		stats.AccountsAvailable = true
		stats.Accounts = make([]AccountUsage, 0, len(*wire.Accounts))
		for _, a := range *wire.Accounts {
			usage := AccountUsage{Name: termtext.CleanField(a.Name), Known: a.Known, UnknownReason: termtext.CleanField(a.UnknownReason)}
			if a.UpdatedAt > 0 {
				usage.UpdatedAt = time.Unix(a.UpdatedAt, 0)
				usage.HasUpdatedAt = true
			}
			if a.FiveHourPercent != nil {
				usage.FiveHour = AccountUsageWindow{Known: true, Percent: *a.FiveHourPercent}
			}
			if a.SevenDayPercent != nil {
				usage.SevenDay = AccountUsageWindow{Known: true, Percent: *a.SevenDayPercent}
			}
			stats.Accounts = append(stats.Accounts, usage)
		}
	}
	stats.SSHError = termtext.CleanField(wire.SSHError)
	if wire.SSHSessions != nil {
		stats.SSHAvailable = true
		stats.SSHSessions = make([]RemoteSSHSession, 0, len(*wire.SSHSessions))
		for _, s := range *wire.SSHSessions {
			entry := RemoteSSHSession{User: termtext.CleanField(s.User), Count: s.Count, From: termtext.CleanField(s.From)}
			if s.Since > 0 {
				entry.Since, entry.HasSince = time.Unix(s.Since, 0), true
			}
			stats.SSHSessions = append(stats.SSHSessions, entry)
		}
	}
	return stats, nil
}

// FetchAccounts lists the named Claude account slots configured on the remote
// (its `accounts --json`), so the TUI's remote new-session dialog offers the
// server's slots rather than this machine's. Read-only: only names travel back;
// no config directory or credential file is copied in either direction. A
// remote too old for `accounts` fails the call, and the caller then hides the
// account row instead of offering local names the server would reject.
func (r *SSHRunner) FetchAccounts(ctx context.Context) ([]string, error) {
	output, err := r.Run(ctx, "accounts", "--json")
	if err != nil {
		return nil, err
	}
	return parseRemoteAccountNames(output)
}

// parseRemoteAccountNames extracts the slot names from `accounts --json`
// output. The remote's config_dir values are deliberately dropped: a path on
// the server means nothing here and must never be shown as something to pick.
func parseRemoteAccountNames(output []byte) ([]string, error) {
	trimmed := bytes.TrimSpace(output)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, fmt.Errorf("unexpected remote accounts output: %q", string(trimmed))
	}
	var entries []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(trimmed, &entries); err != nil {
		return nil, fmt.Errorf("failed to parse remote accounts: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		// A slot name is passed back to the remote (--account): one with
		// controls is refused, not rewritten into another slot's name.
		if name := strings.TrimSpace(e.Name); name != "" && termtext.Safe(name) {
			names = append(names, name)
		}
	}
	return names, nil
}

// FetchMCPs lists the MCP names defined in the remote's own config.toml (its
// `mcp list --quiet`, one name per line), so the TUI's remote new-session
// dialog offers the server's MCPs rather than this machine's. Read-only and
// names only: the quiet form never serializes a definition, so no command,
// args, URL or env (where credentials commonly live) crosses SSH at all,
// unlike `--json`, which ships every field. Nothing local is sent. A remote
// too old for `mcp list --quiet` fails the call (unknown flag exits non-zero),
// and the caller then hides the row instead of offering local names the
// server would reject.
func (r *SSHRunner) FetchMCPs(ctx context.Context) ([]string, error) {
	output, err := r.Run(ctx, "mcp", "list", "--quiet")
	if err != nil {
		return nil, err
	}
	return parseRemoteMCPNames(output), nil
}

// parseRemoteMCPNames splits `mcp list --quiet` output (one name per line)
// into a sorted list. A remote with no MCPs prints nothing in quiet mode, so
// empty output is a real, empty list. The payload is never echoed into an
// error or log.
func parseRemoteMCPNames(output []byte) []string {
	names := make([]string, 0)
	for _, line := range strings.Split(string(output), "\n") {
		// A name is passed back to the remote: refused, not rewritten,
		// when it carries controls.
		if name := strings.TrimSpace(line); name != "" && termtext.Safe(name) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// FetchPendingRecords retrieves the remote host's completion and transition
// records over the SAME ssh path every other remote fetch uses (issue #1948).
//
// Read-only on the remote: `inbox export` consumes, truncates and marks
// nothing, so draining the same host from two conductors gives both the full
// set and leaves the host's own conductor's inbox untouched.
//
// `[]` is the contract for "nothing pending", so ANY other answer is a failure
// to report, never a quiet zero (review round 2, findings 1 and 2):
//
//   - a remote too old for `inbox export` exits NON-ZERO (its flag parser
//     rejects --json), so it surfaces through r.Run's error. Diagnosing that as
//     a version problem needs the remote's version, which this layer does not
//     have; the caller probes it (staleRemoteBinaryHint) rather than guessing
//     from stdout shape. An earlier revision guessed here and got it backwards:
//     the guess never fired for a real old binary, and did fire for a current
//     one whose shell printed a banner.
//   - empty stdout with exit 0 means the remote said NOTHING, which is not the
//     same as saying "[]". Reporting it as "no records" is the same silent-zero
//     conflation the corrupt-ledger path forbids.
//
// Issue #2539: the read always names the remote's configured profile
// (--profile, "default" when unset), independent of the global -p, which is
// omitted for "default", and of the persistent channel's own -p. A remote too
// old to know --profile rejects the flag, so the drain fails instead of
// receiving every profile's records.
func (r *SSHRunner) FetchPendingRecords(ctx context.Context) ([]TransitionNotificationEvent, error) {
	output, err := r.Run(ctx, "inbox", "export", "--json", "--profile", r.exportProfile())
	if err != nil {
		return nil, remoteProfileScopeError(err)
	}

	trimmed := bytes.TrimSpace(output)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("remote returned no output at all; `inbox export --json` prints `[]` when it has nothing, so this is a failed read, not an empty host")
	}
	if trimmed[0] != '[' {
		return nil, fmt.Errorf("remote did not return a record array: %s", firstLineOf(trimmed))
	}

	var records []TransitionNotificationEvent
	if err := json.Unmarshal(trimmed, &records); err != nil {
		return nil, fmt.Errorf("failed to parse remote records: %w", err)
	}
	return sanitizeRemoteRecords(r.name, records), nil
}

// FetchRecordsAfter is the incremental talkback read: one round trip returns
// the records newer than cursor, the next cursor and the remote writer's
// status (`inbox export --json --after - --with-writer`). The cursor travels
// on stdin, not as an argument: it names one entry per recently active remote
// child, and a single argv string is capped (128 KiB on Linux), past which the
// remote shell could not even start the export. A remote whose binary
// predates --after rejects the flag; that answer is
// ErrRemoteCursorUnsupported so the caller falls back to the full export.
func (r *SSHRunner) FetchRecordsAfter(ctx context.Context, cursor RemoteCursor) (RemoteExport, error) {
	payload, err := json.Marshal(cursor)
	if err != nil {
		return RemoteExport{}, err
	}
	output, err := r.runWithStdin(ctx, payload, "inbox", "export", "--json", "--profile", r.exportProfile(), "--after", "-", "--with-writer")
	if err != nil {
		if perr := remoteProfileScopeError(err); perr != err {
			return RemoteExport{}, perr // never a fallback: the full export needs --profile too
		}
		if strings.Contains(err.Error(), "flag provided but not defined") {
			return RemoteExport{}, fmt.Errorf("%w: %s", ErrRemoteCursorUnsupported, firstLineOf([]byte(err.Error())))
		}
		return RemoteExport{}, err
	}
	trimmed := bytes.TrimSpace(output)
	if len(trimmed) == 0 {
		return RemoteExport{}, fmt.Errorf("remote returned no output at all for the incremental export; this is a failed read, not an empty host")
	}
	if trimmed[0] != '{' {
		return RemoteExport{}, fmt.Errorf("remote did not return an export object: %s", firstLineOf(trimmed))
	}
	var exp RemoteExport
	if err := json.Unmarshal(trimmed, &exp); err != nil {
		return RemoteExport{}, fmt.Errorf("failed to parse remote export: %w", err)
	}
	exp.Records = sanitizeRemoteRecords(r.name, exp.Records)
	if exp.Writer != nil {
		exp.Writer.Detail = termtext.CleanText(exp.Writer.Detail)
	}
	if exp.CursorNext.Seqs == nil {
		exp.CursorNext.Seqs = map[string]int64{}
	}
	return exp, nil
}

// exportProfile is the profile a remote export is scoped to (#2539): the
// configured one, "default" when unset.
func (r *SSHRunner) exportProfile() string {
	if p := strings.TrimSpace(r.Profile); p != "" {
		return p
	}
	return DefaultProfile
}

// ErrRemoteProfileScopeUnsupported marks a remote whose binary predates
// `inbox export --profile` (#2539). Such a remote can only answer with every
// profile's records, so the drain fails rather than receive them.
var ErrRemoteProfileScopeUnsupported = errors.New("remote does not support a profile-scoped export (inbox export --profile); update its agent-deck")

// remoteProfileScopeError classifies a rejected --profile flag as
// ErrRemoteProfileScopeUnsupported and returns any other error unchanged.
func remoteProfileScopeError(err error) error {
	if err != nil && strings.Contains(err.Error(), "flag provided but not defined: -profile") {
		return fmt.Errorf("%w: %s", ErrRemoteProfileScopeUnsupported, firstLineOf([]byte(err.Error())))
	}
	return err
}

// FetchWriterStatus asks the remote whether anything is recording transitions
// there. It is a SEPARATE call rather than a field on the export, so a remote
// too old to know the command is an error: after records have been fetched, a
// drain cannot distinguish an old binary from a host that stopped answering
// between the export and this independent liveness probe. Callers must fail
// closed rather than commit a completion-shaped partial export.
func (r *SSHRunner) FetchWriterStatus(ctx context.Context) (WriterStatus, error) {
	output, err := r.Run(ctx, "inbox", "writer-status", "--json")
	if err != nil {
		return WriterStatus{}, fmt.Errorf("writer-status command failed: %w", err)
	}
	trimmed := bytes.TrimSpace(output)
	if len(trimmed) == 0 {
		return WriterStatus{}, fmt.Errorf("writer-status command returned no output")
	}
	if trimmed[0] != '{' {
		return WriterStatus{}, fmt.Errorf("writer-status command did not return a JSON object: %s", firstLineOf(trimmed))
	}
	var status WriterStatus
	if err := json.Unmarshal(trimmed, &status); err != nil {
		return WriterStatus{}, fmt.Errorf("writer-status command returned corrupt JSON: %w", err)
	}
	status.Detail = termtext.CleanText(status.Detail) // printed verbatim by the CLI
	return status, nil
}

// firstLineOf trims a remote reply to its first line, bounded, so an error
// message quotes the remote's complaint without pasting a whole usage screen.
func firstLineOf(b []byte) string {
	s := strings.TrimSpace(termtext.CleanText(string(b)))
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	const max = 200
	if len(s) > max {
		s = strings.ToValidUTF8(s[:max], "") + "…"
	}
	return s
}

type remoteSessionOutputJSON struct {
	Content string `json:"content"`
}

func parseRemoteSessionOutput(output []byte) (string, error) {
	trimmed := bytes.TrimSpace(output)
	if len(trimmed) == 0 {
		return "", nil
	}

	var parsed remoteSessionOutputJSON
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return "", fmt.Errorf("failed to parse remote session output: %w", err)
	}

	return parsed.Content, nil
}

// FetchSessionOutput retrieves the last response content for a remote
// session, as plain text safe to print (termtext.CleanText).
func (r *SSHRunner) FetchSessionOutput(ctx context.Context, sessionID string) (string, error) {
	output, err := r.Run(ctx, "session", "output", sessionID, "--json")
	if err != nil {
		return "", err
	}

	content, err := parseRemoteSessionOutput(output)
	return termtext.CleanText(content), err
}

// FetchSessionPane retrieves the tmux capture-pane content for a remote session.
// #1101: Local TUI previews render capture-pane content (ANSI + tool UI chrome).
// Remote previews used to fetch only the parsed transcript text via
// FetchSessionOutput, which is why claude-formatted output never showed for
// SSH sessions. FetchSessionPane closes that gap by asking the remote for the
// raw pane content via `session output --pane --json`.
func (r *SSHRunner) FetchSessionPane(ctx context.Context, sessionID string) (string, error) {
	output, err := r.Run(ctx, "session", "output", sessionID, "--pane", "--json")
	if err != nil {
		return "", err
	}

	// The preview keeps the pane's colours and nothing else: every other
	// sequence (cursor moves, OSC 52, OSC 8 links) goes whole.
	content, err := parseRemoteSessionOutput(output)
	return termtext.CleanKeepSGR(content), err
}

// groupListJSON mirrors the subset of `agent-deck group list --json` output
// the TUI needs: the recursive group path tree. Counts and status are
// ignored — a group with zero sessions is still a valid move/create target.
type groupListJSON struct {
	Groups []groupListEntryJSON `json:"groups"`
}

type groupListEntryJSON struct {
	Path     string               `json:"path"`
	Children []groupListEntryJSON `json:"children,omitempty"`
}

// FetchGroupPaths retrieves the remote's full group path list from its own
// state DB via `agent-deck group list --json`. Unlike session-derived group
// buckets (which can only ever contain groups that currently hold sessions),
// the remote's group list includes EMPTY groups, so the local move dialog (M
// key on a remote session) can still offer a folder after every session has
// been moved out of it. Paths are normalized and deduped, and they keep the
// order the remote listed them in: that listing is the remote's own group
// order (siblings by their persisted Order, a parent before its children),
// which is what the TUI renders remote group headers in and what
// ReorderGroup changes.
//
// Returns nil with no error when the remote returns empty output (older
// agent-deck builds that predate the JSON shape); callers fall back to the
// groups observed on the fetched sessions.
func (r *SSHRunner) FetchGroupPaths(ctx context.Context) ([]string, error) {
	output, err := r.Run(ctx, "group", "list", "--json")
	if err != nil {
		return nil, err
	}

	trimmed := bytes.TrimSpace(output)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, nil
	}

	var parsed groupListJSON
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return nil, fmt.Errorf("failed to parse remote group list: %w", err)
	}

	return parseGroupListPaths(parsed), nil
}

// parseGroupListPaths flattens the recursive group tree from `group list
// --json` into normalized, deduped group paths in the remote's own order (a
// pre-order walk: parent, then its children as listed). Extracted as a pure
// function so the parsing is unit-testable without an SSH round-trip.
func parseGroupListPaths(parsed groupListJSON) []string {
	seen := make(map[string]bool)
	var paths []string
	var walk func(entries []groupListEntryJSON)
	walk = func(entries []groupListEntryJSON) {
		for _, e := range entries {
			p := strings.Trim(strings.TrimSpace(e.Path), "/")
			// A group path is passed back to the remote (move, reorder):
			// one with controls is refused, not rewritten.
			if p != "" && !seen[p] && termtext.Safe(p) {
				seen[p] = true
				paths = append(paths, p)
			}
			walk(e.Children)
		}
	}
	walk(parsed.Groups)
	return paths
}

// remoteGroupReorderArgs builds the argv for moving one remote group among
// its siblings: `group reorder <path> --up|--down --json`. delta < 0 moves
// up, anything else moves down. The full path is passed, which the remote
// resolves exactly, so two groups sharing a leaf name in different parents
// cannot be confused.
func remoteGroupReorderArgs(groupPath string, delta int) []string {
	direction := "--down"
	if delta < 0 {
		direction = "--up"
	}
	return []string{"group", "reorder", groupPath, direction, "--json"}
}

// groupReorderResultJSON is the payload of `group reorder --json`.
type groupReorderResultJSON struct {
	FromPosition int `json:"from_position"`
	ToPosition   int `json:"to_position"`
}

// ReorderGroup moves one group of the remote up (delta < 0) or down among its
// siblings by running `agent-deck group reorder` there, the same command the
// remote's own TUI runs for shift+up/down on a group header. The order is
// persisted in the remote's state DB, so every viewer of that remote sees it.
//
// The returned bool reports whether the remote actually changed the position:
// the remote refuses silently when the group is already at the edge of its
// siblings, and the caller must not announce a move that did not happen. An
// older remote whose reorder prints no JSON is treated as moved, since it
// exited 0.
func (r *SSHRunner) ReorderGroup(ctx context.Context, groupPath string, delta int) (bool, error) {
	output, err := r.Run(ctx, remoteGroupReorderArgs(groupPath, delta)...)
	if err != nil {
		return false, err
	}
	return parseGroupReorderMoved(output), nil
}

// parseGroupReorderMoved reads the from/to positions out of a `group reorder
// --json` payload. Output that is not JSON reports true: the command exited 0
// and nothing says the group stayed put.
func parseGroupReorderMoved(output []byte) bool {
	trimmed := bytes.TrimSpace(output)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return true
	}
	var parsed groupReorderResultJSON
	if err := json.Unmarshal(trimmed, &parsed); err != nil {
		return true
	}
	return parsed.FromPosition != parsed.ToPosition
}

// FetchCostSummary retrieves the remote agent-deck's cost summary as JSON.
// #1101: the local TUI's status-line cost segment used to show only events
// written to the local cost_events table — remote sessions' Stop hooks write
// to the remote DB, so their spend never surfaced locally. The TUI calls this
// per configured remote and folds the totals into the displayed figures.
//
// Returns nil with no error when the remote returns empty output (older
// agent-deck builds that predate `costs summary --json`). Callers should
// treat a nil summary as "remote not available; render local-only totals".
func (r *SSHRunner) FetchCostSummary(ctx context.Context) (*costs.RemoteCostSummary, error) {
	output, err := r.Run(ctx, "costs", "summary", "--json")
	if err != nil {
		return nil, err
	}

	trimmed := bytes.TrimSpace(output)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, nil
	}

	var summary costs.RemoteCostSummary
	if err := json.Unmarshal(trimmed, &summary); err != nil {
		return nil, fmt.Errorf("failed to parse remote cost summary: %w", err)
	}
	return &summary, nil
}

// DetectPlatform returns the remote host's OS and architecture (e.g., "linux", "amd64").
func (r *SSHRunner) DetectPlatform(ctx context.Context) (goos, goarch string, err error) {
	if err := ValidateSSHHost(r.Host); err != nil {
		return "", "", err
	}
	_ = sshcontrol.Dir()

	// Run uname on the remote to detect OS and machine architecture
	sshArgs := r.sshBaseArgs("uname -s -m")
	timeoutCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	cmd := newSSHCommand(timeoutCtx, sshArgs...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := runSSHCommand(cmd); err != nil {
		return "", "", fmt.Errorf("failed to detect remote platform: %w: %s", err, termtext.CleanLines(stderr.String()))
	}

	parts := strings.Fields(strings.TrimSpace(stdout.String()))
	if len(parts) != 2 {
		return "", "", fmt.Errorf("unexpected uname output: %q", stdout.String())
	}

	// Map uname output to Go's GOOS/GOARCH naming
	switch strings.ToLower(parts[0]) {
	case "linux":
		goos = "linux"
	case "darwin":
		goos = "darwin"
	default:
		return "", "", fmt.Errorf("unsupported remote OS: %q", parts[0])
	}

	switch parts[1] {
	case "x86_64", "amd64":
		goarch = "amd64"
	case "aarch64", "arm64":
		goarch = "arm64"
	default:
		return "", "", fmt.Errorf("unsupported remote arch: %q", parts[1])
	}

	return goos, goarch, nil
}

// defaultRemoteInstallSubpath mirrors where install.sh places the binary,
// relative to the remote user's $HOME (#1171).
const defaultRemoteInstallSubpath = ".local/bin/agent-deck"

// remoteExec runs a raw command string on the remote shell via ssh, optionally
// piping stdin (used to stream the binary during deploy). Stubbable in tests
// via remoteExecFn so the update path needs no real remote (#1171).
func (r *SSHRunner) remoteExec(ctx context.Context, remoteCmd string, stdin []byte) ([]byte, error) {
	if r.remoteExecFn != nil {
		return r.remoteExecFn(ctx, remoteCmd, stdin)
	}
	if err := ValidateSSHHost(r.Host); err != nil {
		return nil, err
	}
	_ = sshcontrol.Dir()

	sshArgs := r.sshBaseArgs(remoteCmd)
	cmd := newSSHCommand(ctx, sshArgs...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := runSSHCommand(cmd)
	if stderr.Len() != 0 {
		level := slog.LevelDebug
		if err != nil {
			level = slog.LevelWarn
		}
		// Keep the standard SSH authentication diagnostic without logging
		// any peer-supplied prefix, account, endpoint or other free text.
		const publicKeyDenied = "Permission denied (publickey)"
		diagnostic := "redacted"
		if bytes.Equal(bytes.TrimSpace(stderr.Bytes()), []byte(publicKeyDenied)) {
			diagnostic = publicKeyDenied
		}
		sessionLog.Log(ctx, level, "ssh_remote_stderr", slog.String("remote", r.name), slog.Int("stderr_bytes", stderr.Len()), slog.String("diagnostic", diagnostic))
	}
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, fmt.Errorf("remote command failed: %w: %s", err, termtext.CleanLines(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// runWithStdin runs one remote agent-deck command with stdin attached, under
// the same command timeout as Run. It takes a plain exec (the persistent
// channel carries argv only) through runExec, so a read-only verb refused by
// a saturated ControlMaster is retried on a dedicated connection as Run's
// are (#2355).
func (r *SSHRunner) runWithStdin(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	return r.runWithStdinFor(ctx, r.commandTimeout, stdin, args...)
}

// runWithStdinFor is runWithStdin under its own deadline (an image upload
// gets longer than the command timeout); 0 means the 30 s default.
func (r *SSHRunner) runWithStdinFor(ctx context.Context, timeout time.Duration, stdin []byte, args ...string) ([]byte, error) {
	return r.runWithStdinForLimit(ctx, timeout, stdin, 0, args...)
}

// runBoundedNoStdin is a read-only bounded remote command without stdin.
// Test runners that stub Run (runFn) keep receiving those calls; production
// uses the bounded one-shot exec path.
func (r *SSHRunner) runBoundedNoStdin(ctx context.Context, timeout time.Duration, outputLimit int64, args ...string) ([]byte, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	timeoutCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	limitOutput := func(out []byte, err error) ([]byte, error) {
		if err == nil && outputLimit > 0 && int64(len(out)) > outputLimit {
			return nil, fmt.Errorf("%w: limit %d bytes", errRemoteOutputTooLarge, outputLimit)
		}
		return out, err
	}
	if r.runFn != nil {
		return limitOutput(r.runFn(timeoutCtx, args...))
	}
	if r.runStdinFn != nil {
		return limitOutput(r.runStdinFn(timeoutCtx, nil, args...))
	}
	if err := ValidateSSHHost(r.Host); err != nil {
		return nil, err
	}
	_ = sshcontrol.Dir()
	remoteCmd := r.buildRemoteCommand(args...)
	if remoteVerbReadOnly(args) {
		remoteCmd = remoteCommandWithDeadline(timeoutCtx, remoteCmd)
	}
	return r.runExecLimit(timeoutCtx, remoteCmd, nil, remoteVerbReadOnly(args), outputLimit)
}

// runWithStdinForLimit is runWithStdinFor with a local stdout byte cap.
func (r *SSHRunner) runWithStdinForLimit(ctx context.Context, timeout time.Duration, stdin []byte, outputLimit int64, args ...string) ([]byte, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	timeoutCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	limitOutput := func(out []byte, err error) ([]byte, error) {
		if err == nil && outputLimit > 0 && int64(len(out)) > outputLimit {
			return nil, fmt.Errorf("%w: limit %d bytes", errRemoteOutputTooLarge, outputLimit)
		}
		return out, err
	}
	if r.runStdinFn != nil {
		return limitOutput(r.runStdinFn(timeoutCtx, stdin, args...))
	}
	if r.runFn != nil {
		return limitOutput(r.runFn(timeoutCtx, args...))
	}
	remoteCmd := r.buildRemoteCommand(args...)
	if r.remoteExecFn != nil {
		return limitOutput(r.remoteExecFn(timeoutCtx, remoteCmd, stdin))
	}
	if err := ValidateSSHHost(r.Host); err != nil {
		return nil, err
	}
	_ = sshcontrol.Dir()
	return r.runExecLimit(timeoutCtx, remoteCmd, stdin, remoteVerbReadOnly(args), outputLimit)
}

// remoteVersionRe matches the first semver-looking token (with optional
// dotted/pre-release tail) in `agent-deck version` output. The leading "v" is
// optional and not captured.
var remoteVersionRe = regexp.MustCompile(`v?(\d+\.\d+\.\d+(?:[.\-][0-9A-Za-z.\-]+)?(?:\+[0-9A-Za-z.\-]+)?)`)

// parseRemoteVersion extracts the binary's ACTUAL current version from
// `agent-deck version` output, e.g. "Agent Deck v0.20.2" -> "0.20.2".
//
// It returns the FIRST semver token, which is the real current version right
// after "Agent Deck v". This matters because a binary one release behind prints
// its version with an "(update available: vNEWER)" suffix, e.g.
// "Agent Deck v1.9.49 (update available: v1.9.55)". A naive
// strings.LastIndex(out, "v") landed on the advertised newer version and
// returned "1.9.55)" (trailing paren and all), so callers mis-read the remote
// as already up to date and skipped the update — a catch-22 where a remote
// could never be updated while it advertised one. Anchoring on the first
// semver token fixes that and is robust to trailing punctuation/whitespace.
//
// Falls back to the trimmed raw input when no semver token is found so callers
// still behave.
func parseRemoteVersion(raw string) string {
	out := strings.TrimSpace(raw)
	if m := remoteVersionRe.FindStringSubmatch(out); m != nil {
		return m[1]
	}
	return termtext.CleanField(out)
}

// versionAt runs `<path> version` on the remote and parses the reported
// version. found is false when the binary cannot be executed (missing/not on
// $PATH).
func (r *SSHRunner) versionAt(ctx context.Context, path string) (version string, found bool) {
	timeoutCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := r.remoteExec(timeoutCtx, shellQuote(path)+" version", nil)
	if err != nil {
		return "", false
	}
	return parseRemoteVersion(string(out)), true
}

// CheckBinary reports the version of agent-deck as found on the remote's $PATH.
// Returns found=false if the binary is not installed / not on $PATH.
func (r *SSHRunner) CheckBinary(ctx context.Context) (version string, found bool) {
	return r.versionAt(ctx, r.AgentDeckPath)
}

// remoteHome resolves the remote user's $HOME, or "" on failure.
func (r *SSHRunner) remoteHome(ctx context.Context) string {
	timeoutCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := r.remoteExec(timeoutCtx, `printf %s "$HOME"`, nil)
	if err != nil {
		return ""
	}
	// A home with controls is not used: cleaning it would name another path.
	home := strings.TrimSpace(string(out))
	if !termtext.Safe(home) {
		return ""
	}
	return home
}

// expandHome replaces a leading ~ / $HOME in path with the remote user's home,
// so the result is an absolute path safe to shell-quote. Returns path unchanged
// if it is already absolute or $HOME cannot be resolved.
func (r *SSHRunner) expandHome(ctx context.Context, path string) string {
	rest := ""
	switch {
	case path == "~" || path == "$HOME":
		rest = ""
	case strings.HasPrefix(path, "~/"):
		rest = path[1:] // keep leading "/"
	case strings.HasPrefix(path, "$HOME/"):
		rest = path[len("$HOME"):]
	default:
		return path
	}
	home := r.remoteHome(ctx)
	if home == "" {
		return path
	}
	return strings.TrimRight(home, "/") + rest
}

// ResolveRemotePath determines the absolute filesystem path the remote actually
// executes agent-deck from. This is the heart of the #1171 fix: deploying to a
// bare relative name ("agent-deck") landed the binary in ~/agent-deck while the
// remote ran ~/.local/bin/agent-deck from its $PATH. Resolution order:
//  1. an explicit agent_deck_path from config (with ~ expanded), else
//  2. `command -v agent-deck` — the binary the remote's $PATH actually runs, else
//  3. the install.sh default: $HOME/.local/bin/agent-deck.
func (r *SSHRunner) ResolveRemotePath(ctx context.Context) string {
	if p := strings.TrimSpace(r.configuredPath); p != "" {
		return r.expandHome(ctx, p)
	}

	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if out, err := r.remoteExec(probeCtx, "command -v agent-deck 2>/dev/null", nil); err == nil {
		// command -v can emit multiple lines; take the first absolute path.
		for _, line := range strings.Split(string(out), "\n") {
			if p := strings.TrimSpace(line); strings.HasPrefix(p, "/") && termtext.Safe(p) {
				return p
			}
		}
	}

	if home := r.remoteHome(ctx); home != "" {
		return strings.TrimRight(home, "/") + "/" + defaultRemoteInstallSubpath
	}
	return "~/" + defaultRemoteInstallSubpath
}

// DeployBinary streams binaryData to remotePath on the remote, creating the
// parent directory and marking it executable. It pipes through `ssh "cat > ..."`
// rather than scp so the remote shell handles the path uniformly; remotePath is
// expected to be absolute (see ResolveRemotePath) (#1171).
//
// When the remote user cannot write the install directory (a root-owned
// /usr/local/bin, #2164) the deploy goes through `sudo -n` if the remote
// grants it without a password; otherwise it fails with
// InstallPathNotWritableError naming the path, the user and the remedy,
// never a bare "permission denied" on the staged file.
func (r *SSHRunner) DeployBinary(ctx context.Context, binaryData []byte, remotePath string) error {
	// A symlink at the install path (the documented remedy for a root-owned
	// /usr/local/bin points it at ~/.local/bin/agent-deck) is followed: the
	// file it names is what $PATH and the remote's service units run, and
	// putting a regular file over the link would leave that file behind
	// forever (#2244). Writability, staging and the lock all concern the
	// resolved file's directory.
	resolved, err := r.resolveRemoteFile(ctx, remotePath)
	if err != nil {
		return err
	}
	return r.deployResolvedBinary(ctx, binaryData, resolved, "")
}

// deployResolvedBinary runs the deploy script against a path that has
// already been resolved through any symlinks.
func (r *SSHRunner) deployResolvedBinary(ctx context.Context, binaryData []byte, remotePath, expectedVersion string) error {
	return r.deployResolvedPayload(ctx, binaryData, remotePath, "", expectedVersion)
}

func (r *SSHRunner) deployResolvedPayload(ctx context.Context, binaryData []byte, remotePath, checksum, expectedVersion string) error {
	dir := remotePath
	if idx := strings.LastIndex(remotePath, "/"); idx > 0 {
		dir = remotePath[:idx]
	}

	// remoteDeployScript runs as the remote user when the directory is
	// writable, otherwise as root through sudo -n. The probe uses the same
	// binary (`sh`) the real call does, so a sudoers rule that allows
	// `true` but not `sh` is not mistaken for permission to deploy.
	script := shellQuote(remoteDeployScript)
	args := shellQuote(dir) + " " + shellQuote(remotePath) + " " + shellQuote(checksum) + " " + shellQuote(expectedVersion)
	// Neither route, or sudo refused the real command after allowing the
	// probe (exit 1 from sudo itself; the script's own failures exit 4 or
	// 5 and pass through): report "<prefix><path><infix><user>" on stderr
	// with the exit code parseInstallPathNotWritable recognises.
	report := fmt.Sprintf("printf '%s%%s%s%%s\\n' %s \"$(id -un)\" >&2; exit %d",
		installPathNotWritablePrefix, installPathNotWritableInfix, shellQuote(remotePath), installPathNotWritableExit)
	// The direct route needs a writable directory and, when the file
	// exists, ownership of it: a non-root deploy over someone else's file
	// would silently change its owner, so that case takes the sudo route,
	// where the script restores the owner.
	quotedPath := shellQuote(remotePath)
	cmd := fmt.Sprintf("mkdir -p %s 2>/dev/null; if [ -w %s ] && { [ ! -e %s ] || [ -O %s ]; }; then sh -c %s sh %s; "+
		"elif sudo -n sh -c true 2>/dev/null; then sudo -n sh -c %s sh %s || { rc=$?; case $rc in 4|5|6) exit $rc;; esac; %s; }; else %s; fi",
		shellQuote(dir), shellQuote(dir), quotedPath, quotedPath, script, args, script, args, report, report)

	deployCtx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()
	if _, err := r.remoteExec(deployCtx, cmd, binaryData); err != nil {
		if notWritable := parseInstallPathNotWritable(err.Error()); notWritable != nil {
			// Keep whatever else the remote said (a sudo refusal, a full
			// disk under sudo) behind the typed error.
			return fmt.Errorf("%w (remote output: %s)", notWritable, strings.TrimSpace(err.Error()))
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return fmt.Errorf("failed to deploy binary to %s: %w", remotePath, err)
		}
		if strings.Contains(err.Error(), remoteDeployBusyMarker) {
			return fmt.Errorf("%w: %s", ErrRemoteDeployBusy, remotePath)
		}
		return fmt.Errorf("failed to deploy binary to %s: %w", remotePath, err)
	}
	return nil
}

// remoteResolveFn is a POSIX sh function that follows symlinks (file and
// directory) to the real path, the way `readlink -f` does on GNU systems,
// without depending on it: macOS remotes gained readlink -f only recently
// and BSD ones may not have it.
const remoteResolveFn = `resolve() { f="$1"; n=0; while [ -L "$f" ] && [ "$n" -lt 40 ]; do l=$(readlink "$f"); case "$l" in /*) f="$l";; *) f="$(dirname "$f")/$l";; esac; n=$((n+1)); done; d=$(cd "$(dirname "$f")" 2>/dev/null && pwd -P) || d=$(dirname "$f"); printf '%s/%s' "$d" "$(basename "$f")"; }; `

// ErrRemoteProbeFailed is returned when the remote could not say what it
// runs (the `command -v`, resolve or version probe failed or answered
// ambiguously). The deploy then touches nothing: an unknown binary is not
// an old one (#2245 review).
var ErrRemoteProbeFailed = errors.New("could not determine what the remote runs; nothing deployed")

// resolveRemoteFile returns path with every symlink followed.
func (r *SSHRunner) resolveRemoteFile(ctx context.Context, path string) (string, error) {
	resolved, err := r.remoteResolvedPath(ctx, "resolve "+shellQuote(path))
	if err != nil {
		return "", fmt.Errorf("%w: resolving %s: %v", ErrRemoteProbeFailed, path, err)
	}
	return resolved, nil
}

// remotePathBinary returns the resolved file behind `command -v agent-deck`
// on the remote; found is false when nothing on $PATH answers to that
// name, and err is set when the probe itself failed or answered with
// something that is not a path.
func (r *SSHRunner) remotePathBinary(ctx context.Context) (path string, found bool, err error) {
	resolved, err := r.remoteResolvedPath(ctx, `pb=$(command -v agent-deck 2>/dev/null); if [ -z "$pb" ]; then printf NONE; else resolve "$pb"; fi`)
	if err != nil {
		if errors.Is(err, errRemoteNothingOnPath) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("%w: locating agent-deck on the remote's $PATH: %v", ErrRemoteProbeFailed, err)
	}
	return resolved, true, nil
}

// errRemoteNothingOnPath is remoteResolvedPath's answer to the NONE marker.
var errRemoteNothingOnPath = errors.New("nothing on PATH")

// remoteResolvedPath runs cmd on the remote with remoteResolveFn defined and
// returns the absolute path it prints. A failed command, or an answer that
// is not an absolute path (an alias, a function body), is an error.
func (r *SSHRunner) remoteResolvedPath(ctx context.Context, cmd string) (string, error) {
	timeoutCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := r.remoteExec(timeoutCtx, remoteResolveFn+cmd, nil)
	if err != nil {
		return "", err
	}
	resolved := strings.TrimSpace(string(out))
	if resolved == "NONE" {
		return "", errRemoteNothingOnPath
	}
	if !strings.HasPrefix(resolved, "/") || strings.ContainsAny(resolved, "\n") {
		return "", fmt.Errorf("ambiguous answer %q", resolved)
	}
	// The path is deployed to and printed in the install report: one with
	// controls is refused, not rewritten into another path.
	if !termtext.Safe(resolved) {
		return "", fmt.Errorf("remote path has control characters: %q", resolved)
	}
	return resolved, nil
}

// remoteSameFile reports whether a and b are the same inode on the remote
// (test -ef follows symlinks).
func (r *SSHRunner) remoteSameFile(ctx context.Context, a, b string) bool {
	timeoutCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err := r.remoteExec(timeoutCtx, "[ "+shellQuote(a)+" -ef "+shellQuote(b)+" ]", nil)
	return err == nil
}

// remotePathRunsFile reports whether `command -v agent-deck` on the remote
// resolves to the same inode as file (test -ef follows symlinks).
func (r *SSHRunner) remotePathRunsFile(ctx context.Context, file string) bool {
	timeoutCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err := r.remoteExec(timeoutCtx, `pb=$(command -v agent-deck 2>/dev/null); [ -n "$pb" ] && [ "$pb" -ef `+shellQuote(file)+` ]`, nil)
	return err == nil
}

// ErrRemoteDeployBusy is returned when another deploy holds the lock on the
// remote's install path; the caller retries later or lets the other finish.
var ErrRemoteDeployBusy = errors.New("another agent-deck deploy is writing the install path")

// remoteDeployBusyMarker is what remoteDeployScript prints when it cannot
// take the lock.
const remoteDeployBusyMarker = "agent-deck: another deploy holds "

// remoteDeployScript is the body of a deploy, run as `sh -c SCRIPT sh DIR
// PATH` either directly or under sudo -n. It stages the bytes from stdin to
// a sibling temp file unique to this process and renames it into place
// rather than redirecting onto PATH directly: agent-deck keeps a long-lived
// `session attach` process running from PATH, so truncating it in place
// makes the kernel reject the write with ETXTBSY. rename(2) only repoints
// the directory entry, so it succeeds while the old binary is still
// executing; the next launch picks up the new binary.
//
// Two controllers deploying at once must not share a staging file (one
// could rename it into place while the other is still writing it), so the
// name carries the shell's PID and a lock directory next to PATH serialises
// deploys; a lock older than 15 minutes is treated as abandoned.
//
// The script never puts a regular file over a symlink (exit 6), checked
// before streaming and again right before the rename: the caller resolves
// links first, and the guard keeps a race or a stale resolution from
// orphaning the link target (#2244). The previous file's mode and owner are
// kept: as root a chown restores uid and gid, as the owning user a chgrp
// restores the group (either failing aborts the deploy with the original
// in place, exit 5), and the mode is
// then made readable and executable for everyone so a root umask of 077
// under sudo still leaves the binary runnable by the remote user.
const remoteDeployScript = `d="$1"; p="$2"; checksum="${3:-}"; expected="${4:-}"; lock="$p.lock"; t="$p.new.$$"; archive="$p.archive.$$"
if [ -L "$p" ]; then printf '` + remoteDeploySymlinkMarker + `%s\n' "$p" >&2; exit ` + remoteDeploySymlinkExitStr + `; fi
mkdir -p "$d"
if [ -d "$lock" ]; then find "$lock" -maxdepth 0 -mmin +15 -exec rmdir {} \; 2>/dev/null || true; fi
if ! mkdir "$lock" 2>/dev/null; then printf '` + remoteDeployBusyMarker + `%s\n' "$p" >&2; exit 4; fi
trap '[ ! -f "$t" ] || unlink "$t"; [ ! -f "$archive" ] || unlink "$archive"; rmdir "$lock" 2>/dev/null' EXIT HUP INT TERM
mode=755; own=""
if [ -e "$p" ]; then
  m=$(stat -c %a "$p" 2>/dev/null || stat -f %Lp "$p" 2>/dev/null); [ -n "$m" ] && mode="$m"
  own=$(stat -c %u:%g "$p" 2>/dev/null || stat -f %u:%g "$p" 2>/dev/null)
fi
stage() {
  if [ -z "$checksum" ]; then cat > "$t"; return $?; fi
  if ! cat > "$archive"; then return 5; fi
  if command -v sha256sum >/dev/null 2>&1; then
    digest=$(sha256sum "$archive") || return 5
  elif command -v shasum >/dev/null 2>&1; then
    digest=$(shasum -a 256 "$archive") || return 5
  else
    printf 'agent-deck: sha256sum or shasum is required\n' >&2; return 5
  fi
  digest="${digest%% *}"
  if [ "$digest" != "$checksum" ]; then
    printf 'agent-deck: archive checksum mismatch\n' >&2; return 5
  fi
  members=$(tar -tzf "$archive") || return 5
  count=$(printf '%s\n' "$members" | awk '$0 == "agent-deck" { n++ } END { print n+0 }')
  if [ "$count" != 1 ]; then
    printf 'agent-deck: archive must contain one root agent-deck binary\n' >&2; return 5
  fi
  entry=$(tar -tvzf "$archive" agent-deck) || return 5
  case "$entry" in -*) ;; *) printf 'agent-deck: archive binary must be a regular file\n' >&2; return 5;; esac
  tar -xzOf "$archive" agent-deck > "$t" && [ -s "$t" ]
}
if stage && chmod "$mode" "$t" && chmod a+rx "$t"; then
  if [ -n "$expected" ]; then
    output=$(` + update.SkipUpdateCheckEnv + `=1 "$t" version) || { printf 'agent-deck: staged binary cannot execute\n' >&2; exit 5; }
    actual=$(printf '%s\n' "$output" | sed -n 's/^Agent Deck v\([^ ]*\).*/\1/p' | head -n 1)
    if [ "$actual" != "$expected" ]; then printf 'agent-deck: staged binary version mismatch\n' >&2; exit 5; fi
  fi
  if [ -n "$own" ]; then
    if [ "$(id -u)" = 0 ]; then
      if ! chown "$own" "$t"; then printf 'agent-deck: could not keep owner %s on %s\n' "$own" "$p" >&2; exit 5; fi
    else
      g="${own#*:}"; tg=$(stat -c %g "$t" 2>/dev/null || stat -f %g "$t" 2>/dev/null)
      if [ -n "$g" ] && [ "$g" != "$tg" ] && ! chgrp "$g" "$t"; then printf 'agent-deck: could not keep group %s on %s\n' "$g" "$p" >&2; exit 5; fi
    fi
  fi
  if [ -L "$p" ]; then printf '` + remoteDeploySymlinkMarker + `%s\n' "$p" >&2; exit ` + remoteDeploySymlinkExitStr + `; fi
  if mv -f "$t" "$p"; then exit 0; fi
fi
printf 'agent-deck: deploy to %s failed\n' "$p" >&2; exit 5`

// The script's refusal to replace a symlink, and its exit status.
const (
	remoteDeploySymlinkMarker  = "agent-deck: refusing to replace symlink "
	remoteDeploySymlinkExit    = 6
	remoteDeploySymlinkExitStr = "6"
)

// The remote deploy script reports an unwritable install directory on stderr
// as "<prefix><path><infix><user>" with installPathNotWritableExit, which the
// controller turns back into update.InstallPathNotWritableError.
const (
	installPathNotWritablePrefix = "agent-deck: install path "
	installPathNotWritableInfix  = " is not writable by "
	installPathNotWritableExit   = 3
)

var installPathNotWritableRe = regexp.MustCompile(regexp.QuoteMeta(installPathNotWritablePrefix) + `(.+?)` + regexp.QuoteMeta(installPathNotWritableInfix) + `(\S+)`)

// parseInstallPathNotWritable recovers the structured error from a failed
// remote deploy's output; nil when the failure was something else.
func parseInstallPathNotWritable(output string) *update.InstallPathNotWritableError {
	m := installPathNotWritableRe.FindStringSubmatch(output)
	if m == nil {
		return nil
	}
	return &update.InstallPathNotWritableError{Path: m[1], User: m[2]}
}

// InstallBinary resolves the remote's real agent-deck path, deploys binaryData
// there, then verifies the remote actually runs expectedVersion from its $PATH.
// It returns an actionable error instead of a false success when the deployed
// binary is not the one the remote executes (#1171).
//
// The configured path and the binary `command -v agent-deck` finds are both
// resolved through symlinks. When they are the same file there is one
// deploy. When they differ, the $PATH binary is what the remote runs, so it
// is updated first, and the configured path too so the controller's own
// commands over it see the same version; the report names both (#2244).
// Verification then checks that $PATH resolves to the deployed inode and
// reports expectedVersion.
func (r *SSHRunner) InstallBinary(ctx context.Context, binaryData []byte, expectedVersion string) error {
	return r.InstallBinaryWithForce(ctx, binaryData, expectedVersion, false)
}

// InstallBinaryWithForce permits replacing newer PATH targets when forced.
func (r *SSHRunner) InstallBinaryWithForce(ctx context.Context, binaryData []byte, expectedVersion string, force bool) error {
	want := strings.TrimPrefix(expectedVersion, "v")
	return r.installPayload(ctx, expectedVersion, false, force, func(target string) error {
		// want must reach remoteDeployScript's "$expected" so it runs the
		// staged binary's `--version` and refuses to rename a corrupt or
		// truncated transfer into place (#2340: InstallBinary used to call
		// deployResolvedBinary with no version, silently skipping the
		// remote-side check that InstallLocalArchive already had, and a
		// transfer cut mid-stream landed at the final path unverified).
		return r.deployResolvedBinary(ctx, binaryData, target, want)
	})
}

// PreviewInstall resolves the same targets as an installation without writing.
func (r *SSHRunner) PreviewInstall(ctx context.Context, expectedVersion string) error {
	return r.PreviewInstallWithForce(ctx, expectedVersion, false)
}

// PreviewInstallWithForce includes newer PATH targets when force is requested.
func (r *SSHRunner) PreviewInstallWithForce(ctx context.Context, expectedVersion string, force bool) error {
	return r.installPayload(ctx, expectedVersion, true, force, nil)
}

var remoteArchiveChecksumRe = regexp.MustCompile(`^[a-fA-F0-9]{64}$`)

// InstallLocalArchive streams a release-layout archive and verifies its digest
// on the remote before extracting or replacing any binary.
func (r *SSHRunner) InstallLocalArchive(ctx context.Context, archive []byte, checksum, expectedVersion string, dryRun bool) error {
	return r.InstallLocalArchiveWithForce(ctx, archive, checksum, expectedVersion, dryRun, false)
}

// InstallLocalArchiveWithForce permits replacing a newer PATH binary when forced.
func (r *SSHRunner) InstallLocalArchiveWithForce(ctx context.Context, archive []byte, checksum, expectedVersion string, dryRun, force bool) error {
	if !remoteArchiveChecksumRe.MatchString(checksum) {
		return fmt.Errorf("invalid archive SHA-256 checksum")
	}
	return r.installPayload(ctx, expectedVersion, dryRun, force, func(target string) error {
		return r.deployResolvedPayload(ctx, archive, target, strings.ToLower(checksum), strings.TrimPrefix(expectedVersion, "v"))
	})
}

func (r *SSHRunner) installPayload(ctx context.Context, expectedVersion string, dryRun, force bool, deploy func(string) error) error {
	r.installReport = ""
	want := strings.TrimPrefix(expectedVersion, "v")
	// Every probe must answer before anything is written: a path that
	// cannot be resolved or a $PATH binary whose version cannot be read is
	// unknown, not old, and is left exactly as it is.
	configured, err := r.resolveRemoteFile(ctx, r.ResolveRemotePath(ctx))
	if err != nil {
		return err
	}
	onPath, onPathFound, err := r.remotePathBinary(ctx)
	if err != nil {
		return err
	}

	// The $PATH binary is a second target only when it is a different file
	// with a successfully read version needing replacement. Equal-core builds
	// with different metadata also need deployment. A newer release stays
	// untouched unless force explicitly permits a downgrade.
	var targets []string
	pathLeft := ""
	if onPathFound && onPath != configured {
		pathVer, found := r.versionAt(ctx, onPath)
		switch {
		case !found || !isVersionString(pathVer):
			return fmt.Errorf("%w: could not read the version of the remote's $PATH binary %s (got %q)", ErrRemoteProbeFailed, onPath, pathVer)
		case !force && (update.CompareVersions(pathVer, want) > 0 || pathVer == want):
			pathLeft = fmt.Sprintf("left the remote's $PATH binary %s at v%s (not older than v%s)", onPath, pathVer, want)
		default:
			targets = append(targets, onPath)
		}
	}
	targets = append(targets, configured)

	if dryRun {
		r.installReport = "would deploy v" + want + " to " + strings.Join(targets, " and ")
		if pathLeft != "" {
			r.installReport += "; " + pathLeft
		}
		return nil
	}
	var done []string
	for _, target := range targets {
		if err := deploy(target); err != nil {
			r.installReport = r.installReportFor(done, onPath, configured, pathLeft)
			return err
		}
		done = append(done, target)
	}
	r.installReport = r.installReportFor(done, onPath, configured, pathLeft)

	// A $PATH binary deliberately left newer: the deployed configured path
	// is verified on its own, and $PATH keeps running the newer one.
	if pathLeft != "" {
		if deployedVer, found := r.versionAt(ctx, configured); found && deployedVer == want {
			return nil
		}
		return fmt.Errorf("post-deploy verification failed: remote does not report v%s at %s", want, configured)
	}

	// The binary the remote actually runs: bare `agent-deck` through its $PATH.
	pathVer, found := r.versionAt(ctx, "agent-deck")
	if found && pathVer == want {
		if !r.remotePathRunsFile(ctx, targets[0]) {
			return fmt.Errorf("the remote's $PATH agent-deck reports v%s but is not the file deployed to %s; "+
				"check for a wrapper or a second copy on the remote's PATH, or set agent_deck_path to it", want, targets[0])
		}
		return nil
	} else if found {
		// Something is on $PATH but it is not what we just deployed.
		return fmt.Errorf("deployed v%s to %s, but the remote runs v%s from $PATH; "+
			"set agent_deck_path to the binary the remote's PATH finds (command -v agent-deck) or fix the remote's PATH", want, targets[0], pathVer)
	}

	// Nothing on $PATH. If the deployed binary itself reports the right version,
	// the install worked but the location is not on $PATH yet. With an
	// explicit agent_deck_path that is exactly how the controller reaches
	// this remote, so the update succeeded and the missing entry is a
	// warning for sessions started over SSH (#2249); without one the
	// controller itself runs `agent-deck` through PATH, so it is a failure.
	if deployedVer, found := r.versionAt(ctx, configured); found && deployedVer == want {
		if entry := strings.TrimSpace(r.configuredPath); entry != "" {
			// The version alone is not identity: the configured entry (as
			// written, symlink and all) must still be the file that was
			// deployed, checked by inode now, after the deploy.
			entry = r.expandHome(ctx, entry)
			if !r.remoteSameFile(ctx, entry, configured) {
				return fmt.Errorf("post-deploy verification failed: agent_deck_path %s no longer resolves to the deployed file %s (v%s); "+
					"check what the path points at on the remote", entry, configured, want)
			}
			r.installReport += fmt.Sprintf("; warning: %s is not on the remote's non-interactive PATH (add %s to PATH)", configured, filepath.Dir(configured))
			if spawnPathCoversUserBinDir(filepath.Dir(configured), r.remoteHome(ctx)) {
				// The spawn prelude (spawn_path.go) puts the standard user
				// bin dirs in front of a session's PATH, so the sessions the
				// remote starts find this binary; only a bare `ssh host
				// agent-deck` still needs the entry.
				r.installReport += "; sessions the remote starts add it to PATH themselves"
			} else {
				r.installReport += "; sessions started via SSH may need PATH"
			}
			return nil
		}
		return fmt.Errorf("installed v%s at %s, but it is not on the remote's $PATH; "+
			"add %s to PATH or set agent_deck_path to a $PATH location", want, configured, configured)
	}

	return fmt.Errorf("post-deploy verification failed: remote does not report v%s at %s or on $PATH", want, configured)
}

// installReportFor words where the binary went (and what was left alone) so
// the report is right even when a later deploy fails.
func (r *SSHRunner) installReportFor(done []string, onPath, configured, pathLeft string) string {
	parts := make([]string, 0, 3)
	switch {
	case len(done) == 2:
		parts = append(parts, fmt.Sprintf("deployed to %s (the remote's $PATH binary) and to %s (agent_deck_path); set agent_deck_path to %s to keep one copy", onPath, configured, onPath))
	case len(done) == 1 && done[0] == onPath && onPath != configured:
		parts = append(parts, fmt.Sprintf("deployed to %s (the remote's $PATH binary); %s (agent_deck_path) not deployed", onPath, configured))
	case len(done) == 1:
		parts = append(parts, "deployed to "+done[0])
	default:
		parts = append(parts, "nothing deployed")
	}
	if pathLeft != "" {
		parts = append(parts, pathLeft)
	}
	return strings.Join(parts, "; ")
}

// LastInstallReport says where the last InstallBinary put the binary.
func (r *SSHRunner) LastInstallReport() string { return r.installReport }

// sshConnOpts returns the SSH -o options shared by every connection agent-deck
// makes. They are the single source of truth for agent-deck's host-key stance:
//
//   - Host-key checking is left at ssh's secure default. agent-deck NEVER passes
//     StrictHostKeyChecking=no and NEVER points UserKnownHostsFile at /dev/null,
//     so an unknown or changed host key surfaces ssh's "Host key verification
//     failed" error (verified against the user's ~/.ssh/known_hosts) instead of
//     being silently trusted — MITM protection.
//   - BatchMode=yes makes that failure fast and non-interactive on EVERY path
//     (run, stream, deploy, and attach), so an unknown key or a missing
//     credential errors clearly instead of hanging on a prompt.
//   - ConnectTimeout bounds the dial.
//
// See the README "Remote Instances" section for the documented assumption.
func (r *SSHRunner) sshConnOpts() []string {
	opts := sessionSSHConnOpts()
	// The poll listing of a large fleet is ~645KB of JSON that compresses
	// ~10x (~60KB); on a slow link the raw transfer alone can exhaust the
	// 30s poll bound. Compression is cheap on the text this runner moves.
	opts = append(opts, "-o", "Compression=yes")
	if r.sshConfig != "" {
		// A provider sandbox's own ssh_config (HostName, Port, key,
		// known_hosts), with its own mux socket so it never rides another
		// remote's master that %C would match (see sshcontrol.ControlPathFor).
		for i := range opts {
			if strings.HasPrefix(opts[i], "ControlPath=") {
				opts[i] = "ControlPath=" + sshcontrol.ControlPathFor(r.sshConfig)
			}
		}
		opts = append([]string{"-F", r.sshConfig}, opts...)
	}
	return opts
}

// ValidateSSHHost rejects host strings ssh would misinterpret as options rather
// than a destination. A host beginning with "-" (e.g. "-oProxyCommand=…") is
// argument injection: passed as a discrete argv element, ssh parses it as a
// flag and can be coerced into running an arbitrary local command. Whitespace
// and empty hosts are rejected too. Hosts come from the user's own config, but
// this closes the option-injection vector cheaply (#1206). The rule lives in
// internal/sshcontrol so internal/terminal's attach launcher shares it.
func ValidateSSHHost(host string) error {
	return sshcontrol.ValidateHost(host)
}

// sshBaseArgs returns common SSH args for running a raw command on the
// remote. ServerAlive probes tear down a link that died under the command
// (laptop sleep, VPN flap, NAT expiry) within about 45 s instead of the OS
// keepalive's hours (#5); one-shot execs need them too, since a poller may
// kill the CLI and leave nothing else to bound its ssh.
func (r *SSHRunner) sshBaseArgs(remoteCmd string) []string {
	args := append(r.sshConnOpts(), sshServerAliveOpts...)
	// "--" ends ssh's options, so the host is always the destination.
	return append(args, "--", r.Host, remoteCmd)
}

// sshChannelArgs is sshBaseArgs for the persistent channel (#2174) and the
// forwarded CLI streams.
func (r *SSHRunner) sshChannelArgs(remoteCmd string) []string {
	return r.sshBaseArgs(remoteCmd)
}

// remoteVerbReadOnly reports whether args is a verb that only reads remote
// state, so running it twice is harmless. Anything not listed here counts
// as mutating.
func remoteVerbReadOnly(args []string) bool {
	if len(args) == 0 {
		return false
	}
	second := ""
	if len(args) > 1 {
		second = args[1]
	}
	switch args[0] {
	case "add":
		return len(args) == 3 && args[1] == "--capabilities" && args[2] == "--json"
	case "list", "ls", "accounts", "version", "status":
		return true
	case "voice":
		return second == "state"
	case "triggers":
		// The list only; mute, unmute, run and scan write.
		return second == "" || second == "list" || strings.HasPrefix(second, "-")
	case "group":
		return second == "list"
	case "costs":
		return second == "summary"
	case "mcp", "skill":
		return second == "list"
	case "inbox":
		return second == "export" || second == "writer-status"
	case "session":
		return second == "show" || second == "output" || second == "pane" || second == "transfer-info" || second == "transfer-preflight" || second == "transfer-status"
	case "update":
		// The timer status is a read; the timer install/heal is not, but
		// it is idempotent (an active current timer is left alone), so a
		// second run after a refused or interrupted first one is harmless
		// (#2472). Any other update verb installs a binary: never retried.
		return second == "--timer-status" || second == "--install-timer" || second == "--ensure-timer"
	case "recall":
		// Every forwarded recall verb reads the remote's index; export is
		// a read too (the write happens on the puller).
		switch second {
		case "search", "sessions", "show", "context", "export", "status":
			return true
		}
	}
	return false
}

// sshAttachArgs is the ssh argv that runs an agent-deck command on a remote PTY.
func (r *SSHRunner) sshAttachArgs(args ...string) []string {
	remoteCmd := "env TERM=" + shellQuote(remoteAttachTERM()) + " " + r.buildRemoteCommand(args...)
	sshArgs := append([]string{"-tt"}, r.sshConnOpts()...)
	return append(sshArgs, "--", r.Host, remoteCmd)
}

// WebAttachCommand returns an ssh command that attaches an interactive remote
// PTY to sessionID for the web terminal bridge. It uses a dedicated SSH
// connection (-o ControlMaster=no -o ControlPath=none) with ServerAlive
// keepalives so long-lived browser terminals cannot exhaust the shared
// ControlMaster's MaxSessions slots and dead links tear down cleanly.
// When ignoreSize is true (phone web terminals), it sets
// AGENTDECK_ATTACH_IGNORE_SIZE=1 so upgraded remotes attach with
// `tmux attach-session -f ignore-size` on tmux 3.2+ while older remotes still
// attach cleanly without rejecting an unknown CLI flag.
func (r *SSHRunner) WebAttachCommand(sessionID string, ignoreSize bool) (*exec.Cmd, error) {
	if err := ValidateSSHHost(r.Host); err != nil {
		return nil, err
	}
	if strings.HasPrefix(sessionID, "-") {
		return nil, fmt.Errorf("session id %q must not start with '-'", sessionID)
	}
	if err := checkRemoteID("session id", sessionID); err != nil {
		return nil, err
	}
	envPrefix := "env TERM=xterm-256color COLORTERM=truecolor "
	if ignoreSize {
		envPrefix += "AGENTDECK_ATTACH_IGNORE_SIZE=1 "
	}
	remoteCmd := envPrefix + r.buildRemoteCommand("session", "attach", sessionID)
	args := append([]string{"-tt", "-o", "ControlMaster=no"}, r.dedicatedSSHArgs(remoteCmd)...)
	// #nosec G204 -- fixed binary; host and sessionID are validated above and
	// the remote command is built from shellQuote'd operands.
	return exec.Command("ssh", args...), nil
}

// moshAttachArgs is the mosh argv that runs an agent-deck command on the
// remote. TERM is left to mosh-server, which names the terminal mosh emulates
// rather than whatever the local one is.
func (r *SSHRunner) moshAttachArgs(args ...string) []string {
	return terminal.MoshArgsWithSSHConfig(r.Host, r.moshServer, r.sshConfig, r.remoteArgv(args...))
}

// Modern local terminals may name terminfo entries absent on the SSH host.
// Retain portable terminal types and use the common 256-color entry otherwise.
func remoteAttachTERM() string {
	terminal := os.Getenv("TERM")
	switch terminal {
	case "xterm", "xterm-256color", "screen", "screen-256color", "tmux", "tmux-256color", "linux", "vt100", "ansi", "dumb":
		return terminal
	default:
		return "xterm-256color"
	}
}

// CreateSession creates and starts a quick new session on the remote, returning its ID.
func (r *SSHRunner) CreateSession(ctx context.Context) (string, error) {
	return r.CreateSessionWithOptions(ctx, RemoteAddOptions{})
}

// RemoteAddOptions carries the new-session dialog's choices to the remote's
// own `agent-deck add`. Every name in it (account slot, MCP, branch) is
// resolved by the server against its own config and filesystem; nothing from
// this machine's config or credentials is copied. Zero values mean "remote
// default" so an untouched dialog behaves exactly as before.
type RemoteAddOptions struct {
	ClaudeOptions   *ClaudeOptions
	YoloOverride    *bool
	StartQuery      string
	AdditionalPaths []string
	ReasoningEffort string
	ParentID        string
	Tool            string // -c; empty means shell
	Title           string // -t; empty means --quick (auto-generated name)
	Path            string // positional; empty or "." means remote CWD
	Group           string // -g

	// Sandbox forwards the "Run in Docker sandbox" checkbox as -sandbox; the
	// image and other Docker settings come from the remote's own config.
	Sandbox bool
	// Account is a named slot ([profiles.<name>.claude].config_dir) that must
	// exist in the server's config.toml. A config directory path is refused.
	Account string
	// Model is the per-session model/version override (--model).
	Model string
	// MCPs are attached by name at creation (--mcp, repeatable).
	MCPs []string
	// ResumeSessionID resumes an existing Claude conversation on the server.
	ResumeSessionID string
	// ExtraArgs are already-tokenised claude CLI flags (--extra-arg,
	// repeatable). The dialog's Claude toggles travel here as the same flags
	// a local session would launch with.
	ExtraArgs []string
	// Yolo enables YOLO mode for Gemini or Codex (--yolo).
	Yolo bool
	// KimiPermissionMode forwards a Kimi session's permission mode as
	// --yolo=false (always-ask), --yolo (ask-when-needed), or --auto
	// (never-ask). Empty = remote default.
	KimiPermissionMode string
	// WorktreeBranch creates the session in a git worktree for this branch on
	// the server (-w); the branch is created there when it does not exist.
	WorktreeBranch string
	// CreateDir asks the server to create a missing Path (--create-dir). The
	// TUI sets it only after the server reported the path missing and the
	// user confirmed; a remote too old for the flag refuses the command.
	CreateDir bool
}

// remoteMissingPathMarker is the text the remote `add` prints when its
// project directory does not exist (see the add command's os.Stat check).
const remoteMissingPathMarker = "path does not exist"

// IsRemotePathMissing reports whether a remote create failed because the
// project directory does not exist on the server, so the caller can offer to
// create it and retry with RemoteAddOptions.CreateDir.
func IsRemotePathMissing(err error) bool {
	return err != nil && strings.Contains(err.Error(), remoteMissingPathMarker)
}

// remoteAddArgs builds the `agent-deck add` argument list for creating a
// session on a remote with explicit dialog values (#1353). Empty values fall
// back to remote defaults: no -c means shell, no -t means --quick
// (auto-generated name), and an empty or "." path means remote CWD.
//
// Values that cannot be forwarded safely are refused here, before any SSH
// round trip, instead of being dropped: an account given as a config
// directory (a local path means nothing on the server and its credentials are
// never copied) and an --extra-arg token that would fail the server's own
// validation.
func remoteAddArgs(o RemoteAddOptions) ([]string, error) {
	if o.StartQuery != "" {
		if o.ResumeSessionID != "" || (o.ClaudeOptions != nil && o.ClaudeOptions.SessionMode != "" && o.ClaudeOptions.SessionMode != "new") {
			return nil, fmt.Errorf("startup query requires a new session, not resume or continue")
		}
		for _, arg := range o.ExtraArgs {
			name, _, _ := strings.Cut(arg, "=")
			switch name {
			case "--resume", "-r", "--continue", "-c":
				return nil, fmt.Errorf("startup query cannot be combined with resume or continue extra arguments")
			}
		}
	}

	args := []string{"add", "--json"}
	if o.StartQuery != "" {
		args = []string{"launch", "--json", "--no-wait", "--startup-query", o.StartQuery}
		if o.ParentID == "" {
			args = append(args, "--no-parent")
		}
	}
	if t := strings.TrimSpace(o.Title); t != "" {
		args = append(args, "-t", t)
	} else if o.StartQuery == "" {
		args = append(args, "--quick")
	}
	if g := strings.TrimSpace(o.Group); g != "" {
		args = append(args, "-g", g)
	}
	if c := strings.TrimSpace(o.Tool); c != "" {
		args = append(args, "-c", c)
	}
	if o.Sandbox {
		args = append(args, "-sandbox")
	}
	if a := strings.TrimSpace(o.Account); a != "" {
		if strings.ContainsAny(a, `/\`) || strings.HasPrefix(a, "~") || strings.HasPrefix(a, ".") {
			return nil, fmt.Errorf("account %q looks like a config directory; pass a named account slot that exists in the remote's config.toml (local config directories and credentials are never copied to a remote)", a)
		}
		args = append(args, "--account", a)
	}
	if m := strings.TrimSpace(o.Model); m != "" {
		args = append(args, "--model", m)
	}
	for _, mcp := range o.MCPs {
		if name := strings.TrimSpace(mcp); name != "" {
			args = append(args, "--mcp", name)
		}
	}
	if id := strings.TrimSpace(o.ResumeSessionID); id != "" {
		args = append(args, "--resume-session", id)
	}
	for _, token := range o.ExtraArgs {
		if token == "" {
			continue
		}
		if err := ValidateClaudeExtraArgToken(token); err != nil {
			return nil, err
		}
		args = append(args, "--extra-arg", token)
	}
	if o.YoloOverride != nil {
		args = append(args, fmt.Sprintf("--yolo=%t", *o.YoloOverride))
	} else if o.Yolo {
		args = append(args, "--yolo")
	}
	switch o.KimiPermissionMode {
	case KimiPermissionAlwaysAsk:
		args = append(args, "--yolo=false")
	case KimiPermissionAskWhenNeeded:
		args = append(args, "--yolo")
	case KimiPermissionNeverAsk:
		args = append(args, "--auto")
	}
	if flags := o.ClaudeOptions; flags != nil {
		args = append(args, fmt.Sprintf("--skip-permissions=%t", flags.SkipPermissions), fmt.Sprintf("--auto-mode=%t", flags.AutoMode), fmt.Sprintf("--chrome=%t", flags.UseChrome), fmt.Sprintf("--teammate-mode=%t", flags.UseTeammateMode))
		if flags.SessionMode == "continue" {
			args = append(args, "--continue")
		}
		if flags.SessionMode == "resume" && flags.ResumeSessionID == "" {
			args = append(args, "--extra-arg", "--resume")
		}
		if flags.Effort != "" {
			args = append(args, "--effort", flags.Effort)
		}
	}

	if b := strings.TrimSpace(o.WorktreeBranch); b != "" {
		args = append(args, "-w", b)
	}
	if o.ReasoningEffort != "" {
		args = append(args, "--effort", o.ReasoningEffort)
	}
	if o.ParentID != "" {
		args = append(args, "--parent", o.ParentID)
	}
	for _, path := range o.AdditionalPaths {
		if strings.TrimSpace(path) == "" {
			return nil, fmt.Errorf("additional remote path must not be blank")
		}
		args = append(args, "--additional-path", path)
	}
	if o.CreateDir {
		args = append(args, "--create-dir")
	}
	if p := strings.TrimSpace(o.Path); p != "" && p != "." {
		if strings.HasPrefix(p, "-") {
			args = append(args, "--")
		}
		args = append(args, p)
	}
	return args, nil
}

// CreateSessionWithOptions creates and starts a new session on the remote with
// the new-session dialog's choices (#1353), returning its ID. Zero values fall
// back to remote defaults (see remoteAddArgs).
func (r *SSHRunner) CreateSessionWithOptions(ctx context.Context, opts RemoteAddOptions) (string, error) {
	addArgs, err := remoteAddArgs(opts)
	if err != nil {
		return "", err
	}
	catalog, err := r.FetchCreationCatalog(ctx)
	if err != nil {
		return "", err
	}
	if err := catalog.ValidateArgs(addArgs); err != nil {
		return "", err
	}
	// Step 1: Create the session
	output, err := r.Run(ctx, addArgs...)
	if err != nil {
		return "", fmt.Errorf("failed to create remote session: %w", err)
	}

	var result struct {
		ID     string `json:"id"`
		Title  string `json:"title"`
		Status string `json:"status"`
		Group  string `json:"group"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		return "", fmt.Errorf("failed to parse remote add output: %w", err)
	}
	if result.ID == "" {
		return "", fmt.Errorf("remote add returned empty session ID")
	}
	if err := checkRemoteID("session id", result.ID); err != nil {
		return "", fmt.Errorf("remote add: %w", err)
	}
	// The title and group come back in the queued notice and the queued
	// row, so they are cleaned like any other remote text (remote_safe.go).
	result.Title = termtext.CleanField(result.Title)
	result.Group = termtext.CleanField(result.Group)

	if addArgs[0] == "launch" {
		if result.Status == string(StatusQueued) {
			return "", &RemoteSessionQueuedError{ID: result.ID, Title: result.Title, Group: result.Group}
		}
		return result.ID, nil
	}
	// Step 2: Start the session so it has a tmux process to attach to.
	// Use ID to avoid ambiguity when titles are duplicated.
	startCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	// The TUI attaches the moment this returns, so ask the remote not to
	// wait for the tool's session id (about 3s for claude). A remote whose
	// agent-deck predates --no-wait rejects the flag; fall back to the plain
	// start so an older remote keeps working.
	startOutput, err := r.run(startCtx, remoteStartArgs(result.ID, true)...)
	if err != nil && isUnknownFlagError(err) {
		startOutput, err = r.run(startCtx, remoteStartArgs(result.ID, false)...)
	}
	if err != nil {
		// A remote that verified the spawn (#2099) and found the pane gone
		// has already persisted the session as an error with its
		// spawn_failure record, exactly what `remote <r> add` followed by
		// `session start` leaves behind. Keep it and tell the caller what
		// the remote said, so the row is drawn with the error light and
		// the explainer instead of flashing and vanishing (g14 parity walk).
		if spawnFailed := parseRemoteStartSpawnFailure(startOutput, result.ID, result.Title); spawnFailed != nil {
			return "", spawnFailed
		}
		// Any other shape (an older remote, a failure before the spawn was
		// attempted) says nothing about what the remote kept. Compensate as
		// before: the remote DB has the row but no tmux process, so delete
		// it best-effort with a fresh context (an upstream cancellation must
		// not skip the cleanup) and surface the original start failure.
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		_ = r.DeleteSession(cleanupCtx, result.ID)
		return "", fmt.Errorf("failed to start remote session: %w", err)
	}
	var startResult struct {
		Status string `json:"status"`
		Group  string `json:"group"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(startOutput), &startResult); err == nil && startResult.Status == string(StatusQueued) {
		group := termtext.CleanField(startResult.Group)
		if group == "" {
			group = result.Group
		}
		return "", &RemoteSessionQueuedError{ID: result.ID, Title: result.Title, Group: group}
	}

	return result.ID, nil
}

// remoteStartArgs builds the remote `session start` invocation the create
// path runs right before attaching. noWait asks the remote to return as soon
// as the process is spawned (see `session start --no-wait`).
func remoteStartArgs(sessionID string, noWait bool) []string {
	args := []string{"session", "start", "--json"}
	if noWait {
		args = append(args, "--no-wait")
	}
	return append(args, sessionID)
}

// isUnknownFlagError reports whether a remote command failed because its
// agent-deck does not know a flag this build sends (Go's flag package prints
// "flag provided but not defined: -name").
func isUnknownFlagError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "flag provided but not defined")
}

// RemoteSessionSpawnFailedError reports that `add` succeeded and `session
// start` ran, but the remote found the new session's process gone at once
// and recorded why (#2099's `reason` + `spawn_failure` JSON). The session
// exists on the remote as an error record with that explainer; it was
// deliberately NOT deleted, so it can be inspected, retried or removed like
// one created from the CLI.
type RemoteSessionSpawnFailedError struct {
	ID     string
	Title  string
	Reason string
	// Record is the remote's spawn_failure block, nil when the remote sent
	// only a reason.
	Record *SpawnFailureRecord
	// Message is the remote's own error line.
	Message string
}

func (e *RemoteSessionSpawnFailedError) Error() string {
	detail := e.Message
	if detail == "" {
		detail = e.Reason
	}
	return fmt.Sprintf("remote session %q was created but did not start: %s", e.Title, detail)
}

// Preview is the explainer block the remote's own preview would show for
// the record: the same text `session show` prints there.
func (e *RemoteSessionSpawnFailedError) Preview() string {
	if e.Record != nil {
		return e.Record.FormatForDisplay()
	}
	return "⚠  session failed to start\n" + e.Reason + "\n"
}

// parseRemoteStartSpawnFailure recognises the #2099 failure shape in a
// failed `session start --json`'s stdout. It returns nil for anything else
// (an older remote's shape, plain text, nothing), which the caller treats
// as unknown.
func parseRemoteStartSpawnFailure(output []byte, id, title string) *RemoteSessionSpawnFailedError {
	var payload struct {
		Success      *bool               `json:"success"`
		Error        string              `json:"error"`
		ID           string              `json:"id"`
		Title        string              `json:"title"`
		Reason       string              `json:"reason"`
		SpawnFailure *SpawnFailureRecord `json:"spawn_failure"`
	}
	trimmed := bytes.TrimSpace(output)
	if len(trimmed) == 0 || json.Unmarshal(trimmed, &payload) != nil {
		return nil
	}
	if payload.Success == nil || *payload.Success || payload.Reason == "" {
		return nil
	}
	// The remote names the session it kept; a mismatch means the answer is
	// about something else and nothing can be assumed about this one.
	if payload.ID != "" && payload.ID != id {
		return nil
	}
	if payload.Title != "" {
		title = termtext.CleanField(payload.Title)
	}
	if payload.SpawnFailure != nil {
		payload.SpawnFailure.InstanceID = id
		payload.SpawnFailure.CleanRemoteText()
	}
	return &RemoteSessionSpawnFailedError{ID: id, Title: title, Reason: termtext.CleanText(payload.Reason), Message: termtext.CleanText(payload.Error), Record: payload.SpawnFailure}
}

// RemoteSessionQueuedError reports that `add` succeeded but `session start`
// queued the session because its group is at max_concurrent. The session
// exists on the remote; it is not attachable yet.
type RemoteSessionQueuedError struct {
	ID    string
	Title string
	Group string
}

func (e *RemoteSessionQueuedError) Error() string {
	return fmt.Sprintf("remote session %q was queued and is not ready to attach", e.Title)
}

// DeleteSession removes a session on the remote host. Callers have already
// confirmed the delete, so it passes --force: `remove` refuses a running
// session without it. A remote whose agent-deck predates the flag (where
// `remove` never refused) gets the plain form.
func (r *SSHRunner) DeleteSession(ctx context.Context, sessionID string) error {
	_, err := r.Run(ctx, "remove", sessionID, "--force")
	if err != nil && isUnknownFlagError(err) {
		_, err = r.Run(ctx, "remove", sessionID)
	}
	return err
}

// RemoveSession drops a session from the remote's registry only, through the
// remote's own `session remove`. That command applies the same stopped/error
// gate locally, so a live session is refused by the remote rather than
// silently killed: the caller sees the refusal and can steer the user to 'd'.
func (r *SSHRunner) RemoveSession(ctx context.Context, sessionID string) error {
	_, err := r.Run(ctx, "session", "remove", sessionID)
	return err
}

// StartSession starts a stopped session on the remote host.
func (r *SSHRunner) StartSession(ctx context.Context, sessionID string) error {
	_, err := r.Run(ctx, "session", "start", sessionID)
	return err
}

// StopSession stops a session process on the remote host without removing metadata.
func (r *SSHRunner) StopSession(ctx context.Context, sessionID string) error {
	_, err := r.Run(ctx, "session", "stop", sessionID)
	return err
}

// RestartSession restarts a session on the remote host.
func (r *SSHRunner) RestartSession(ctx context.Context, sessionID string) error {
	_, err := r.Run(ctx, "session", "restart", sessionID)
	return err
}

// RestartStoppedSession asks the remote to verify the pane is stopped before
// restarting, since the dashboard's last observed status can be stale.
func (r *SSHRunner) RestartStoppedSession(ctx context.Context, sessionID string, fresh bool) error {
	args := []string{"session", "restart", "--json", "--if-stopped"}
	if fresh {
		args = append(args, "--fresh")
	}
	// "--" keeps an id that looks like a flag from being parsed as one.
	output, err := r.Run(ctx, append(args, "--", sessionID)...)
	if isUnknownFlagError(err) && !fresh {
		// Older decks could resume from the embedded dashboard with plain
		// restart. Re-read the status there before falling back to that path.
		status, showErr := r.Run(ctx, "session", "show", "--json", "--", sessionID)
		if showErr != nil {
			return showErr
		}
		var row RemoteSessionInfo
		if err := json.Unmarshal(status, &row); err != nil {
			return fmt.Errorf("reading remote session status: %w", err)
		}
		if row.Status != string(StatusStopped) {
			return fmt.Errorf("session %q is no longer stopped", sessionID)
		}
		output, err = r.Run(ctx, "session", "restart", "--json", "--", sessionID)
	}
	if err != nil {
		if isUnknownFlagError(err) {
			return fmt.Errorf("update agent-deck on %s to restart a stopped session from this dashboard: %w", r.name, err)
		}
		return err
	}
	var result struct {
		Success bool   `json:"success"`
		Skipped bool   `json:"skipped"`
		Reason  string `json:"reason"`
	}
	if err := json.Unmarshal(output, &result); err != nil {
		return fmt.Errorf("reading remote restart result: %w", err)
	}
	if result.Skipped {
		return fmt.Errorf("remote skipped restart: %s", result.Reason)
	}
	if !result.Success {
		return fmt.Errorf("remote did not confirm restart")
	}
	return nil
}

// ArchiveSession stops a session on the remote host and marks it archived
// there (the remote's own `session archive`), so the remote's archived list
// is the one source of truth and the next `list --json` reports it archived.
func (r *SSHRunner) ArchiveSession(ctx context.Context, sessionID string) error {
	_, err := r.Run(ctx, "session", "archive", sessionID)
	return err
}

// UnarchiveSession clears the archive flag on the remote host without
// restarting the session (the remote's own `session unarchive`).
func (r *SSHRunner) UnarchiveSession(ctx context.Context, sessionID string) error {
	_, err := r.Run(ctx, "session", "unarchive", sessionID)
	return err
}

// ForkSession forks a session on the remote host through the remote's own
// `session fork` and returns the new session's ID. Title and group are left
// to the server (parent title with a "-fork" suffix, parent's group), so the
// result matches what `agent-deck remote <name> session fork <id>` produces;
// the server also decides whether the tool is forkable and starts the fork.
func (r *SSHRunner) ForkSession(ctx context.Context, sessionID string) (string, error) {
	output, err := r.Run(ctx, "session", "fork", "--json", sessionID)
	if err != nil {
		return "", err
	}
	var result struct {
		NewID string `json:"new_id"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(output), &result); err != nil {
		return "", fmt.Errorf("failed to parse remote fork output: %w", err)
	}
	if result.NewID == "" {
		return "", fmt.Errorf("remote fork returned empty session ID")
	}
	if err := checkRemoteID("session id", result.NewID); err != nil {
		return "", fmt.Errorf("remote fork: %w", err)
	}
	return result.NewID, nil
}

// RemoteSessionInfo represents a session from a remote agent-deck instance.
type RemoteSessionInfo struct {
	ClaudeSessionID string `json:"claude_session_id,omitempty"`
	CodexSessionID  string `json:"codex_session_id,omitempty"`
	TranscriptPath  string `json:"transcript_path,omitempty"`
	ID              string `json:"id"`
	Title           string `json:"title"`
	Path            string `json:"path"`
	Group           string `json:"group"`
	Tool            string `json:"tool"`
	Command         string `json:"command,omitempty"`
	Status          string `json:"status"`
	CreatedAt       string `json:"created_at"`

	// Account is the stored account slot on the remote ("" = default). It
	// names the remote's own [profiles.<name>] slot; the Edit Session dialog
	// shows it as the current slot and the switch confirmation as "from".
	Account string `json:"account"`

	// Substate and Archived are what the local row needs to pick the same
	// status glyph a local session would get: the ⚡/🔒 substate refinements
	// and the archived override (an archived session keeps a live Status, so
	// without this flag it renders as still running). `list --json` on the
	// remote has always emitted both; they were simply dropped here. A remote
	// too old to send them omits the keys, which unmarshal to ""/false and
	// degrade to the coarse-status glyph.
	Substate string `json:"substate"`
	ExitCode *int   `json:"exit_code,omitempty"`
	Archived bool   `json:"archived"`
	// SubstateDetail is the free text `list --json` emits beside Substate
	// (the codex usage-limit retry time), so a remote codex session's retry
	// time reaches the controller. Omitted by older remotes → "".
	SubstateDetail string `json:"substate_detail,omitempty"`

	// LastActivityAt is the remote session's Instance.DisplayLastActivityTime(),
	// RFC3339Nano-formatted (fractional seconds kept: TimeFilterMode's 3/7/30-day
	// cutoffs are exact instants, and truncating to whole seconds could flip a
	// session sitting right on one), so the local recency filter
	// (session.TimeFilterMode) can apply to remote rows the same way it
	// applies to local ones. Same degradation story as Substate/Archived
	// above: a remote too old to send it omits the key, which unmarshals to
	// "" — see LastActivity below.
	LastActivityAt string `json:"last_activity_at,omitempty"`

	// LastAccessedAt is the remote's `list --json` last_accessed_at: when the
	// user last attached there (its Instance.LastAccessedAt). "actionable"
	// ordering compares attach time, not activity (attaching to look at a
	// quiet session is a peek, not activity), so a remote row needs this to
	// agree with its local twin. "" when never attached, or on a remote build
	// older than this field - callers treat it as unknown.
	LastAccessedAt string `json:"last_accessed_at,omitempty"`

	// WaitingSince is the remote's `list --json` waiting_since: when a
	// waiting session's status changed to waiting (its state.db stamp).
	// "" when not waiting, not recorded, or the remote is too old to send it.
	WaitingSince string `json:"waiting_since,omitempty"`

	// Viewers are the terminals attached to the session on the remote (its
	// `list --json` viewers field): the "who else is viewing" indicator for
	// a remote row. nil means the remote did not say (an agent-deck older
	// than 1.16.11, or tmux could not be asked there); an empty list means
	// nobody. See ViewerList.
	Viewers *[]tmux.Viewer `json:"viewers,omitempty"`

	// ParentSessionID is the remote session's parent (its conductor), as
	// `list --json` on the remote reports it, so the controller can nest a
	// conductor's children under it the way the remote's own TUI does
	// (#2450). It is an ID on the remote, never a local one. A top-level
	// session, or a remote too old to send the key, decodes to "" and the
	// row renders flat.
	ParentSessionID string `json:"parent_session_id,omitempty"`

	// ConductorName is the remote's `list --json` conductor_name: set for a
	// conductor session (from its conductor flag, so it survives a rename).
	// "" for other sessions and from a remote too old to send it.
	ConductorName string `json:"conductor_name,omitempty"`

	// Favorite is the remote session's favourite flag, as `list --json` on
	// the remote reports it, so a remote favourite reaches the controller
	// (and `remote sessions --json`) without a second `remote <name> list
	// --json` call. The remote's `list --json` emits the key only when the
	// session is a favourite, and a remote too old to send it omits it too:
	// both decode to nil and are forwarded without the key, so consumers
	// read a missing key as "not a favourite".
	Favorite *bool `json:"favorite,omitempty"`

	// ForkedFrom is the remote's `list --json` forked_from (#3639): the ID,
	// on the remote, of the session this one was forked from, so a fleet row
	// shows the same fork cue a local fork does. Optional, so never a reason
	// to drop the row or the reply: a value of the wrong JSON type decodes
	// to "" (LenientString), and a malformed ID is set to ""
	// (RemoteSessionInfo.Clean). "" for a session that is not a fork and
	// from a remote too old to send the key.
	ForkedFrom LenientString `json:"forked_from,omitempty"`

	// Supersedes is the remote's `list --json` supersedes: the ID, on the
	// remote, of the archived session this one replaced in a cross-harness
	// switch. The remote's listings hide that archived source, so a fork
	// of it finds its origin through the replacement's Supersedes, as a
	// local fork follows SupersededBy (#3639). Validated like ForkedFrom;
	// "" when absent or from a remote too old to send it.
	Supersedes LenientString `json:"supersedes,omitempty"`

	// SupersededBy is the remote's `list --json` superseded_by: the ID of
	// the session that replaced this one in a cross-harness switch. Only an
	// origin lookup (SSHRunner.LookupSessions) sees such rows, and follows
	// it forward to the live replacement (#3639). Validated like ForkedFrom.
	SupersededBy LenientString `json:"superseded_by,omitempty"`

	// Set locally, not from JSON
	RemoteName string `json:"-"`
}

// DisplayTool preserves the remote OpenCode launcher label. Older remotes that
// omit command retain their canonical tool label; Tool remains the dispatch key.
func (r RemoteSessionInfo) DisplayTool() string {
	if r.Tool == "opencode" && openCodeExecutableBase(r.Command) == "opencode2" {
		return "opencode2"
	}
	return r.Tool
}

// ViewerList returns the remote session's viewers and whether the remote
// reported them at all.
func (r RemoteSessionInfo) ViewerList() (viewers []tmux.Viewer, known bool) {
	if r.Viewers == nil {
		return nil, false
	}
	return *r.Viewers, true
}

// LastActivity parses LastActivityAt. ok is false when the field is empty or
// unparseable — a remote agent-deck build too old to send it, or a malformed
// value — and callers should treat that as "unknown" (matches any recency
// filter) rather than "very old", so an old remote's sessions don't just
// vanish under a time filter.
func (r RemoteSessionInfo) LastActivity() (t time.Time, ok bool) {
	if r.LastActivityAt == "" {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339Nano, r.LastActivityAt)
	if err != nil {
		return time.Time{}, false
	}
	return parsed, true
}

// LastAccess parses LastAccessedAt. ok is false when the field is empty or
// unparseable (a remote too old to send it, or a malformed value), which
// callers must treat as "unknown" rather than as a very old attach.
func (r RemoteSessionInfo) LastAccess() (t time.Time, ok bool) {
	if r.LastAccessedAt == "" {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339Nano, r.LastAccessedAt)
	if err != nil || parsed.IsZero() {
		return time.Time{}, false
	}
	return parsed, true
}

// RemoteLatency is a live round-trip-time sample for a configured remote.
// Tracked per remote host (not per session) — multiple sessions on the same
// host share the same connection, so latency is a host-level metric. See
// issue #1103.
type RemoteLatency struct {
	// MS is the round-trip time in milliseconds. Meaningful only when
	// Offline is false.
	MS int
	// Offline is true when the most recent measurement attempt failed
	// (network error, SSH dead, remote agent-deck binary missing, etc).
	Offline bool
	// MeasuredAt is when the sample was taken; zero value means never measured.
	MeasuredAt time.Time
}

// MeasureLatency measures the transport round trip to the remote host and
// returns the elapsed duration on success.
//
// It times the shell builtin `true` over the same ssh options (and the same
// ControlMaster socket) every other command uses, so the number is the
// network round trip plus ssh channel setup and nothing else. It used to run
// `agent-deck --version`, which also paid for the remote process to start:
// the header showed ~110 ms on a 97 ms link, and ~215 ms before the
// persistent channel (#2177) existed. Users read the header figure as "how
// far away is this host", and only the transport answers that (#1103).
func (r *SSHRunner) MeasureLatency(ctx context.Context) (time.Duration, error) {
	timeoutCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	start := time.Now()
	if _, err := r.remoteExec(timeoutCtx, latencyProbeCommand, nil); err != nil {
		return 0, err
	}
	return time.Since(start), nil
}

// latencyProbeCommand is the remote command MeasureLatency times: a shell
// builtin, so no process is forked on the remote and the timing is pure
// transport.
const latencyProbeCommand = "true"

// remoteAgentDeniedVerbs are the verbs the remote agent (#2174) never runs
// through the persistent channel: they need a terminal, or must not be
// reachable from a remote TUI at all. The agent refuses them with code 2,
// so the client sends them over a plain exec instead (#2472: the update
// timer read and heal are `update` verbs).
var remoteAgentDeniedVerbs = map[string]bool{
	"remote-agent": true, "web": true, "uninstall": true, "update": true,
}

// RemoteAgentDeniesVerb reports whether the remote agent refuses verb over
// the persistent channel. The agent and the client share this one list.
func RemoteAgentDeniesVerb(verb string) bool {
	return remoteAgentDeniedVerbs[verb]
}

// remoteChannelArgsSafe reports whether args may go over the persistent
// channel. A verb the agent refuses goes over exec from the start: the
// refusal is not a transport failure, so run would otherwise return it
// without trying exec. The agent also rejects line breaks; such arguments
// go over one-shot SSH so multiline startup queries are delivered once
// without a failed mutation or an unsafe retry.
func remoteChannelArgsSafe(args []string) bool {
	if len(args) > 0 && RemoteAgentDeniesVerb(args[0]) {
		return false
	}
	for _, arg := range args {
		if strings.ContainsAny(arg, "\n\r") {
			return false
		}
	}
	return true
}
