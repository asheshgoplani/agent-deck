package main

import (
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

// prepareForkChildStderr must run at the top of main, before any goroutine
// starts: it moves os.Stderr onto a duplicate of fd 2 (see forkstderr).
func prepareForkChildStderr() {
	if !forkChildStderrGuarded {
		return
	}
	// Not fatal: Divert then refuses and the TUI runs as before.
	_ = forkstderr.Prepare()
}

// divertStderrForTUI points fd 2 away from the terminal and returns the func
// that puts it back. A variable so tests can watch the lifecycle.
var divertStderrForTUI = func() func() {
	if !forkChildStderrGuarded {
		return func() {}
	}
	restore, err := forkstderr.Divert()
	if err != nil {
		// Not fatal: the TUI runs as before, with fd 2 on the terminal.
		return func() {}
	}
	return restore
}

// runWithForkChildStderrDiverted runs the TUI (run is the Bubble Tea
// program's Run) with fork children's fd 2 diverted, and puts fd 2 back
// when run returns, panics or the goroutine exits, so the caller can report
// a run error or restart in place on the terminal.
func runWithForkChildStderrDiverted(run func() (tea.Model, error)) (tea.Model, error) {
	restore := divertStderrForTUI()
	defer restore()
	return run()
}
