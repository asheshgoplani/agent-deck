package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/creack/pty"
	"github.com/gorilla/websocket"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/asheshgoplani/agent-deck/internal/tmuxutf8"
)

var ErrTmuxSessionNotFound = errors.New("tmux session not found")

type wsConnWriter struct {
	conn *websocket.Conn
	mu   sync.Mutex
}

func newWSConnWriter(conn *websocket.Conn) *wsConnWriter {
	return &wsConnWriter{conn: conn}
}

func (w *wsConnWriter) WriteJSON(v any) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return w.conn.WriteJSON(v)
}

func (w *wsConnWriter) WriteBinary(data []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	return w.conn.WriteMessage(websocket.BinaryMessage, data)
}

type tmuxPTYBridge struct {
	tmuxSession    string
	tmuxSocketName string // tmux -L selector captured from Instance (issue #687)
	sessionID      string
	writer         *wsConnWriter

	cmd *exec.Cmd

	// ptmxMu guards ptmx against a concurrent Close/Resize race. Close
	// closes the PTY file and nils the pointer under the write lock;
	// Resize reads under the read lock so Setsize cannot hit a freshly
	// closed fd. Observed as an intermittent TestTmuxPTYBridgeResize
	// -race failure on CI (v1.7.4, v1.7.5 release workflows).
	ptmxMu sync.RWMutex
	ptmx   *os.File

	closeOnce         sync.Once
	sessionClosedSent atomic.Bool
	streamStarted     bool
	done              chan struct{}
}

// attachTmuxPTYBridge is the bridge constructor the websocket handler uses.
// Tests replace it to observe which tmux target a terminal attaches to.
var attachTmuxPTYBridge = newTmuxPTYBridge

// attachSizeIgnoringTmuxPTYBridge is the constructor for phone terminals
// (`?ignore-size=1`): the client attaches with `-f ignore-size`, so its small
// viewport never resizes the window other viewers of the session share.
var attachSizeIgnoringTmuxPTYBridge = func(tmuxSession, tmuxSocketName, sessionID string, writer *wsConnWriter) (*tmuxPTYBridge, error) {
	return newTmuxPTYBridgeWithSizePolicy(tmuxSession, tmuxSocketName, sessionID, writer, true)
}

// attachRemotePTYBridge is the bridge constructor the remote websocket
// handler uses. Tests replace it to observe the remote attach command without
// spawning a real ssh process.
var attachRemotePTYBridge = newRemotePTYBridge

// socketSupportsAttachIgnoreSize is tmux.SupportsAttachIgnoreSize. Tests
// replace it to stand in for a tmux older than 3.2.
var socketSupportsAttachIgnoreSize = tmux.SupportsAttachIgnoreSize

// bridgeAttachCommand is the bridge's attach command. A phone terminal adds
// `-f ignore-size` when the socket's tmux has it (3.2+). On an older or
// unknown tmux it attaches as before and sizes the window like any viewer,
// since that tmux rejects the flag and the attach would fail.
func bridgeAttachCommand(tmuxSession, tmuxSocketName string, ignoreSize bool) *exec.Cmd {
	cmd := tmuxAttachCommand(tmuxSession, tmuxSocketName)
	if ignoreSize && socketSupportsAttachIgnoreSize(tmuxSocketName) {
		cmd.Args = append(cmd.Args, "-f", "ignore-size")
	}
	return cmd
}

func newTmuxPTYBridge(tmuxSession, tmuxSocketName, sessionID string, writer *wsConnWriter) (*tmuxPTYBridge, error) {
	return newTmuxPTYBridgeWithSizePolicy(tmuxSession, tmuxSocketName, sessionID, writer, false)
}

