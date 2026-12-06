// Package forkstderr keeps text that fork children write to fd 2 before
// exec off the TUI's terminal (#3412).
//
// On macOS, libmalloc's fork-child handler runs in every fork child before
// exec. When malloc stack logging (MSL) is on in the parent, it prints
// "MallocStackLogging: can't turn off malloc stack logging because it was
// not enabled." on the child's fd 2, which at that point is still the
// parent's fd 2. Go's forkExec only moves the child's stdio at exec, so
// exec.Cmd.Stderr cannot catch the line. macOS can switch MSL on inside a
// running process under memory pressure, with no MallocStackLogging*
// variable in the environment, so scrubbing the environment is not enough:
// the TUI forks tmux several times a second and every fork prints one line
// onto the screen.
//
// Divert points the process's fd 2 at os.DevNull while the TUI runs. Fork
// children then inherit /dev/null as fd 2 until exec, so the line goes
// nowhere. os.Stderr is moved to a duplicate of the original fd 2, so Go
// writes to os.Stderr and children started with Stderr = os.Stderr still
// reach the terminal, and a fatal Go crash does too: the runtime's crash
// output is copied to that duplicate (debug.SetCrashOutput).
package forkstderr

import (
	"os"
	"runtime/debug"
	"sync"

	"golang.org/x/term"
)

// Divert points fd 2 at os.DevNull when fd 2 is a terminal and returns a
// func that puts fd 2 back. When fd 2 is not a terminal (stderr redirected
// to a file or a pipe) nothing is changed: no fork-child line can land on the
// screen then, and the user asked for stderr to go there. restore is never
// nil and is safe to call more than once.
func Divert() (restore func(), err error) {
	if !term.IsTerminal(stderrFD) {
		return func() {}, nil
	}
	return divertTo(os.DevNull)
}

// divertTo points fd 2 at sinkPath. It is split from Divert so tests can
// run it with fd 2 on a pipe.
func divertTo(sinkPath string) (func(), error) {
	// #nosec G304 -- sinkPath is os.DevNull, or a test's temp file.
	sink, err := os.OpenFile(sinkPath, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return func() {}, err
	}
	defer sink.Close()

	savedFD, err := dupCloexec(stderrFD)
	if err != nil {
		return func() {}, err
	}
	saved := os.NewFile(uintptr(savedFD), "stderr") // #nosec G115 -- fd from fcntl, >= 3
	// The runtime still writes fatal crash output to fd 2; send a copy to
	// the original fd 2 so a crash stays visible.
	_ = debug.SetCrashOutput(saved, debug.CrashOptions{})
	if err := dup2(int(sink.Fd()), stderrFD); err != nil { // #nosec G115 -- small fd
		_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
		_ = saved.Close()
		return func() {}, err
	}
	// Writes through os.Stderr, and children given os.Stderr (tmux attach,
	// ssh, the updater run from the TUI), keep the terminal. Only raw fd 2,
	// which a fork child inherits until exec, goes to the sink.
	orig := os.Stderr
	os.Stderr = saved
	return sync.OnceFunc(func() {
		_ = dup2(int(saved.Fd()), stderrFD) // #nosec G115 -- small fd
		os.Stderr = orig
		_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
		_ = saved.Close()
	}), nil
}

const stderrFD = 2
