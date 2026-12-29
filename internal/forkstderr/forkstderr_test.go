//go:build unix

package forkstderr

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/term"
)

// The helper modes run in a child test process, because they repoint the
// process's fd 2 and the parent's fd 2 belongs to the test runner.
const helperModeEnv = "FORKSTDERR_HELPER_MODE"

const sinkEnv = "FORKSTDERR_HELPER_SINK"

func TestMain(m *testing.M) {
	switch os.Getenv(helperModeEnv) {
	case "":
		os.Exit(m.Run())
	case "fork-child":
		helperForkChild(os.Getenv(sinkEnv))
	case "crash":
		helperCrash(os.Getenv(sinkEnv))
	case "crash-output-fails":
		helperCrashOutputFails(os.Getenv(sinkEnv))
	case "unprepared":
		helperUnprepared(os.Getenv(sinkEnv))
	case "concurrent":
		helperConcurrent(os.Getenv(sinkEnv))
	case "restore-fails":
		helperRestoreFails(os.Getenv(sinkEnv))
	case "prepare-fails":
		helperPrepareFails(os.Getenv(sinkEnv))
	case "no-terminal":
		helperNoTerminal()
	case "close-fails":
		helperCloseFails(os.Getenv(sinkEnv))
	case "close-and-restore-fail":
		helperCloseAndRestoreFail(os.Getenv(sinkEnv))
	}
	os.Exit(3)
}

// helperForkChild diverts fd 2, then starts a child that writes to the fd 2
// it inherits (the state a libmalloc fork-child handler writes in, #3412),
// restores fd 2 and writes once more.
func helperForkChild(sink string) {
	if err := prepare(); err != nil {
		os.Exit(8)
	}
	restore, err := divertTo(sink)
	if err != nil {
		os.Exit(4)
	}
	_, _ = syscall.Write(stderrFD, []byte("raw-after-divert\n"))
	_, _ = os.Stderr.WriteString("os-stderr-while-diverted\n")
	log.Print("log-while-diverted")
	// A child given os.Stderr explicitly (tmux attach, the updater) keeps
	// the original stderr.
	c := exec.Command("/bin/sh", "-c", "echo explicit-child-line >&2")
	c.Stderr = os.Stderr
	if err := c.Run(); err != nil {
		os.Exit(7)
	}
	// Files 0,1,2 are inherited as is: fd 2 of the child is this process's
	// fd 2, like a fork child before exec. Go cannot run code in a fork
	// child before exec (that is libmalloc's C handler on macOS), so the
	// child writes after exec instead. That is the same open file: fork
	// copies the fd table, and with Files {0,1,2} forkExec dup2s each slot
	// onto itself, so the fd 2 the post-exec child writes to is exactly the
	// fd 2 a pre-exec handler would write to.
	pid, err := syscall.ForkExec("/bin/sh",
		[]string{"sh", "-c", "echo fork-child-line >&2"},
		&syscall.ProcAttr{Env: os.Environ(), Files: []uintptr{0, 1, 2}})
	if err != nil {
		os.Exit(5)
	}
	var ws syscall.WaitStatus
	if _, err := syscall.Wait4(pid, &ws, 0, nil); err != nil {
		os.Exit(6)
	}
	if err := restore(); err != nil {
		os.Exit(10)
	}
	if err := restore(); err != nil { // must be safe to call twice
		os.Exit(10)
	}
	_, _ = syscall.Write(stderrFD, []byte("raw-after-restore\n"))
	_, _ = os.Stderr.WriteString("os-stderr-after-restore\n")
	os.Exit(0)
}

// helperCrash diverts fd 2 and then dies of an unrecovered panic.
func helperCrash(sink string) {
	if err := prepare(); err != nil {
		os.Exit(8)
	}
	if _, err := divertTo(sink); err != nil {
		os.Exit(4)
	}
	panic("forkstderr-crash-3412")
}

