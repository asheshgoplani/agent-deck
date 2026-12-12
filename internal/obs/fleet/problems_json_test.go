package fleet_test

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/obs/fleet"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
)

// The fleet JSON always has a problems array, [] when every snapshot was
// readable, like unsafe[] (docs/reference/obs-fleet.md lists problems[]).
func TestFleetJSONProblemsIsEmptyArray(t *testing.T) {
	local := boxSnapshot("boxa", testNow.Add(-time.Minute), 1, false)
	for name, problems := range map[string][]fleet.LoadProblem{"nil": nil, "empty": {}} {
		v := fleet.Merge(local, nil, problems, testNow, fleet.DefaultStaleAfter)
		var buf bytes.Buffer
		require.NoError(t, fleet.Render(&buf, v, stats.FormatJSON))
		var raw map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(buf.Bytes(), &raw), buf.String())
		got, ok := raw["problems"]
		require.True(t, ok, "%s: fleet JSON has no problems field: %s", name, buf.String())
		require.JSONEq(t, `[]`, string(got), name)
	}
}
