//go:build unix

package forkstderr

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
	}
	os.Exit(3)
}

// helperForkChild diverts fd 2, then starts a child that writes to the fd 2
// it inherits (the state a libmalloc fork-child handler writes in, #3412),
// restores fd 2 and writes once more.
func helperForkChild(sink string) {
	restore, err := divertTo(sink)
	if err != nil {
		os.Exit(4)
	}
	_, _ = syscall.Write(stderrFD, []byte("raw-after-divert\n"))
	_, _ = os.Stderr.WriteString("os-stderr-while-diverted\n")
	// A child given os.Stderr explicitly (tmux attach, the updater) keeps
	// the original stderr.
	c := exec.Command("/bin/sh", "-c", "echo explicit-child-line >&2")
	c.Stderr = os.Stderr
	if err := c.Run(); err != nil {
		os.Exit(7)
	}
	// Files 0,1,2 are inherited as is: fd 2 of the child is this process's
	// fd 2, like a fork child before exec.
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
	if _, err := divertTo(sink); err != nil {
		os.Exit(4)
	}
	panic("forkstderr-crash-3412")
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

// With fd 2 not on a terminal (here a pipe or file from the test runner),
// Divert must change nothing.
func TestDivert_NoTerminalIsNoop(t *testing.T) {
	if term.IsTerminal(stderrFD) {
		t.Skip("stderr is a terminal here; the helper tests cover the diverting path")
	}
	before, err := os.Stderr.Stat()
	require.NoError(t, err)
	restore, err := Divert()
	require.NoError(t, err)
	require.NotNil(t, restore)
	after, err := os.Stderr.Stat()
	require.NoError(t, err)
	restore()
	assert.True(t, os.SameFile(before, after), "Divert changed fd 2 while it was not a terminal")
}
