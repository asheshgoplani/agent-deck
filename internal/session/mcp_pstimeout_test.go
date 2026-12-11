package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// discoverMCPChildrenFromPaneTree runs inside KillAndWait. Its `ps` snapshot
// must not be able to hang a delete: on 2026-11-30 a blocked /proc read left
// `agent-deck session remove` waiting forever on exactly this exec.
func TestPSPaneProcessTable_TimesOutInsteadOfBlocking(t *testing.T) {
	dir := t.TempDir()
	// exec so the killed process is the sleep itself; no grandchild can hold
	// the stdio pipe open past the context deadline.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ps"),
		[]byte("#!/bin/sh\nexec sleep 30\n"), 0o755))
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	previous := psSnapshotTimeout
	psSnapshotTimeout = 150 * time.Millisecond
	t.Cleanup(func() { psSnapshotTimeout = previous })

	start := time.Now()
	_, err := psPaneProcessTable()
	elapsed := time.Since(start)

	require.Error(t, err, "a probe that never answers must report an error, not hang")
	assert.Less(t, elapsed, 5*time.Second,
		"snapshot must return within the bound plus WaitDelay, took %s", elapsed)
}
