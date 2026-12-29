package tmux

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// keySenderHandshakeTimeout bounds the wait for tmux's first control-mode
	// response block (%begin … %end) after `attach-session`. Matches the
	// control-pipe handshake budget; a slow server is not a failure, so a
	// timeout falls through to "assume attached" rather than erroring.
	keySenderHandshakeTimeout = 4 * time.Second
	// keySenderEOFExitGrace is how long Close waits for the child to exit on
	// its own after stdin EOF before escalating to a process-group kill.
	keySenderEOFExitGrace = 200 * time.Millisecond
)

// KeySender pushes keystrokes to a tmux pane over a persistent connection,
// amortizing the per-call fork+exec cost of `tmux send-keys` (#1102, follow-up
// to #1096). #1096 added 15ms rune batching, but at realistic typing speeds
// (>15ms between keys) every keystroke still triggers its own fork+exec — on
// macOS each one costs 10-50ms, so the user feels per-keystroke lag despite
// the batch window. KeySender opens one `tmux -C -u attach-session` subprocess at
// the start of an insert-mode session and streams send-keys commands over
// stdin for the lifetime of that mode, dropping per-call dispatch to a stdin
// write (<1ms regardless of platform).
type KeySender interface {
	// SendKeys forwards `text` as literal keystrokes (tmux send-keys -l).
	SendKeys(text string) error
	// SendNamedKey forwards a tmux named key (e.g. "Up", "BSpace", "C-c").
	SendNamedKey(key string) error
	// SendEnter forwards a single Enter keystroke.
	SendEnter() error
	// Close releases the underlying subprocess. Subsequent Send calls fail.
	Close() error
}

// localKeySender is the in-process KeySender backed by a long-running
// `tmux -L <socket> -C -u attach-session -t <target>` subprocess. Each Send
// writes one command line to its stdin; tmux executes commands in-server
// without spawning new clients.
// It is deliberately headless: its stdin/stdout are pipes and it never opens
// /dev/tty, so detached callers without a controlling terminal (#1114) work.
type localKeySender struct {
	target string
	cmd    *exec.Cmd
	// pgid is the process group cmd was given at spawn, captured while it was
	// certainly unreaped. See ownProcessGroupID and reapWithEOFGrace.
	pgid  int
	stdin io.WriteCloser

	waitOnce sync.Once

	mu     sync.Mutex
	closed bool

	closeOnce sync.Once
	gone      chan struct{} // closed once the client has exited and been reaped
}

