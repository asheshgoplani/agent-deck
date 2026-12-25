package session

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// A sandbox can write to its own hooks folder. A link left there in place of the
// lock must not make agent-deck create a file somewhere else.
func TestAcquireHermesHookLocks_DoesNotFollowLink(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	const id = "locklink"
	dir := hermesHookScope(id, true)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	target := filepath.Join(t.TempDir(), "created")
	require.NoError(t, os.Symlink(target, filepath.Join(dir, id+".lock")))

	locks, err := acquireHermesHookLocks(id)
	if err == nil {
		locks.release()
	}
	require.Error(t, err)
	require.NoFileExists(t, target)
}
