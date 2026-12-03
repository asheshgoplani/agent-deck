package main

import (
	"os"
	"runtime/debug"
	"sync"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// guardTUIStderr keeps macOS libmalloc diagnostics from being drawn over the
// TUI (issue #3412).
//
// Under memory pressure macOS can switch malloc stack logging on in a running
// process. From then on, every fork the TUI makes to run tmux and friends
// prints "MallocStackLogging: can't turn off malloc stack logging because it
// was not enabled." from libmalloc's fork-child handler. That handler runs in
// the child before Go's forkExec sets up the child's stdio, so it writes to
// the descriptor 2 the child inherited from the TUI: the terminal. The TUI
// polls tmux many times a second, so the screen fills with these lines until
// the TUI is restarted. cmd.Stderr cannot help, because it only applies after
// that point.
//
// The guard points descriptor 2 at /dev/null for the life of the TUI and moves
// os.Stderr to a duplicate of the terminal. Go code that writes to os.Stderr,
// and child processes given os.Stderr explicitly (tmux attach, for one), still
// reach the terminal; only raw writes to descriptor 2 are dropped. Fatal
// runtime errors are mirrored to the terminal with debug.SetCrashOutput, so a
// crash is still visible. Call the returned function to undo it before the
// process execs something that should inherit the real descriptor 2.
//
// It does nothing when stderr is not a terminal (redirected to a file or a
// pipe), so that output is kept as the caller asked.
func guardTUIStderr() (restore func()) {
	if !term.IsTerminal(2) {
		return func() {}
	}
	restore, err := redirectRawStderr(os.DevNull)
	if err != nil {
		return func() {}
	}
	return restore
}

// redirectRawStderr points descriptor 2 at sink and os.Stderr at a duplicate
// of the old descriptor 2. The returned function restores both; it is safe to
// call more than once.
func redirectRawStderr(sink string) (func(), error) {
	saved, err := unix.Dup(2)
	if err != nil {
		return nil, err
	}
	unix.CloseOnExec(saved)
	devNull, err := os.OpenFile(sink, os.O_WRONLY, 0)
	if err != nil {
		_ = unix.Close(saved)
		return nil, err
	}
	err = unix.Dup2(int(devNull.Fd()), 2)
	_ = devNull.Close()
	if err != nil {
		_ = unix.Close(saved)
		return nil, err
	}

	original := os.Stderr
	terminal := os.NewFile(uintptr(saved), "/dev/stderr")
	os.Stderr = terminal
	_ = debug.SetCrashOutput(terminal, debug.CrashOptions{})

	var once sync.Once
	return func() {
		once.Do(func() {
			_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
			_ = unix.Dup2(saved, 2)
			os.Stderr = original
			_ = terminal.Close()
		})
	}, nil
}