// helperCrashOutputFails makes the crash-output setup fail: divertTo must
// return the error and leave fd 2 on the original stderr.
func helperCrashOutputFails(sink string) {
	if err := prepare(); err != nil {
		os.Exit(8)
	}
	setCrashOutput = func(*os.File, debug.CrashOptions) error { return errors.New("no crash output") }
	// The sink's close fails too: both errors must be returned.
	closeSinkFn = func(f *os.File) error { _ = f.Close(); return syscall.EIO }
	restore, err := divertTo(sink)
	if err == nil {
		os.Exit(4)
	}
	if !errors.Is(err, syscall.EIO) || !strings.Contains(err.Error(), "no crash output") {
		os.Exit(11)
	}
	_ = restore()
	_, _ = syscall.Write(stderrFD, []byte("raw-after-failed-divert\n"))
	os.Exit(0)
}

// helperUnprepared calls divertTo without prepare: os.Stderr is still fd 2,
// so diverting would silence it; divertTo must refuse.
func helperUnprepared(sink string) {
	restore, err := divertTo(sink)
	if !errors.Is(err, ErrNotPrepared) {
		os.Exit(4)
	}
	_ = restore()
	_, _ = syscall.Write(stderrFD, []byte("raw-unprepared\n"))
	_, _ = os.Stderr.WriteString("os-stderr-unprepared\n")
	os.Exit(0)
}

// helperRestoreFails makes restore's dup2 fail: restore must return the
// error (not drop it), fd 2 stays on the sink, and the crash-output copy
// must stay in place, so the crash that follows still reaches the original
// stderr.
func helperRestoreFails(sink string) {
	if err := prepare(); err != nil {
		os.Exit(8)
	}
	restore, err := divertTo(sink)
	if err != nil {
		os.Exit(4)
	}
	dup2Fn = func(int, int) error { return syscall.EBADF }
	if err := restore(); !errors.Is(err, syscall.EBADF) {
		os.Exit(11)
	}
	if err := restore(); !errors.Is(err, syscall.EBADF) {
		os.Exit(12) // later calls must report the same failure
	}
	_, _ = syscall.Write(stderrFD, []byte("raw-after-failed-restore\n"))
	_, _ = os.Stderr.WriteString("os-stderr-after-failed-restore\n")
	panic("forkstderr-crash-after-failed-restore-3412")
}

// helperPrepareFails makes the stderr duplicate fail: prepare must return
// the error, leave os.Stderr alone, and divertTo must then refuse.
func helperPrepareFails(sink string) {
	orig := os.Stderr
	dupCloexecFn = func(int) (int, error) { return -1, syscall.EMFILE }
	if err := prepare(); !errors.Is(err, syscall.EMFILE) {
		os.Exit(11)
	}
	if os.Stderr != orig || saved != nil {
		os.Exit(12)
	}
	if _, err := divertTo(sink); !errors.Is(err, ErrNotPrepared) {
		os.Exit(13)
	}
	_, _ = syscall.Write(stderrFD, []byte("raw-after-failed-prepare\n"))
	os.Exit(0)
}

// helperNoTerminal runs with fd 2 on a pipe and fresh package state:
// Prepare must not duplicate fd 2 and Divert must refuse and change nothing.
func helperNoTerminal() {
	if term.IsTerminal(stderrFD) || saved != nil {
		os.Exit(11)
	}
	before, err := os.Stderr.Stat()
	if err != nil {
		os.Exit(12)
	}
	if err := Prepare(); err != nil || saved != nil {
		os.Exit(13)
	}
	restore, err := Divert()
	if !errors.Is(err, ErrNotPrepared) || restore == nil || restore() != nil {
		os.Exit(14)
	}
	after, err := os.Stderr.Stat()
	if err != nil || !os.SameFile(before, after) {
		os.Exit(15)
	}
	_, _ = syscall.Write(stderrFD, []byte("raw-no-terminal\n"))
	os.Exit(0)
}