func newTmuxPTYBridgeWithSizePolicy(tmuxSession, tmuxSocketName, sessionID string, writer *wsConnWriter, ignoreSize bool) (*tmuxPTYBridge, error) {
	if tmuxSession == "" {
		return nil, fmt.Errorf("tmux session name is required")
	}
	if writer == nil {
		return nil, fmt.Errorf("writer is required")
	}
	exists, err := tmuxSessionExists(tmuxSession, tmuxSocketName)
	if err != nil {
		return nil, fmt.Errorf("check tmux session %q: %w", tmuxSession, err)
	}
	if !exists {
		return nil, fmt.Errorf("%w: %s", ErrTmuxSessionNotFound, tmuxSession)
	}

	cmd := bridgeAttachCommand(tmuxSession, tmuxSocketName, ignoreSize)

	// The web client is one more viewer of a possibly shared session: size
	// the window to whoever is using it (internal/tmux sharedview.go), with
	// the user's [tmux.options] honoured as on every other attach path.
	tmux.ApplySharedViewSize(tmuxSocketName, tmuxSession, session.SharedViewOverrides())

	return startPTYBridge(cmd, tmuxSession, tmuxSocketName, sessionID, writer)
}

func newRemotePTYBridge(cmd *exec.Cmd, sessionID string, writer *wsConnWriter) (*tmuxPTYBridge, error) {
	if cmd == nil {
		return nil, fmt.Errorf("remote attach command is required")
	}
	if writer == nil {
		return nil, fmt.Errorf("writer is required")
	}
	cmd.Env = ensureTERM(cmd.Env)
	return startPTYBridge(cmd, "", "", sessionID, writer)
}

func startPTYBridge(cmd *exec.Cmd, tmuxSession, tmuxSocketName, sessionID string, writer *wsConnWriter) (*tmuxPTYBridge, error) {
	ptmx, err := pty.Start(cmd)
	if err != nil {
		return nil, fmt.Errorf("start tmux pty: %w", err)
	}

	b := &tmuxPTYBridge{
		tmuxSession:    tmuxSession,
		tmuxSocketName: tmuxSocketName,
		sessionID:      sessionID,
		writer:         writer,
		cmd:            cmd,
		ptmx:           ptmx,
		streamStarted:  true,
		done:           make(chan struct{}),
	}

	go b.streamOutput()
	return b, nil
}

// snapshotPtmx returns the current ptmx *os.File under RLock. It returns
// nil if the bridge has been Closed. Consumers (WriteInput, streamOutput)
// use this to read the field race-free with respect to Close()'s
// Lock-guarded `b.ptmx = nil` store. The returned *os.File itself is
// goroutine-safe with respect to Close (Go's runtime poller handles
// Close vs. blocked I/O), so callers need not hold the RLock during the
// I/O syscall. (V1.9 T5, race-review 2.1.)
func (b *tmuxPTYBridge) snapshotPtmx() *os.File {
	b.ptmxMu.RLock()
	defer b.ptmxMu.RUnlock()
	return b.ptmx
}

func (b *tmuxPTYBridge) streamOutput() {
	defer close(b.done)

	buf := make([]byte, 4096)
	for {
		ptmx := b.snapshotPtmx()
		if ptmx == nil {
			return
		}
		n, err := ptmx.Read(buf)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			if writeErr := b.writer.WriteBinary(chunk); writeErr != nil {
				b.shutdown()
				return
			}
		}

		if err != nil {
			if !errors.Is(err, io.EOF) && !b.sessionClosedSent.Swap(true) {
				_ = b.writer.WriteJSON(wsServerMessage{
					Type:      "status",
					Event:     "session_closed",
					SessionID: b.sessionID,
					Time:      time.Now().UTC(),
				})
			}
			b.shutdown()
			return
		}
	}
}

func (b *tmuxPTYBridge) WriteInput(data string) error {
	if b == nil {
		return fmt.Errorf("bridge not initialized")
	}
	if data == "" {
		return nil
	}
	ptmx := b.snapshotPtmx()
	if ptmx == nil {
		return fmt.Errorf("bridge not initialized")
	}
	_, err := ptmx.Write([]byte(data))
	return err
}

const (
	// maxTerminalCols and maxTerminalRows cap terminal resize dimensions well
	// below uint16's 65535 limit so oversized client payloads never wrap
	// silently into tiny PTY sizes.
	maxTerminalCols = 1000
	maxTerminalRows = 500
)