// OpenKeySender starts a persistent tmux control-mode client on `socket`
// (empty = the user's default tmux server) and returns a KeySender bound to
// `target` (the tmux session insert mode is typing into).
//
// The client attaches EXPLICITLY to `target`:
//
//	tmux [-L <socket>] -C -u attach-session -t <target>
//
// The explicit `attach-session` is load-bearing twice over, and both reasons
// are incident findings — do not "simplify" it back to a bare `tmux -C`:
//
//  1. No implicit session. A bare `tmux -C` carries no command, so tmux
//     falls back to `new-session`: every call minted a fresh session with a
//     live shell pane that Close() never killed (each holding a pty). ~26 of
//     those orphans helped exhaust the macOS pty pool on 2026-07-18, after
//     which no process on the machine could attach to anything.
//
//  2. Honest argv. On macOS a process keeps the argv it was exec'd with, so
//     a DEFAULT-socket server auto-started by a bare client is itself named
//     exactly "tmux -C" — indistinguishable from the leaked clients. On
//     2026-07-26 the hourly reaper matched `pgrep -fx "tmux -C"`, hit the
//     main server, and killed all ~65 live sessions at once. Nothing this
//     package spawns may ever carry that argv again; scripts/reap-stale-tmux.sh
//     now identifies servers by socket path for the same reason.
//
// Attaching does not resize the target: control-mode clients impose no size
// unless they ask for one (`refresh-client -C`), which this one never does.
// It does take the window's latest slot, which is handed back to a person
// once the attach settles (HandLatestToViewer).
//
// Returns a started KeySender on success. On any setup failure — including a
// target that no longer exists — the subprocess is cleaned up and an error is
// returned, so callers fall back to per-call fork+exec (the legacy path via
// Session.SendKeys).
func OpenKeySender(socket, target string) (KeySender, error) {
	if strings.TrimSpace(target) == "" {
		return nil, fmt.Errorf("keysender: target required")
	}
	// Go through the sanctioned tmuxExec factory — it's the one place in
	// the codebase that knows how to assemble a tmux argv with the `-L
	// <socket>` selector, and the lint test in tmux_exec_lint_test.go
	// enforces this. Plain `exec.Command("tmux", ...)` would silently
	// defeat socket isolation when the user has opted in (#687).
	cmd := tmuxExec(socket, "-u", "-C", "attach-session", "-t", target)
	// Own process group so Close can take down the whole subtree, matching
	// ControlPipe. Without it a wedged child's descendants outlive Close.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("keysender: stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("keysender: stdout pipe: %w", err)
	}
	k := &localKeySender{target: target, cmd: cmd, stdin: stdin, gone: make(chan struct{})}
	if err := startControlClient(func() (controlClient, error) {
		if err := commandStart(cmd); err != nil {
			return nil, err
		}
		k.pgid = ownProcessGroupID(cmd)
		return k, nil
	}); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("keysender: start tmux -C -u attach-session: %w", err)
	}

	// Drain stdout so the OS pipe buffer never fills and blocks Send writes,
	// and settle the attach handshake on the way past. tmux answers the
	// attach with one %begin…%end block on success, or %begin…%error…%exit
	// when the target is gone.
	handshake := make(chan error, 1)
	go k.drain(stdout, handshake)

	select {
	case err := <-handshake:
		if err != nil {
			_ = k.Close()
			return nil, err
		}
	case <-time.After(keySenderHandshakeTimeout):
		// A slow server is not a failed attach. Proceed; a genuinely dead
		// client surfaces as a write error on the first Send, which is the
		// same signal callers already fall back on.
	}
	go func() {
		time.Sleep(latestSettle)
		HandLatestToViewer(socket, target)
	}()
	return k, nil
}

// drain consumes the control-mode stream for the client's lifetime and
// reports the outcome of the initial attach on `handshake` exactly once.
func (k *localKeySender) drain(stdout io.ReadCloser, handshake chan<- error) {
	// Reap before anyone can observe EOF so the child never lingers as a
	// zombie when the server drops the client on its own (#677).
	defer func() {
		k.reap()
		forgetControlClient(k)
		close(k.gone)
	}()

	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)

	settled := false
	settle := func(err error) {
		if !settled {
			settled = true
			handshake <- err
		}
	}
	// tmux puts the human-readable reason on the line before %error.
	lastDetail := ""

	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "%end"):
			settle(nil)
		case strings.HasPrefix(line, "%error"):
			settle(fmt.Errorf("keysender: attach %q: %s", k.target, lastDetail))
		case strings.HasPrefix(line, "%exit"):
			settle(fmt.Errorf("keysender: attach %q: tmux exited during attach", k.target))
		case !strings.HasPrefix(line, "%"):
			lastDetail = line
		}
	}
	settle(fmt.Errorf("keysender: attach %q: tmux exited before handshake", k.target))
}

// reap harvests the child's exit status exactly once, from whichever of
// drain / Close gets there first.
func (k *localKeySender) reap() {
	k.waitOnce.Do(func() { _ = k.cmd.Wait() })
}

func (k *localKeySender) SendKeys(text string) error {
	if text == "" {
		return nil
	}
	return k.writeCmd("send-keys -l -t", k.target, "--", text)
}

func (k *localKeySender) SendNamedKey(key string) error {
	if strings.TrimSpace(key) == "" {
		return fmt.Errorf("keysender: empty named key")
	}
	return k.writeCmd("send-keys -t", k.target, "--", key)
}

func (k *localKeySender) SendEnter() error {
	return k.writeCmd("send-keys -t", k.target, "Enter")
}

