package tmux

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A probe that cannot answer must not be able to hang the caller. This is the
// shape measured on 2026-11-30: `ps` blocked in /proc on a task in
// uninterruptible sleep, and `session remove` waited on it forever because the
// call had no deadline.
func TestProcProbeOutput_TimesOutInsteadOfBlocking(t *testing.T) {
	dir := t.TempDir()
	// exec so the killed process is the sleep itself and no grandchild keeps
	// the stdio pipe open past the context deadline.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ps"),
		[]byte("#!/bin/sh\nexec sleep 30\n"), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	stopAllEscalations()
	previous := procProbeTimeout
	procProbeTimeout = 150 * time.Millisecond
	t.Cleanup(func() { procProbeTimeout = previous })

	start := time.Now()
	_, err := procProbeOutput("ps", "-eo", "pid=,ppid=,comm=")
	elapsed := time.Since(start)

	require.Error(t, err, "a probe that never answers must report an error, not hang")
	assert.True(t, errors.Is(err, errProbeTimeout), "a timeout must be distinguishable from \"no such process\"")
	assert.Less(t, elapsed, 5*time.Second,
		"probe must return within the bound plus WaitDelay, took %s", elapsed)
}
