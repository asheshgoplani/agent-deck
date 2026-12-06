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
// The fix has two steps:
//
//   - Prepare, called once at the top of main before any goroutine starts,
//     makes os.Stderr a close-on-exec duplicate of the original fd 2 (the
//     terminal) and points the standard log package at it too. os.Stderr is
//     only ever assigned here, single-threaded, and the duplicate is never
//     closed, so no goroutine can race with the assignment and no writer can
//     ever hold a closed *os.File.
//   - Divert, around the TUI's run, points the process's raw fd 2 at
//     os.DevNull; restore points it back at the terminal. Only fd 2 changes
//     (dup2 is atomic in the kernel), and it changes while holding
//     syscall.ForkLock, so no fork or exec runs in the middle of the swap.
//     Fork children then inherit /dev/null as fd 2 until exec, so the
//     libmalloc line goes nowhere, while Go writes to os.Stderr and children
//     started with Stderr = os.Stderr still reach the terminal. A fatal Go
//     crash does too: the runtime's crash output is copied to the duplicate
//     with debug.SetCrashOutput, and if that cannot be set up fd 2 is left
//     alone.
//
// While diverted, only writes that go straight to fd 2 are dropped: fork
// children before exec, C code, and non-fatal runtime prints. Before this
// package those landed on the TUI's screen.
package forkstderr

import (
	"errors"
	"log"
	"os"
	"runtime/debug"
	"sync"
	"syscall"

	"golang.org/x/term"
)

const stderrFD = 2

var (
	// saved is the close-on-exec duplicate of the original fd 2 that
	// Prepare installed as os.Stderr; nil until then. It is never closed.
	saved *os.File

	// setCrashOutput is debug.SetCrashOutput; tests swap it to make the
	// crash-output setup fail.
	setCrashOutput = debug.SetCrashOutput
)

// ErrNotPrepared is returned by Divert when Prepare did not install a
// duplicate of fd 2 as os.Stderr (fd 2 is not a terminal, or Prepare was not
// called). Diverting fd 2 then would also silence os.Stderr.
var ErrNotPrepared = errors.New("forkstderr: Prepare did not run or stderr is not a terminal")

// Prepare makes os.Stderr a close-on-exec duplicate of fd 2 when fd 2 is a
// terminal, so a later Divert can repoint fd 2 without touching os.Stderr.
// It must be called before any goroutine that may use os.Stderr starts (the
// top of main): it assigns os.Stderr. When fd 2 is not a terminal it changes
// nothing. Calling it again is a no-op.
func Prepare() error {
	if saved != nil || !term.IsTerminal(stderrFD) {
		return nil
	}
	return prepare()
}

// prepare is Prepare without the terminal check, for tests that run with
// fd 2 on a pipe.
func prepare() error {
	if saved != nil {
		return nil
	}
	fd, err := dupCloexec(stderrFD)
	if err != nil {
		return err
	}
	dup := os.NewFile(uintptr(fd), "/dev/stderr") // #nosec G115 -- fd from fcntl, >= 3
	orig := os.Stderr
	os.Stderr = dup
	// log's default logger captured the original os.Stderr at init; keep
	// it on the terminal like every other os.Stderr writer.
	if log.Writer() == orig {
		log.SetOutput(dup)
	}
	saved = dup
	return nil
}

// Divert points fd 2 at os.DevNull and returns a func that puts it back.
// It needs Prepare to have installed the duplicate; otherwise it returns
// ErrNotPrepared and changes nothing. restore is never nil, is safe to call
// more than once, and is safe to defer.
func Divert() (restore func(), err error) {
	return divertTo(os.DevNull)
}

// divertTo points fd 2 at sinkPath. It is split from Divert so tests can
// use a file as the sink.
func divertTo(sinkPath string) (func(), error) {
	noop := func() {}
	if saved == nil {
		return noop, ErrNotPrepared
	}
	// #nosec G304 -- sinkPath is os.DevNull, or a test's temp file.
	sink, err := os.OpenFile(sinkPath, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return noop, err
	}
	defer sink.Close()

	// The runtime writes fatal crash output to fd 2; send a copy to the
	// original fd 2 so a crash stays visible. Without that copy, diverting
	// would hide crashes, so give up instead.
	if err := setCrashOutput(saved, debug.CrashOptions{}); err != nil {
		return noop, err
	}
	syscall.ForkLock.Lock()
	err = dup2(int(sink.Fd()), stderrFD) // #nosec G115 -- small fd
	syscall.ForkLock.Unlock()
	if err != nil {
		_ = setCrashOutput(nil, debug.CrashOptions{})
		return noop, err
	}
	return sync.OnceFunc(func() {
		syscall.ForkLock.Lock()
		_ = dup2(int(saved.Fd()), stderrFD) // #nosec G115 -- small fd
		syscall.ForkLock.Unlock()
		_ = setCrashOutput(nil, debug.CrashOptions{})
	}), nil
}