func (b *tmuxPTYBridge) Resize(cols, rows int) error {
	if b == nil {
		return fmt.Errorf("bridge not initialized")
	}
	if cols <= 0 || rows <= 0 {
		return fmt.Errorf("invalid dimensions: cols=%d rows=%d", cols, rows)
	}
	if cols < 10 || rows < 3 {
		return fmt.Errorf("dimensions too small for a usable terminal: cols=%d rows=%d", cols, rows)
	}
	if cols > maxTerminalCols || rows > maxTerminalRows {
		return fmt.Errorf("dimensions too large for terminal: cols=%d rows=%d (max %dx%d)", cols, rows, maxTerminalCols, maxTerminalRows)
	}

	b.ptmxMu.RLock()
	defer b.ptmxMu.RUnlock()
	if b.ptmx == nil {
		return fmt.Errorf("bridge not initialized")
	}

	// Resize the local PTY master. This sends SIGWINCH to the tmux attach
	// process. Because the attach client (see tmuxAttachCommand) is no longer
	// flagged `-f ignore-size` (except phone terminals, `?ignore-size=1`), the
	// tmux server now uses this client's PTY
	// size as its declared geometry and re-arbitrates the window dimensions
	// per the window's `window-size` policy (`latest`: the window follows the
	// client that most recently attached or typed; see internal/tmux
	// sharedview.go). The previous `tmux resize-window` call here was removed
	// because it implicitly flipped the window to `window-size=manual` and
	// pinned it to the web viewport, which dragged native attached clients
	// (Ghostty, iTerm) along with it. A phone client attached with
	// `-f ignore-size` resizes only its own view; the window keeps its size.
	if err := pty.Setsize(b.ptmx, &pty.Winsize{
		Rows: uint16(rows), // #nosec G115 -- terminal rows fits in uint16; PTY ABI enforces this
		Cols: uint16(cols), // #nosec G115 -- terminal cols fits in uint16; PTY ABI enforces this
	}); err != nil {
		return fmt.Errorf("resize pty: %w", err)
	}

	return nil
}

// shutdown closes the PTY master and stops/reaps the child process without
// waiting on b.done, so streamOutput itself can call it without deadlocking.
func (b *tmuxPTYBridge) shutdown() {
	if b == nil {
		return
	}
	b.closeOnce.Do(func() {
		b.ptmxMu.Lock()
		if b.ptmx != nil {
			_ = b.ptmx.Close()
			b.ptmx = nil
		}
		b.ptmxMu.Unlock()
		if b.cmd != nil && b.cmd.Process != nil {
			pgid, err := syscall.Getpgid(b.cmd.Process.Pid)
			if err == nil {
				_ = syscall.Kill(-pgid, syscall.SIGTERM)
			} else {
				_ = b.cmd.Process.Kill()
			}
		}
		if b.cmd != nil {
			_ = b.cmd.Wait()
		}
	})
}

// Close shuts down the PTY/child process and waits for the streamOutput
// goroutine to exit before returning (AGENTS.md rule 4).
func (b *tmuxPTYBridge) Close() {
	if b == nil {
		return
	}
	b.shutdown()
	if b.streamStarted && b.done != nil {
		<-b.done
	}
}

// tmuxHasSessionProbeTimeout bounds the has-session existence probe. The web
// bridge re-probes on every (re)connect, which is a cadence: on tmux 3.0a a
// client that has exhausted its fd table spins at 100% CPU in EMFILE retries
// and never exits, so an unbounded probe both hangs the connect request and
// leaks a core-burning orphan per reconnect attempt.
const tmuxHasSessionProbeTimeout = 3 * time.Second

