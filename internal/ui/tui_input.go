package ui

import (
	"io"
	"os"
	"os/exec"
	"runtime"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// tuiInput is the input the TUI hands Bubble Tea (#2692).
//
// Bubble Tea v1.3.10 builds a new cancelable input reader on every
// RestoreTerminal (each tea.Exec: attach, the editor, the updater) and never
// closes the old one. For an input that looks like a file (it has Name()),
// cancelreader backs the reader with a kqueue (macOS) or epoll (Linux): a raw
// descriptor no finalizer closes, so one leaked per attach.
//
// tuiInput keeps Fd() (Bubble Tea needs it for raw mode) but has no Name(),
// so cancelreader takes its fallback path, which owns no descriptor. The
// fallback cannot interrupt a blocked Read, so Read never blocks for long: it
// returns (0, nil) when no input arrives within tuiInputPoll, which lets the
// fallback notice a cancel and stop before the attached program reads stdin.
type tuiInput struct {
	f *os.File
	r io.Reader
	// ready waits up to the timeout for input; nil when r yields by itself.
	ready func(time.Duration) bool
	// pending reports input r already holds.
	pending func() bool
}

// tuiInputPoll bounds one Read while no input arrives: how long a release
// waits for the read loop to stop.
const tuiInputPoll = 50 * time.Millisecond

// tuiInputHeld stops every tuiInput from reading while a tea.Exec hands the
// terminal to another program (execHoldingInput). The fallback reader drops
// bytes read across a cancel, so nothing may be read once a release begins:
// what is typed then belongs to the attached program.
var tuiInputHeld atomic.Int32

func (t *tuiInput) Read(p []byte) (int, error) {
	if tuiInputHeld.Load() > 0 {
		time.Sleep(10 * time.Millisecond) // let the fallback see the cancel
		return 0, nil
	}
	if t.ready != nil && (t.pending == nil || !t.pending()) && !t.ready(tuiInputPoll) {
		return 0, nil
	}
	if tuiInputHeld.Load() > 0 {
		return 0, nil // a release began while polling: leave the bytes in the kernel
	}
	return t.r.Read(p)
}

func (t *tuiInput) Write(p []byte) (int, error) { return t.f.Write(p) }
func (t *tuiInput) Close() error                { return t.f.Close() }
func (t *tuiInput) Fd() uintptr                 { return t.f.Fd() }

// NewTUIInput is the TUI's input on stdin: CSI u translation (see
// NewCSIuReader), in a form whose reader owns no poll descriptor.
func NewTUIInput(stdin *os.File) io.Reader {
	if runtime.GOOS == "windows" {
		return NewCSIuReader(stdin) // no kqueue/epoll there; pollFdReady is a stub
	}
	c := newCSIuReader(stdin)
	c.yieldEmpty = true // never block in stdin.Read: tuiInput polls
	fd := int(stdin.Fd())
	return &tuiInput{
		f: stdin, r: c,
		ready: func(d time.Duration) bool { return pollFdReady(fd, d) },
		// Only output ready to return: an incomplete sequence in inBuf needs
		// new bytes, which the poll waits for.
		// A held escape string whose window has passed is released without
		// new bytes (#2974).
		pending: func() bool { return len(c.outBuf) > 0 || c.err != nil || c.heldDue() },
	}
}

// NewTUIRouterInput is the embedded-terminal input router in the same form;
// the router's Read already returns when stdin is idle.
func NewTUIRouterInput(r *SessionInputRouter) io.Reader {
	if runtime.GOOS == "windows" {
		return r
	}
	return &tuiInput{f: r.File, r: r}
}

// tuiInputPreHeld is set while the Update goroutine builds an exec with the
// input already held (holdInputForExec). The next execHoldingInput takes that
// hold over instead of taking its own once its command runs.
var tuiInputPreHeld atomic.Bool

// tuiInputPreHoldTimeout gives a taken-over hold back if Bubble Tea never runs
// the exec built on it, so a dropped command cannot leave the TUI deaf.
var tuiInputPreHoldTimeout = 2 * time.Second

// holdInputForExec stops the TUI's input from reading now, on the Update
// goroutine, for an exec the caller is about to build. Attaching does
// synchronous work first (tmux calls: has-session, set-environment, ...), and
// keys typed during it would otherwise become TUI keys instead of reaching the
// pane: the hold execHoldingInput takes only starts when its command runs.
// With the hold, they stay in the terminal for the attached program. The
// caller defers the returned func: it gives the input back unless an
// execHoldingInput built meanwhile took the hold over.
func holdInputForExec() (done func()) {
	if !tuiInputPreHeld.CompareAndSwap(false, true) {
		return func() {} // an outer caller holds it already
	}
	tuiInputHeld.Add(1)
	return func() {
		if tuiInputPreHeld.Swap(false) {
			tuiInputHeld.Add(-1) // no exec was built: read again
		}
	}
}

// execHoldingInput is tea.Exec for the TUI: the TUI's input stops reading
// before Bubble Tea releases the terminal, and reads again once the program
// returns (or the exec fails before it runs). Every tea.Exec of the TUI goes
// through it. Built under holdInputForExec, it keeps the hold already taken.
// It is also the one place that restores legacy keyboard reporting after an
// exec (restoreKeyboardAfterExec), so no way back into the TUI can skip it.
func execHoldingInput(c tea.ExecCommand, fn tea.ExecCallback) tea.Cmd {
	var preHold *time.Timer
	if tuiInputPreHeld.Swap(false) {
		preHold = time.AfterFunc(tuiInputPreHoldTimeout, func() { tuiInputHeld.Add(-1) })
	}
	return func() tea.Msg {
		if preHold == nil || !preHold.Stop() {
			tuiInputHeld.Add(1)
		}
		var once atomic.Bool
		release := func() {
			if once.CompareAndSwap(false, true) {
				tuiInputHeld.Add(-1)
			}
		}
		var ran atomic.Bool
		return tea.Exec(heldExec{ExecCommand: c, release: release, ran: &ran}, execReturnCallback(&ran, release, fn))()
	}
}

// execReturnCallback is the callback of every TUI exec. Bubble Tea runs it on
// its event loop once the exec is over. When the program ran, it undoes the
// keyboard mode the program may have left on (tmux's extended keys) before
// the TUI reads again, whatever message fn returns and however its handler
// exits (#382). When Bubble Tea could not release the terminal, nothing ran
// and the TUI never gave the terminal up, so there is nothing to undo.
func execReturnCallback(ran *atomic.Bool, release func(), fn tea.ExecCallback) tea.ExecCallback {
	return func(err error) tea.Msg {
		if ran.Load() {
			restoreKeyboardAfterExec()
		}
		release() // also when the release itself failed and Run never ran
		if fn == nil {
			return nil
		}
		return fn(err)
	}
}

type heldExec struct {
	tea.ExecCommand
	release func()
	ran     *atomic.Bool // set once Run starts: the program had the terminal
}

func (h heldExec) Run() error {
	h.ran.Store(true)
	defer h.release()
	return h.ExecCommand.Run()
}

// execProcessHoldingInput is tea.ExecProcess for the TUI. The program reads
// the terminal itself: Bubble Tea would hand it the TUI's (held) input.
func execProcessHoldingInput(cmd *exec.Cmd, fn tea.ExecCallback) tea.Cmd {
	if cmd.Stdin == nil {
		cmd.Stdin = os.Stdin
	}
	return execHoldingInput(osExecCommand{cmd}, fn)
}

// osExecCommand mirrors Bubble Tea's wrapper for *exec.Cmd.
type osExecCommand struct{ *exec.Cmd }

func (c osExecCommand) SetStdin(r io.Reader) {
	if c.Stdin == nil {
		c.Stdin = r
	}
}

func (c osExecCommand) SetStdout(w io.Writer) {
	if c.Stdout == nil {
		c.Stdout = w
	}
}

func (c osExecCommand) SetStderr(w io.Writer) {
	if c.Stderr == nil {
		c.Stderr = w
	}
}
