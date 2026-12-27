package tmux

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
)

// Issue #3634: a refused connect is not always a missing server.
//
// tmux's client prints "no server running on <path>" when connect(2) on the
// socket fails with ECONNREFUSED, and "error connecting to <path> (No such
// file or directory)" when there is no socket file (client.c). A server
// that exits leaves its socket file behind, so the first message usually
// means a dead server. But on macOS a connect is also refused when a live
// server's accept queue is full: the same words then describe a busy server
// with every session alive. The two differ in one thing: a live server
// still has a socket bound at the path (socketFileHeld). A refusal from a
// held socket is indeterminate: it must not read as "session gone", must
// not become an empty listing or a no-server proof, and an attach it failed
// must come back as an error the caller can retry. A refusal from a socket
// nothing holds, and a missing socket file, still mean no server.

// ErrServerRefused reports that the tmux server's socket refused the
// connection while a server still holds it: the server may be busy, and its
// sessions may all be alive. The operation can be retried.
var ErrServerRefused = errors.New("tmux server refused the connection (it may be busy); try again")

// LivenessState is a tri-state existence verdict for a tmux session.
type LivenessState int

const (
	// LivenessAbsent: tmux answered that the session (or its server) is not
	// there.
	LivenessAbsent LivenessState = iota
	// LivenessPresent: the session exists, or the probe's outcome is one
	// Exists has always read as alive (a timeout, a protocol mismatch, a
	// client that did not complete).
	LivenessPresent
	// LivenessIndeterminate: the server's socket refused the connection
	// while a server still holds it (#3634). Nothing is known about the
	// session; callers keep their last verdict and must not restart it.
	LivenessIndeterminate
	// LivenessUnknown: the socket refused the connection and nothing tells a
	// busy server from one that died and left its socket file behind (a fresh
	// process on a host without the kernel socket table, such as macOS). Only
	// AttachState returns it: an attach must not restart the session on its
	// own, but the user may.
	LivenessUnknown
)

func (l LivenessState) String() string {
	switch l {
	case LivenessAbsent:
		return "absent"
	case LivenessPresent:
		return "present"
	case LivenessIndeterminate:
		return "indeterminate"
	case LivenessUnknown:
		return "unknown"
	}
	return fmt.Sprintf("LivenessState(%d)", int(l))
}

// refusedSocketPath returns the socket path when stderr is exactly tmux's
// ECONNREFUSED diagnostic and a socket is still bound at that path: a server
// that may be busy (#3634).
func refusedSocketPath(stderr string) (string, bool) {
	path, missing, ok := parseNoServerStderr(stderr)
	if !ok || missing || !socketFileHeld(path) {
		return "", false
	}
	return path, true
}

// IsRefusedSocketDiagnostic reports whether stderr (a tmux client's whole
// diagnostic output) is a refused connect to a socket a server still holds:
// indeterminate, never proof that a session or server is gone.
func IsRefusedSocketDiagnostic(stderr string) bool {
	_, ok := refusedSocketPath(stderr)
	return ok
}

// RefusedSocketError returns an error wrapping ErrServerRefused when stderr
// is a refused connect to a socket a server still holds, else nil.
func RefusedSocketError(stderr string) error {
	path, ok := refusedSocketPath(stderr)
	if !ok {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrServerRefused, path)
}

// runHasSessionProbe runs a bounded has-session client with its stderr in an
// unlinked temporary FILE and returns the client's stderr and error. A file,
// unlike a pipe, is handed to the child as its fd 2 as is: there is no copy
// goroutine and no EOF to wait for, so a forked child holding the descriptor
// cannot stall the probe (the reason the liveness probes have no pipes, see
// socketHasProtocolMismatch). Track capture failures separately from a
// successful capture of empty stderr.
func runHasSessionProbe(cmd *exec.Cmd) (stderr string, captured bool, err error) {
	sink, createErr := os.CreateTemp("", "agent-deck-tmux-probe-*")
	if createErr != nil {
		return "", false, commandRun(cmd)
	}
	_ = os.Remove(sink.Name()) // the open descriptor keeps it usable
	defer sink.Close()
	cmd.Stderr = sink
	if err = commandRun(cmd); err == nil {
		return "", true, nil
	}
	if _, seekErr := sink.Seek(0, io.SeekStart); seekErr != nil {
		return "", false, err
	}
	out, readErr := io.ReadAll(io.LimitReader(sink, 4096))
	return string(out), readErr == nil, err
}