func tmuxSessionExists(name, socketName string) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), tmuxHasSessionProbeTimeout)
	defer cancel()
	cmd := tmuxCommandContext(ctx, socketName, "has-session", "-t", name)
	output, err := cmd.CombinedOutput()
	if err == nil {
		return true, nil
	}

	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		// A refused connect to a socket a server still holds is not a
		// missing session: on macOS a busy, live server refuses (#3634).
		// Report it as an error the client retries, not "not found".
		if refused := tmux.RefusedSocketError(string(output)); refused != nil {
			return false, fmt.Errorf("tmux has-session: %w", refused)
		}
		// Inspect the exact -S argument. An inherited socket with a configured
		// binary may differ from the default selected by SocketPathFor("").
		path := tmux.SocketPathFor(socketName)
		if len(cmd.Args) > 3 && cmd.Args[2] == "-S" {
			path = cmd.Args[3]
		}
		if tmux.SocketOwnerUnknownAt(path) {
			return false, fmt.Errorf("tmux has-session: %w", tmux.ErrServerNotAnswering)
		}
		return false, nil
	}

	msg := strings.TrimSpace(string(output))
	if msg == "" {
		msg = err.Error()
	}
	return false, fmt.Errorf("tmux has-session failed: %s", msg)
}

// tmuxCommand assembles an `exec.Cmd` for tmux, selecting the server in the
// following precedence order: (1) explicit socketName from the caller — the
// session's stored TmuxSocketName captured at creation time, passed through
// as tmux `-L <name>`; (2) TMUX env var's socket path (legacy web-in-tmux
// behavior), passed through as `-S <path>`; (3) tmux's default server. The
// legacy env-based fallback is preserved so running `agent-deck web` inside
// an existing tmux pane keeps working for users who haven't opted into the
// new per-session socket config (issue #687 phase 1).
// Callers that poll on a cadence must use tmuxCommandContext with a deadline
// instead — see tmuxHasSessionProbeTimeout. This unbounded form is correct only
// for long-lived interactive commands such as attach-session.
func tmuxCommand(socketName string, args ...string) *exec.Cmd {
	return tmuxCommandContext(context.Background(), socketName, args...)
}

// tmuxCommandContext is the deadline-carrying variant of tmuxCommand. A context
// with a timeout lets exec.CommandContext SIGKILL a tmux client that has wedged
// on its own leaked fd table rather than blocking the caller forever.
//
// Every argv it builds carries tmux's global `-u` (#1867). This wrapper is the
// web daemon's counterpart to internal/tmux's tmuxArgs, and the daemon is the
// worst-affected process in the codebase: run under systemd or launchd it has
// no LANG/LC_* at all, so without `-u` tmux rewrites every non-ASCII byte it
// returns to "_". Unlike internal/tmux there is no interactive carve-out here,
// because the web attach's terminal is not the user's — it is xterm.js in a
// browser, which is unconditionally UTF-8. That is the same reasoning that
// already pins TERM=xterm-256color in tmuxAttachCommand below.
func tmuxCommandContext(ctx context.Context, socketName string, args ...string) *exec.Cmd {
	socketPath, hasSocket := tmuxSocketFromEnv()
	trimmed := strings.TrimSpace(socketName)
	// The tmux this command runs: the socket's own binary ([tmux.binaries]:
	// a tmux client only talks to a server of its own version), else "tmux"
	// from PATH. Resolved once, so the -N gate below probes the very
	// executable that is launched.
	bin := "tmux"
	switch {
	case trimmed != "":
		bin = tmux.BinaryFor(trimmed)
	case hasSocket:
		bin = tmux.BinaryForSocketPath(socketPath)
	}
	exe := tmux.ResolveExecutable(bin)
	// An attach carries tmux's -N (3.2+) so a refused connection to a busy
	// server fails the attach instead of unlinking the live socket and
	// starting an empty server over it (#3634).
	utf8Args := tmuxutf8.Prepend(tmux.AttachArgsForBinary(exe, args...))
	// Explicit per-session socket name wins — this is the v1.7.50 path.
	if trimmed != "" {
		finalArgs := append([]string{tmuxutf8.Flag, "-L", trimmed}, utf8Args[1:]...)
		// #nosec G204 G702 -- "tmux" or the user's configured [tmux.binaries] path; args are an argv slice, never a shell
		cmd := exec.CommandContext(ctx, exe, finalArgs...)
		cmd.Args[0] = bin // argv[0] stays the name; cmd.Path is the resolved exe
		// Unset TMUX so tmux-in-tmux guards don't trip: we are explicitly
		// directing this to a different server than the one we're in.
		cmd.Env = environWithoutTMUX(os.Environ())
		return cmd
	}

	finalArgs := utf8Args
	if hasSocket {
		finalArgs = append([]string{tmuxutf8.Flag, "-S", socketPath}, utf8Args[1:]...)
	}

	// #nosec G702 -- "tmux" or the user's configured [tmux.binaries] path; args are an argv slice, never a shell
	cmd := exec.CommandContext(ctx, exe, finalArgs...)
	cmd.Args[0] = bin
	if hasSocket {
		cmd.Env = environWithoutTMUX(os.Environ())
	}
	return cmd
}

