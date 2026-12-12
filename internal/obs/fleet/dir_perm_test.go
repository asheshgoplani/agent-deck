package fleet_test

import (
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/obs/fleet"
)

// The fleet directory is trusted only when no one else can change it: in a
// directory group or others can write, another user could delete, rename
// or link files and make a box vanish from the view. Such a directory is
// refused as a whole (bad_permissions), like a symlinked one; one that is
// only readable by others is fine.
func TestLoadDirRefusesDirOthersCanWrite(t *testing.T) {
	for _, mode := range []os.FileMode{0o770, 0o730, 0o703, 0o777} {
		dir := t.TempDir()
		writeSnap(t, dir, "boxb.json", boxSnapshot("boxb", testNow.Add(-time.Minute), 1, true))
		require.NoError(t, os.Chmod(dir, mode))
		_, _, err := fleet.LoadDir(dir)
		require.Errorf(t, err, "mode %o", mode)
		require.Equal(t, fleet.ReasonBadPermissions, reasonOf(t, err))
	}
	dir := t.TempDir()
	writeSnap(t, dir, "boxb.json", boxSnapshot("boxb", testNow.Add(-time.Minute), 1, true))
	require.NoError(t, os.Chmod(dir, 0o755))
	snaps, _, err := fleet.LoadDir(dir)
	require.NoError(t, err)
	require.Len(t, snaps, 1)
}
