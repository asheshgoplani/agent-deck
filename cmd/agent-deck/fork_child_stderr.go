package main

import (
	"runtime"

	"github.com/asheshgoplani/agent-deck/internal/forkstderr"
)

// divertForkChildStderr points fd 2 away from the terminal for the TUI's
// lifetime on macOS and returns the func that puts it back (#3412). macOS can
// switch malloc stack logging on inside the running TUI under memory
// pressure; libmalloc's fork-child handler then prints a line on fd 2 of
// every fork child before exec, which is the TUI's terminal. The env scrub
// in main cannot reach that runtime state; this does. Other platforms have
// no such handler and keep fd 2 as is.
func divertForkChildStderr() func() {
	if runtime.GOOS != "darwin" {
		return func() {}
	}
	restore, err := forkstderr.Divert()
	if err != nil {
		// Not fatal: the TUI runs as before, with fd 2 on the terminal.
		return func() {}
	}
	return restore
}
