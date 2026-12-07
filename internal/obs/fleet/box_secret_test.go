package fleet_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/obs/fleet"
)

// A box name is shown in every form of stats --fleet, so like every other
// text field it must not be secret-shaped: a snapshot whose box the trace
// scrubber would redact is refused, and BoxName never produces one for
// the local box.
func TestBoxNameIsNeverSecretShaped(t *testing.T) {
	for _, secret := range []string{secretGH, secretAnt, secretAWS} {
		m := validSnapshotMap()
		m["box"] = secret
		data, err := json.Marshal(m)
		require.NoError(t, err)
		_, err = fleet.ParseSnapshot(data)
		require.Errorf(t, err, "box %q", secret)
		require.Equal(t, fleet.ReasonBadBox, err.(*fleet.RejectError).Reason)

		require.Equal(t, "local", fleet.BoxName(secret))
	}

	// A fleet file named after a secret is listed, but not by its name.
	dir := t.TempDir()
	writeSnap(t, dir, secretGH+".json", boxSnapshot("boxa", testNow, 1, false))
	_, problems, err := fleet.LoadDir(dir)
	require.NoError(t, err)
	require.Equal(t, []fleet.LoadProblem{{File: fleet.InvalidFileName, Reason: fleet.ReasonBoxMismatch}}, problems)
}