// hasSessionLiveness is the verdict of one completed has-session probe on
// socketName (see hasSessionProbeAssumesAlive), with a refused connect to a
// held socket split out as indeterminate. The probe's stderr also
// records the socket's no-server proof or refusal for the rows after it.
func hasSessionLiveness(ctx context.Context, socketName string, err error, stderr string) LivenessState {
	if err != nil && ctx.Err() == nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && exitErr.Exited() {
			if noteNoServerStderr(socketName, stderr) {
				return LivenessIndeterminate
			}
		}
	}
	if hasSessionProbeAssumesAlive(ctx, socketName, err) {
		return LivenessPresent
	}
	return LivenessAbsent
}

// probeLivenessOnSocket is the has-session probe shared by Session.Exists
// and the pipe manager: a recorded refusal answers indeterminate and a
// no-server proof answers absent, both without a subprocess.
func probeLivenessOnSocket(socketName string, build func(ctx context.Context) *exec.Cmd) LivenessState {
	if socketRefusedRecently(socketName) {
		return LivenessIndeterminate
	}
	if hasSessionProvenGone(socketName) {
		return LivenessAbsent
	}
	ctx, cancel := context.WithTimeout(context.Background(), hasSessionProbeTimeout)
	defer cancel()
	stderr, captured, err := runHasSessionProbe(build(ctx))
	if err != nil && !captured {
		// With no diagnostic a negative probe cannot distinguish a missing
		// session from a refusal. Do not start over a potentially live socket.
		if socketFileHeld(SocketPathFor(socketName)) || serverKnownRunning(socketName) {
			return LivenessIndeterminate
		}
		stderr = ""
	}
	return hasSessionLiveness(ctx, socketName, err, stderr)
}

// ExistsState is Exists with a refused probe reported as
// LivenessIndeterminate instead of folded into "alive". Exists() is
// ExistsState() != LivenessAbsent. Callers that act on absence (restart,
// stopped/error status) must act only on LivenessAbsent.
func (s *Session) ExistsState() LivenessState {
	if s.existsInProcess() {
		return LivenessPresent
	}
	return s.existsProbeState()
}

// existsProbeState is the subprocess half of ExistsState: a bounded
// has-session on the session's own socket.
func (s *Session) existsProbeState() LivenessState {
	return probeLivenessOnSocket(s.SocketName, func(ctx context.Context) *exec.Cmd {
		return s.tmuxCmdContext(ctx, "has-session", "-t", s.TmuxName())
	})
}

// ExistsListedState is ExistsListed with a refused probe reported as
// LivenessIndeterminate (see ExistsState).
func (s *Session) ExistsListedState(listed func() map[string]struct{}) (state LivenessState, listedAbsent bool) {
	if s.existsInProcess() {
		return LivenessPresent, false
	}
	if listingProvesAbsent(listed(), s.TmuxName()) {
		return LivenessAbsent, true
	}
	return s.existsProbeState(), false
}

// attachRefusalError classifies how a PTY attach client ended. tmux exits 1
// both on a plain detach and when a guarded (-N) attach was refused by the
// server's socket; only the second prints nothing but "no server running on
// <path>", since it never reached a server. When that is the client's whole
// output and a server still holds the socket, the attach failed on a server
// that may be busy: the caller gets an error wrapping ErrServerRefused to
// retry, instead of reading a detach. Every other ending returns nil and
// keeps the caller's own handling.
func attachRefusalError(err error, clientOutput []byte) error {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		return nil
	}
	if refused := RefusedSocketError(string(clientOutput)); refused != nil {
		return fmt.Errorf("attach: %w", refused)
	}
	return nil
}

// attachOutputHead keeps the first bytes an attach client wrote, and whether
// it wrote more, for attachRefusalError. A refused client writes one short
// line; a client that wrote more than the head reached a server.
type attachOutputHead struct {
	mu       sync.Mutex
	buf      []byte
	overflow bool
}

const attachOutputHeadMax = 1024

func (h *attachOutputHead) Write(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if room := attachOutputHeadMax - len(h.buf); len(p) > room {
		h.buf = append(h.buf, p[:room]...)
		h.overflow = true
	} else {
		h.buf = append(h.buf, p...)
	}
	return len(p), nil
}

// Bytes returns the client's whole output, or nil if it overflowed the head.
func (h *attachOutputHead) Bytes() []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.overflow {
		return nil
	}
	return append([]byte(nil), h.buf...)
}