// helperCloseFails makes the close of divertTo's sink handle fail after fd 2
// was repointed (CodeQL go/unhandled-writable-file-close): divertTo must
// return the close error and undo the divert, so fd 2 is the original
// stderr again and restore is a no-op.
func helperCloseFails(sink string) {
	if err := prepare(); err != nil {
		os.Exit(8)
	}
	closeSinkFn = func(f *os.File) error { _ = f.Close(); return syscall.EIO }
	restore, err := divertTo(sink)
	if !errors.Is(err, syscall.EIO) {
		os.Exit(11)
	}
	if restore == nil || restore() != nil {
		os.Exit(12)
	}
	_, _ = syscall.Write(stderrFD, []byte("raw-after-failed-close\n"))
	os.Exit(0)
}

// helperCloseAndRestoreFail makes the sink close fail and then the undo's
// dup2 fail too: divertTo must return both errors and a restore that still
// reports the failure, and the crash-output copy must stay in place.
func helperCloseAndRestoreFail(sink string) {
	if err := prepare(); err != nil {
		os.Exit(8)
	}
	closeSinkFn = func(f *os.File) error {
		_ = f.Close()
		dup2Fn = func(int, int) error { return syscall.EBADF } // the undo's dup2
		return syscall.EIO
	}
	restore, err := divertTo(sink)
	if !errors.Is(err, syscall.EIO) || !errors.Is(err, syscall.EBADF) {
		os.Exit(11)
	}
	if restore == nil || !errors.Is(restore(), syscall.EBADF) {
		os.Exit(12)
	}
	_, _ = syscall.Write(stderrFD, []byte("raw-after-failed-undo\n"))
	panic("forkstderr-crash-after-failed-undo-3412")
}

const concurrentWriters, concurrentRounds = 4, 50

// helperConcurrent diverts and restores fd 2 over and over while other
// goroutines write to os.Stderr and start children given os.Stderr, the way
// the TUI's background workers may when the TUI starts or stops. Every write
// and every child must succeed and reach the original stderr.
func helperConcurrent(sink string) {
	if err := prepare(); err != nil {
		os.Exit(8)
	}
	stop := make(chan struct{})
	var wg, ranOnce sync.WaitGroup
	ranOnce.Add(concurrentWriters)
	var failed sync.Once
	fail := func() { failed.Do(func() { os.Exit(9) }) }
	for w := 0; w < concurrentWriters; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; ; i++ {
				if i > 0 {
					select {
					case <-stop:
						return
					default:
					}
				}
				if _, err := fmt.Fprintf(os.Stderr, "writer-%d-%d\n", w, i); err != nil {
					fail()
				}
				c := exec.Command("/bin/sh", "-c", "echo concurrent-child >&2")
				c.Stderr = os.Stderr
				if err := c.Run(); err != nil {
					fail()
				}
				if i == 0 {
					ranOnce.Done()
				}
			}
		}(w)
	}
	for i := 0; i < concurrentRounds; i++ {
		restore, err := divertTo(sink)
		if err != nil {
			os.Exit(4)
		}
		if restore() != nil {
			os.Exit(10)
		}
	}
	ranOnce.Wait()
	close(stop)
	wg.Wait()
	os.Exit(0)
}

func runHelper(t *testing.T, mode string) (stderr string, sink string, err error) {
	t.Helper()
	sinkPath := filepath.Join(t.TempDir(), "sink")
	require.NoError(t, os.WriteFile(sinkPath, nil, 0o600))
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), helperModeEnv+"="+mode, sinkEnv+"="+sinkPath)
	var errBuf bytes.Buffer
	cmd.Stderr = &errBuf
	err = cmd.Run()
	data, readErr := os.ReadFile(sinkPath)
	require.NoError(t, readErr)
	return errBuf.String(), string(data), err
}

