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
	"fmt"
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

	// dupCloexecFn is dupCloexec; tests swap it to make Prepare fail.
	dupCloexecFn = dupCloexec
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
//
// An error means the duplicate could not be made, so Divert will refuse and
// fd 2 stays on the terminal. The caller should say so on stderr: it cannot
// be retried later, once other goroutines run.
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
	fd, err := dupCloexecFn(stderrFD)
	if err != nil {
		return fmt.Errorf("duplicating stderr: %w", err)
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
// more than once (later calls return the first call's result), and is safe
// to defer. Call it even when err is non-nil: on error it is usually a
// no-op, but if the error came after fd 2 was repointed and fd 2 could not
// be put back, restore returns that restore failure again.
//
// restore returns an error when fd 2 could not be put back. fd 2 then still
// points at os.DevNull, so the crash-output copy on the duplicate is kept:
// a later fatal crash stays visible. os.Stderr writes are unaffected either
// way, since os.Stderr is the duplicate, so the caller can report the error
// there; it must not exec itself in place, as the new image would inherit
// /dev/null as fd 2.
//
// Crash output: the runtime has no getter for debug.SetCrashOutput, so this
// package owns the process-wide setting. Divert sets it to the duplicate and
// restore clears it again (the runtime default). TestOnlyForkstderrSetsCrashOutput
// fails if any other non-test code in the module calls SetCrashOutput. A fatal
// crash of any goroutine while diverted does print on the terminal over the
// TUI; that is on purpose: the process is dying and the crash must be seen.
func Divert() (restore func() error, err error) {
	return divertTo(os.DevNull)
}

// dup2Fn is dup2; tests swap it to make restore fail.
var dup2Fn = dup2

// closeSinkFn closes divertTo's handle on the sink; tests swap it to make
// the close fail.
var closeSinkFn = (*os.File).Close

// divertTo points fd 2 at sinkPath. It is split from Divert so tests can
// use a file as the sink.
//
// The sink is opened write-only on purpose: fd 2 becomes a duplicate of it,
// and a read-only fd 2 would make every write to fd 2 (fork children, C
// code, runtime prints) fail with EBADF instead of being dropped. Since the
// handle is writable, its Close error is checked like any other write path.
//
// Divert is all or nothing: on error fd 2 is the original stderr again,
// with one exception. If the sink's close fails after fd 2 was repointed,
// divertTo undoes the divert; if that undo itself fails, it returns the
// restore func (still diverted, crash-output copy kept) along with the
// error, so the caller must still call restore, as it always may.
func divertTo(sinkPath string) (func() error, error) {
	noop := func() error { return nil }
	if saved == nil {
		return noop, ErrNotPrepared
	}
	// #nosec G304 -- sinkPath is os.DevNull, or a test's temp file.
	sink, err := os.OpenFile(sinkPath, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return noop, fmt.Errorf("opening %s for fd 2: %w", sinkPath, err)
	}
	// fail closes the sink on an early error and reports both errors.
	fail := func(err error) (func() error, error) {
		if cerr := closeSinkFn(sink); cerr != nil {
			err = errors.Join(err, fmt.Errorf("closing %s: %w", sinkPath, cerr))
		}
		return noop, err
	}

	// The runtime writes fatal crash output to fd 2; send a copy to the
	// original fd 2 so a crash stays visible. Without that copy, diverting
	// would hide crashes, so give up instead.
	if err := setCrashOutput(saved, debug.CrashOptions{}); err != nil {
		return fail(fmt.Errorf("copying crash output to the original stderr: %w", err))
	}
	if err := setFD2(int(sink.Fd())); err != nil { // #nosec G115 -- small fd
		_ = setCrashOutput(nil, debug.CrashOptions{})
		return fail(fmt.Errorf("pointing fd 2 at %s: %w", sinkPath, err))
	}
	restore := sync.OnceValue(func() error {
		if err := setFD2(int(saved.Fd())); err != nil { // #nosec G115 -- small fd
			// fd 2 is still the sink: keep the crash-output copy.
			return fmt.Errorf("restoring fd 2 to the original stderr: %w", err)
		}
		// Clearing never fails: SetCrashOutput(nil) only drops the copy.
		_ = setCrashOutput(nil, debug.CrashOptions{})
		return nil
	})
	// fd 2 now holds its own reference to the sink; drop ours.
	if err := closeSinkFn(sink); err != nil {
		closeErr := fmt.Errorf("closing %s after pointing fd 2 at it: %w", sinkPath, err)
		if rerr := restore(); rerr != nil {
			return restore, errors.Join(closeErr, rerr)
		}
		return noop, closeErr
	}
	return restore, nil
}

// setFD2 points fd 2 at fd while holding syscall.ForkLock, so no fork or
// exec runs in the middle of the swap. dup2 can fail with EINTR on some
// systems; that is retried.
//
// syscall.ForkLock is declared on every GOOS, Windows included
// ($GOROOT/src/syscall/exec_windows.go: "var ForkLock sync.RWMutex"), so
// this file needs no build tag. On non-unix systems dup2 and dupCloexec are
// stubs (fd_other.go), so Divert never reaches this; agent-deck only calls
// the package on macOS anyway.
func setFD2(fd int) error {
	syscall.ForkLock.Lock()
	defer syscall.ForkLock.Unlock()
	var err error
	for i := 0; i < 8; i++ {
		if err = dup2Fn(fd, stderrFD); !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
	return err
}