// writeCmd writes one control-mode command: the fixed command words in
// `verb`, then each of `args` quoted with tmuxQuote. Every argument goes
// through tmuxQuote, so no caller can hand-assemble a line around raw text.
// The assembled line is checked once more before it is written: tmux ends a
// control-mode command at the first LF, so a line holding one would let the
// rest run as a second command.
func (k *localKeySender) writeCmd(verb string, args ...string) error {
	line := verb
	for _, a := range args {
		if strings.IndexByte(a, 0) >= 0 {
			return errKeySenderNUL
		}
		line += " " + tmuxQuote(a)
	}
	if strings.ContainsAny(line, "\n\r") {
		return fmt.Errorf("keysender: refusing a command line with a line break")
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.closed {
		return fmt.Errorf("keysender: closed")
	}
	if _, err := io.WriteString(k.stdin, line+"\n"); err != nil {
		return fmt.Errorf("keysender: write %q: %w", line, err)
	}
	return nil
}

func (k *localKeySender) Close() error {
	k.closeOnce.Do(k.close)
	return nil
}

func (k *localKeySender) closeControl() { _ = k.Close() }

func (k *localKeySender) close() {
	if k.cmd == nil || k.cmd.Process == nil {
		k.markClosed()
		return
	}
	// Leave by command while stdin is still open (detachControlClient, #3783).
	if detachControlClient(k.cmd.Process.Pid, k.stdin, closingLock{k}, k.gone) {
		_ = k.stdin.Close()
		return
	}
	// Stage 1: stdin EOF makes the control client detach and exit cleanly.
	_ = k.stdin.Close()
	// Stage 2: reap it, escalating to a process-group kill if EOF alone
	// doesn't land (rare; observed once on a hung tmux 3.4 socket during the
	// v1.5.x cascade incident). Killing the GROUP — not just the pid — is
	// what guarantees Close tears down everything Open spawned.
	_ = reapWithEOFGrace(k.reap, k.cmd.Process, k.pgid, keySenderEOFExitGrace, controlClientKillGrace)
}

func (k *localKeySender) markClosed() {
	k.mu.Lock()
	k.closed = true
	k.mu.Unlock()
}

// closingLock takes the sender's write lock for the last write: no key is
// written once it is held.
type closingLock struct{ k *localKeySender }

func (l closingLock) Lock() {
	l.k.mu.Lock()
	l.k.closed = true
}
func (l closingLock) Unlock() { l.k.mu.Unlock() }

// errKeySenderNUL is returned for text holding a NUL byte. tmux arguments
// are C strings, so a NUL cannot be typed; the per-call send-keys path
// refuses it too (exec rejects NUL in argv).
var errKeySenderNUL = errors.New("keysender: text contains a NUL byte")

// tmuxQuote makes s one argument for tmux's command parser. It single-quotes
// s, where every byte is literal, with these exceptions, each written as a
// double-quoted piece between single-quoted runs:
//
//   - A single quote is written as "'". Closing the quote and writing a
//     backslash-escaped quote would rely on a backslash escape outside
//     quotes, which tmux 2.x does not have: there it shifts the quoting and
//     lets the rest of the text be parsed.
//   - A control byte (C0 or DEL) is written as an escape. A raw LF would end
//     the control-mode command line, and the rest of the text would run as
//     a tmux command. LF, CR, TAB and ESC use \n, \r, \t and \e (tmux 2.x
//     and 3.x); the rest use octal ("\001"), which tmux reads from 3.0a on
//     (older tmux types the digits instead).
//   - Byte 0xFF is written as "\377": tmux 3.x reads the line through a
//     signed char, where 0xFF equals EOF and would end the argument early.
//
// tmux joins the adjacent quoted pieces into one argument, so the pane gets
// the original bytes: a multi-line paste types every line. The result never
// holds a raw control byte or 0xFF. Callers reject NUL before quoting
// (errKeySenderNUL); tmuxQuote drops one if it gets here.
func tmuxQuote(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('\'')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'':
			b.WriteString(`'"'"'`)
		case c == 0:
			// Unrepresentable in a tmux argument; see errKeySenderNUL.
		case c < 0x20 || c == 0x7f || c == 0xff:
			b.WriteString(`'"`)
			switch c {
			case '\n':
				b.WriteString(`\n`)
			case '\r':
				b.WriteString(`\r`)
			case '\t':
				b.WriteString(`\t`)
			case 0x1b:
				b.WriteString(`\e`)
			default:
				fmt.Fprintf(&b, `\%03o`, c)
			}
			b.WriteString(`"'`)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('\'')
	return b.String()
}
