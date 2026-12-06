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
	restore()
	restore() // must be safe to call twice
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
	restore, err := divertTo(sink)
	if err == nil {
		os.Exit(4)
	}
	restore()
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
	restore()
	_, _ = syscall.Write(stderrFD, []byte("raw-unprepared\n"))
	_, _ = os.Stderr.WriteString("os-stderr-unprepared\n")
	os.Exit(0)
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
	var wg sync.WaitGroup
	var failed sync.Once
	fail := func() { failed.Do(func() { os.Exit(9) }) }
	for w := 0; w < concurrentWriters; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := fmt.Fprintf(os.Stderr, "writer-%d-%d\n", w, i); err != nil {
					fail()
				}
				c := exec.Command("/bin/sh", "-c", "echo concurrent-child >&2")
				c.Stderr = os.Stderr
				if err := c.Run(); err != nil {
					fail()
				}
			}
		}(w)
	}
	for i := 0; i < concurrentRounds; i++ {
		restore, err := divertTo(sink)
		if err != nil {
			os.Exit(4)
		}
		restore()
	}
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

// With fd 2 not on a terminal (here a pipe or file from the test runner),
// Divert must change nothing.
func TestDivert_NoTerminalIsNoop(t *testing.T) {
	if term.IsTerminal(stderrFD) {
		t.Skip("stderr is a terminal here; the helper tests cover the diverting path")
	}
	before, err := os.Stderr.Stat()
	require.NoError(t, err)
	require.NoError(t, Prepare())
	require.Nil(t, saved, "Prepare duplicated fd 2 although it is not a terminal")
	restore, err := Divert()
	require.ErrorIs(t, err, ErrNotPrepared)
	require.NotNil(t, restore)
	after, err := os.Stderr.Stat()
	require.NoError(t, err)
	restore()
	assert.True(t, os.SameFile(before, after), "Divert changed fd 2 while it was not a terminal")
}
