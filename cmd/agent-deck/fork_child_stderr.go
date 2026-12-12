package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/asheshgoplani/agent-deck/internal/forkstderr"
)

// forkChildStderrGuarded reports whether this platform needs fork children's
// fd 2 kept off the TUI's terminal (#3412). macOS can switch malloc stack
// logging on inside the running TUI under memory pressure; libmalloc's
// fork-child handler then prints a line on fd 2 of every fork child before
// exec, which is the TUI's terminal. The env scrub in main cannot reach that
// runtime state; the fd 2 divert does. Other platforms have no such handler
// and keep fd 2 and os.Stderr as they are.
var forkChildStderrGuarded = runtime.GOOS == "darwin"

// prepareStderrDuplicate is forkstderr.Prepare; tests swap it to make it fail.
var prepareStderrDuplicate = forkstderr.Prepare

// prepareForkChildStderr must run at the top of main, before any goroutine
// starts: it moves os.Stderr onto a duplicate of fd 2 (see forkstderr).
//
// If that fails (practically only when the process is out of file
// descriptors at startup), the TUI still runs, with fd 2 on the terminal as
// before this guard existed: hiding fd 2 without the duplicate would hide
// every stderr write. The failure is not silent: w (stderr) gets a warning
// that says what will happen, and the guard cannot be retried later because
// other goroutines then run.
func prepareForkChildStderr(w io.Writer) {
	if !forkChildStderrGuarded {
		return
	}
	if err := prepareStderrDuplicate(); err != nil {
		fmt.Fprintf(w, "agent-deck: warning: %v; macOS messages printed by child processes "+
			"(such as \"MallocStackLogging: can't turn off malloc stack logging\") may appear over the TUI (#3412)\n", err)
	}
}

// divertStderrForTUI points fd 2 away from the terminal and returns the func
// that puts it back. A variable so tests can watch the lifecycle.
var divertStderrForTUI = func() func() error {
	if !forkChildStderrGuarded {
		return func() error { return nil }
	}
	return divertForkChildStderr(os.Stderr, forkstderr.Divert)
}

// divertForkChildStderr runs divert and returns its restore func, which the
// caller always calls (it is never nil, also on error).
//
// A failure is not fatal: the TUI runs as before, with fd 2 on the
// terminal. It is said once on w (os.Stderr, the terminal), unless it is
// forkstderr.ErrNotPrepared: then either stderr is not a terminal (nothing
// to protect) or prepareForkChildStderr already warned.
//
// Children started with exec.Cmd.Stderr == nil are not affected by the
// divert: os/exec connects a nil Stderr to os.DevNull, not to the parent's
// fd 2 ("If either is nil, Run connects the corresponding file descriptor
// to the null device (os.DevNull)", os/exec Cmd.Stdout/Stderr docs). Only
// output written to the inherited fd 2 before exec is dropped (#3412).
func divertForkChildStderr(w io.Writer, divert func() (func() error, error)) func() error {
	restore, err := divert()
	if err != nil && !errors.Is(err, forkstderr.ErrNotPrepared) {
		fmt.Fprintf(w, "agent-deck: warning: %v; macOS messages printed by child processes "+
			"(such as \"MallocStackLogging: can't turn off malloc stack logging\") may appear over the TUI (#3412)\n", err)
	}
	if restore == nil {
		return func() error { return nil }
	}
	return restore
}

// runWithForkChildStderrDiverted diverts fork children's fd 2, then calls
// start (the TUI's background workers that fork, such as the maintenance
// worker, so none of their children print on the terminal either) and run
// (the Bubble Tea program's Run). It puts fd 2 back when run returns, panics
// or the goroutine exits, so the caller can report a run error or restart in
// place on the terminal.
//
// restoreErr is non-nil when fd 2 could not be put back: fd 2 then stays on
// /dev/null, os.Stderr (a duplicate of the terminal) still works, and the
// caller must not exec itself in place, since the new process would inherit
// /dev/null as its stderr.
func runWithForkChildStderrDiverted(start func(), run func() (tea.Model, error)) (m tea.Model, runErr, restoreErr error) {
	restore := divertStderrForTUI()
	defer func() { restoreErr = restore() }()
	start()
	m, runErr = run()
	return m, runErr, nil
}

// reportStderrRestoreError tells the user, on w (os.Stderr, which is not fd
// 2), that fd 2 could not be put back. It reports whether there was an
// error, in which case an in-place restart must not happen.
func reportStderrRestoreError(w io.Writer, err error) bool {
	if err == nil {
		return false
	}
	fmt.Fprintf(w, "agent-deck: warning: %v (#3412)\n", err)
	return true
}
