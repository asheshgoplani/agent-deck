package tmux

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"
)

const (
	// controlDetachGrace is how long a closing control client may take to
	// leave by command before its stdin is closed. It normally takes 1-4 ms.
	controlDetachGrace = 200 * time.Millisecond
	// controlCloseLimit bounds closing many control clients at once. One
	// client needs under 1 s even when tmux does not answer at all.
	controlCloseLimit = 2 * time.Second
)

// errControlClientsHeld refuses a new control client while the process leaves.
var errControlClientsHeld = errors.New("control clients are closed: this process is exiting or restarting")

// controlClient is a `tmux -C` child of this process: a ControlPipe or a
// localKeySender. Close is idempotent, and a second call waits for the first.
type controlClient interface{ closeControl() }

// controlClients holds every control client this process has running, so an
// exit or an in-place restart can close them all.
var controlClients = struct {
	mu   sync.Mutex
	open map[controlClient]struct{}
	held int
}{open: map[controlClient]struct{}{}}

// startControlClient runs start and registers the client it returns. Both
// happen under one lock, so CloseControlClients cannot miss a client that is
// just being started.
func startControlClient(start func() (controlClient, error)) error {
	controlClients.mu.Lock()
	defer controlClients.mu.Unlock()
	if controlClients.held > 0 {
		return errControlClientsHeld
	}
	c, err := start()
	if err != nil {
		return err
	}
	controlClients.open[c] = struct{}{}
	return nil
}

func forgetControlClient(c controlClient) {
	controlClients.mu.Lock()
	delete(controlClients.open, c)
	controlClients.mu.Unlock()
}

// CloseControlClients closes every control client of this process, all at the
// same time and within controlCloseLimit, and refuses new ones until reopen is
// called. Call it before the process exits or replaces itself: the kernel
// would close their stdin all at once, which can abort the tmux server
// (#3783). Only a failed in-place restart needs reopen.
func CloseControlClients() (reopen func()) {
	controlClients.mu.Lock()
	controlClients.held++
	closers := make([]func(), 0, len(controlClients.open))
	for c := range controlClients.open {
		closers = append(closers, c.closeControl)
	}
	controlClients.mu.Unlock()
	closeTogether(closers)
	return sync.OnceFunc(func() {
		controlClients.mu.Lock()
		controlClients.held--
		controlClients.mu.Unlock()
	})
}

// closeTogether runs closers at the same time and returns when they are done
// or controlCloseLimit has passed.
func closeTogether(closers []func()) {
	if len(closers) == 0 {
		return
	}
	var wg sync.WaitGroup
	for _, c := range closers {
		wg.Go(c)
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(controlCloseLimit):
		pipeLog.Warn("control_clients_close_timeout", slog.Int("clients", len(closers)))
	}
}

// detachControlClient makes the control client with process id pid leave its
// tmux server by command and waits for gone, up to controlDetachGrace. Every
// tmux release up to 3.8a can abort when a control client's stdin reaches EOF
// while pane output is queued for it (tmux issue 5905); `detach-client` lets
// the server drop the queue and the client in one step. stdin stays open until
// the client has left. False means it did not leave and the caller has to
// close stdin.
//
// The target is always explicit: without -t tmux may pick another client, such
// as a person's terminal. tmux names a client without a terminal after its
// pid, and pid is our own child, not reaped yet, so nothing else can hold it.
//
// mu is the lock that serializes writes to stdin. The caller has already
// refused new commands, so nothing is written after the detach. The write
// deadline ends a write that is stuck because tmux reads nothing.
func detachControlClient(pid int, stdin io.WriteCloser, mu sync.Locker, gone <-chan struct{}) bool {
	limit := time.NewTimer(controlDetachGrace)
	defer limit.Stop()
	if d, ok := stdin.(interface{ SetWriteDeadline(time.Time) error }); ok {
		_ = d.SetWriteDeadline(time.Now().Add(controlDetachGrace))
	}
	mu.Lock()
	_, err := io.WriteString(stdin, fmt.Sprintf("detach-client -t client-%d\n", pid))
	mu.Unlock()
	if err != nil {
		return false
	}
	select {
	case <-gone:
		return true
	case <-limit.C:
		return false
	}
}
