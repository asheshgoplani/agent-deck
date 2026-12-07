package fleet_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/obs/fleet"
)

// A fleet file is <box>.json. One that names another box inside must not
// stand in for it: a newer evil.json claiming boxb would otherwise replace
// boxb's record and hide its unsafe signal. It is refused with a fixed
// reason and boxb's own file still counts.
func TestFleetFileMustMatchItsBox(t *testing.T) {
	dir := t.TempDir()
	writeSnap(t, dir, "boxb.json", boxSnapshot("boxb", testNow.Add(-5*time.Minute), 1, true))
	writeSnap(t, dir, "evil.json", boxSnapshot("boxb", testNow.Add(-4*time.Minute), 1, false))

	snaps, problems, err := fleet.LoadDir(dir)
	require.NoError(t, err)
	require.Len(t, snaps, 1, "only boxb.json is boxb")
	require.Equal(t, []fleet.LoadProblem{{File: "evil.json", Reason: fleet.ReasonBoxMismatch}}, problems)

	v := fleet.Merge(nil, snaps, problems, testNow, 0)
	require.Len(t, v.Unsafe, 1, "boxb's unsafe signal is still shown")
	require.Contains(t, fleet.RejectReasons(), fleet.ReasonBoxMismatch)
}