// Issue #3412: while diverted, what a fork child writes to its inherited
// fd 2 must not reach the original stderr (the TUI's terminal), and after
// restore fd 2 must be the original stderr again.
func TestDivert_ForkChildStderrLeavesTerminal(t *testing.T) {
	stderr, sink, err := runHelper(t, "fork-child")
	require.NoError(t, err, "helper failed; stderr:\n%s", stderr)

	assert.NotContains(t, stderr, "fork-child-line", "fork child's fd 2 output reached the original stderr")
	assert.NotContains(t, stderr, "raw-after-divert", "fd 2 still points at the original stderr")
	assert.Contains(t, sink, "fork-child-line")
	assert.Contains(t, sink, "raw-after-divert")

	assert.Contains(t, stderr, "os-stderr-while-diverted", "os.Stderr lost the original stderr while diverted")
	assert.Contains(t, stderr, "log-while-diverted", "the standard logger lost the original stderr while diverted")
	assert.NotContains(t, sink, "log-while-diverted")
	assert.Contains(t, stderr, "explicit-child-line", "a child given os.Stderr lost the original stderr")
	assert.NotContains(t, sink, "os-stderr-while-diverted")

	assert.Contains(t, stderr, "raw-after-restore", "restore did not put fd 2 back")
	assert.NotContains(t, sink, "raw-after-restore")
	assert.Contains(t, stderr, "os-stderr-after-restore", "restore did not put os.Stderr back")
}

// A fatal crash while fd 2 is diverted must still reach the original stderr.
func TestDivert_CrashOutputStillReachesStderr(t *testing.T) {
	stderr, _, err := runHelper(t, "crash")
	require.Error(t, err, "helper was expected to crash")
	assert.True(t, strings.Contains(stderr, "forkstderr-crash-3412"),
		"crash output lost while fd 2 was diverted; stderr:\n%s", stderr)
}

// If the crash-output copy cannot be set up, diverting would hide a fatal
// crash, so divertTo must fail and leave fd 2 alone.
func TestDivert_CrashOutputSetupFailureLeavesFD2(t *testing.T) {
	stderr, sink, err := runHelper(t, "crash-output-fails")
	require.NoError(t, err, "helper failed; stderr:\n%s", stderr)
	assert.Contains(t, stderr, "raw-after-failed-divert", "fd 2 was diverted although crash output was not set up")
	assert.NotContains(t, sink, "raw-after-failed-divert")
}

// Without prepare, os.Stderr is still fd 2: diverting would silence every Go
// write to os.Stderr, so divertTo must refuse and change nothing.
func TestDivert_RefusesWithoutPrepare(t *testing.T) {
	stderr, sink, err := runHelper(t, "unprepared")
	require.NoError(t, err, "helper failed; stderr:\n%s", stderr)
	assert.Contains(t, stderr, "raw-unprepared")
	assert.Contains(t, stderr, "os-stderr-unprepared")
	assert.Empty(t, sink)
}

// Diverting and restoring must not break concurrent os.Stderr writers or
// children started with os.Stderr: os.Stderr is never reassigned or closed
// after prepare, and fd 2 only changes under syscall.ForkLock.
func TestDivert_ConcurrentWritersAndChildren(t *testing.T) {
	stderr, sink, err := runHelper(t, "concurrent")
	require.NoError(t, err, "helper failed (exit 9: a write or child failed); stderr tail:\n%s", tail(stderr))
	assert.Contains(t, stderr, "writer-0-0")
	assert.Contains(t, stderr, "concurrent-child")
	assert.NotContains(t, sink, "writer-", "an os.Stderr write went to the sink")
	assert.NotContains(t, sink, "concurrent-child", "a child given os.Stderr wrote to the sink")
}

func tail(s string) string {
	if len(s) > 2000 {
		return s[len(s)-2000:]
	}
	return s
}

