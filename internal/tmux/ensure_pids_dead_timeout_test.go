package tmux

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A probe that cannot answer is not evidence that the process is gone. If
// EnsurePIDsDead treated the timeout as "not ours", it would drop a live pid
// and return success — the exact silent-survivor failure the package exists to
// prevent.
func TestEnsurePIDsDead_ProbeTimeoutIsUnverifiedAndUnsignalled(t *testing.T) {
	cmd := exec.Command("/bin/sleep", "30")
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	})

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ps"),
		[]byte("#!/bin/sh\nexec sleep 30\n"), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	previous := procProbeTimeout
	procProbeTimeout = 100 * time.Millisecond
	t.Cleanup(func() { procProbeTimeout = previous })

	err := EnsurePIDsDead([]int{cmd.Process.Pid}, 400*time.Millisecond)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "death unverified",
		"a timed-out probe must not be reported as a successful reap")
	assert.NoError(t, cmd.Process.Signal(syscall.Signal(0)),
		"nothing may be signalled on the strength of an unanswered probe")
}