func tmuxAttachCommand(sessionName, socketName string) *exec.Cmd {
	// Web's attach is a normal client whose PTY size participates in tmux's
	// `window-size=latest` arbitration (applied by newTmuxPTYBridge before the
	// attach). Previously we passed `-f ignore-size` together with a manual
	// `tmux resize-window` call in (*tmuxPTYBridge).Resize; the manual
	// resize-window flipped the window to `window-size=manual` and pinned it
	// to the web viewport for ALL attached clients (Ghostty, iTerm). Phone
	// terminals (`?ignore-size=1`) add `-f ignore-size` again, alone, in
	// bridgeAttachCommand: they watch the window without sizing it.
	// `-u` forces UTF-8 output regardless of the daemon's locale. Same class of
	// bug as the TERM handling below: when the web daemon runs under launchd/
	// systemd its environment carries no LANG/LC_*, so tmux treats this client as
	// non-UTF-8 and downgrades every non-ASCII glyph (⏵, box-drawing, spinners)
	// to '_' on the wire — the browser/mobile terminal then shows '_' where the
	// agent drew Unicode, while tmux's own buffer (capture-pane) stays correct.
	cmd := tmuxCommand(socketName, "-u", "attach-session", "-t", sessionName)
	// Describe xterm.js, not the terminal that launched the web daemon.
	// Inheriting xterm-ghostty makes tmux emit colon-form RGB sequences that
	// xterm.js misreads, turning dark backgrounds green and text yellow.
	// COLORTERM=truecolor lets tmux 3.6+ keep exact RGB with the
	// xterm-256color terminfo; older tmux approximates RGB with the 256
	// colour palette unless the user's config enables RGB for this TERM.
	cmd.Env = ensureTERM(cmd.Env)
	return cmd
}

// ensureTERM pins the web attach client's terminal and color capabilities.
// A nil env is materialized first; inherited keys are removed rather than
// shadowed because duplicate environment key resolution is unspecified.
func ensureTERM(env []string) []string {
	if env == nil {
		env = os.Environ()
	}
	result := make([]string, 0, len(env)+2)
	for _, kv := range env {
		if !strings.HasPrefix(kv, "TERM=") && !strings.HasPrefix(kv, "COLORTERM=") {
			result = append(result, kv)
		}
	}
	return append(result, "TERM=xterm-256color", "COLORTERM=truecolor")
}

func tmuxSocketFromEnv() (string, bool) {
	raw := strings.TrimSpace(os.Getenv("TMUX"))
	if raw == "" {
		return "", false
	}

	socketPart := raw
	if strings.Contains(raw, ",") {
		socketPart = strings.SplitN(raw, ",", 2)[0]
	}

	socketPart = strings.TrimSpace(socketPart)
	if socketPart == "" {
		return "", false
	}
	return socketPart, true
}

func environWithoutTMUX(env []string) []string {
	filtered := make([]string, 0, len(env))
	for _, kv := range env {
		if strings.HasPrefix(kv, "TMUX=") {
			continue
		}
		filtered = append(filtered, kv)
	}
	return filtered
}