// With fd 2 not on a terminal, Prepare and Divert must change nothing. The
// check runs in a child test process whose fd 2 is always a pipe and whose
// package state is fresh, so it neither skips on a terminal nor depends on
// what other tests did to the package globals.
func TestDivert_NoTerminalIsNoop(t *testing.T) {
	stderr, sink, err := runHelper(t, "no-terminal")
	require.NoError(t, err, "helper failed; stderr:\n%s", stderr)
	assert.Contains(t, stderr, "raw-no-terminal")
	assert.Empty(t, sink)
}

// #3412 review: a failed restore must be returned, and while fd 2 is still
// diverted a fatal crash must still reach the original stderr.
func TestDivert_RestoreFailureIsReportedAndKeepsCrashOutput(t *testing.T) {
	stderr, sink, err := runHelper(t, "restore-fails")
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr)
	require.Equal(t, 2, exitErr.ExitCode(), "helper was expected to die of the panic (exit 2); stderr:\n%s", stderr)
	assert.Contains(t, sink, "raw-after-failed-restore", "fd 2 should still be on the sink after a failed restore")
	assert.Contains(t, stderr, "os-stderr-after-failed-restore")
	assert.Contains(t, stderr, "forkstderr-crash-after-failed-restore-3412",
		"a failed restore dropped the crash-output copy; the crash was hidden")
}

// CodeQL go/unhandled-writable-file-close: when closing the sink handle
// fails after fd 2 was repointed, divertTo must return the error and put
// fd 2 back, so a failed Divert never leaves fd 2 diverted.
func TestDivert_SinkCloseFailureIsReturnedAndUndone(t *testing.T) {
	stderr, sink, err := runHelper(t, "close-fails")
	require.NoError(t, err, "helper failed; stderr:\n%s", stderr)
	assert.Contains(t, stderr, "raw-after-failed-close", "fd 2 left diverted after the sink close failed")
	assert.NotContains(t, sink, "raw-after-failed-close")
}

// If the undo after a failed sink close cannot put fd 2 back either, both
// errors are returned, restore keeps reporting the failure, and a fatal
// crash still reaches the original stderr.
func TestDivert_SinkCloseAndUndoFailureKeepsCrashOutput(t *testing.T) {
	stderr, sink, err := runHelper(t, "close-and-restore-fail")
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr)
	require.Equal(t, 2, exitErr.ExitCode(), "helper was expected to die of the panic (exit 2); stderr:\n%s", stderr)
	assert.Contains(t, sink, "raw-after-failed-undo")
	assert.Contains(t, stderr, "forkstderr-crash-after-failed-undo-3412",
		"the crash-output copy was dropped while fd 2 stayed diverted")
}

// #3412 review: a failed duplicate must be returned (so main can warn) and
// must leave stderr untouched.
func TestPrepare_FailureIsReturnedAndLeavesStderr(t *testing.T) {
	stderr, sink, err := runHelper(t, "prepare-fails")
	require.NoError(t, err, "helper failed; stderr:\n%s", stderr)
	assert.Contains(t, stderr, "raw-after-failed-prepare")
	assert.Empty(t, sink)
}

// The runtime has no getter for debug.SetCrashOutput, so restore clears it
// to the default instead of putting a previous value back. That is only
// correct while this package is the one non-test caller in the module; this
// test fails as soon as another one appears (#3412 review).
func TestOnlyForkstderrSetsCrashOutput(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(root, "go.mod"))
	require.NoError(t, err, "module root not found at %s", root)
	self := filepath.Join(root, "internal", "forkstderr")
	var offenders []string
	err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor" || name == "testdata") {
				return filepath.SkipDir
			}
			if path == self {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path) // #nosec G304,G122 -- walking the module's own sources
		if err != nil {
			return err
		}
		if bytes.Contains(data, []byte("SetCrashOutput(")) {
			offenders = append(offenders, path)
		}
		return nil
	})
	require.NoError(t, err)
	assert.Empty(t, offenders, "only internal/forkstderr may call debug.SetCrashOutput; restore resets it to the default")
}
