package fleet_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/obs/fleet"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
)

const promptProse = "please refactor the billing module and keep the tests"

// A snapshot file comes from another box (or anyone who can write the
// fleet directory). Strings in metadata fields that do not look like
// metadata (prose, control bytes, long text) are replaced on import, so
// they never reach `stats --fleet` in any format, --json included.
func TestParseSnapshotSanitizesImportedStrings(t *testing.T) {
	raw := map[string]any{
		"schema":          fleet.SnapshotSchemaV1,
		"box":             "boxz",
		"profile":         promptProse,
		"taken_at":        testNow.Format("2006-01-02T15:04:05Z"),
		"titles_included": false,
		"collect":         map[string]any{"problems": []string{"security", promptProse}},
		"sessions": []map[string]any{{
			"id": "s-1", "tool": promptProse, "status": "running", "substate": promptProse,
			"account": promptProse, "billing": "estimate", "project": "~/src/api\x1b[31m",
			"title": promptProse, "group": promptProse, "branch": promptProse,
			"links":  []map[string]any{{"kind": "pr", "repo": promptProse, "number": 1}},
			"errors": []map[string]any{{"kind": promptProse, "count": 1}},
		}},
		"totals": map[string]any{"sessions": 1, "by_status": []map[string]any{{"status": promptProse, "sessions": 1}}},
		"security": map[string]any{"high": 1, "unsafe": []map[string]any{
			{"kind": promptProse, "severity": "high", "change": promptProse},
			{"kind": "listen_port", "severity": promptProse, "change": "new"},
		}},
	}
	data, err := json.Marshal(raw)
	require.NoError(t, err)
	snap, err := fleet.ParseSnapshot(data)
	require.NoError(t, err)

	all, err := json.Marshal(snap)
	require.NoError(t, err)
	require.NotContains(t, string(all), "refactor", "prose survived the import")
	require.NotContains(t, string(all), "\x1b")
	require.Equal(t, []string{"security"}, snap.Collect.Problems)
	s := snap.Sessions[0]
	require.Equal(t, "s-1", s.ID)
	require.Equal(t, "running", s.Status)
	require.Equal(t, "estimate", s.Billing)
	require.Equal(t, "~/src/api[31m", s.Project)
	require.Empty(t, s.Title, "titles_included is false")
	require.Empty(t, s.Group)
	require.Empty(t, s.Branch)
	require.Equal(t, "pr", s.Links[0].Kind)
	require.Equal(t, "listen_port", snap.Security.Unsafe[1].Kind)

	v := fleet.Merge(nil, []*fleet.Snapshot{snap}, nil, testNow, fleet.DefaultStaleAfter)
	for _, f := range []stats.Format{stats.FormatJSON, stats.FormatText, stats.FormatMarkdown} {
		var buf bytes.Buffer
		require.NoError(t, fleet.Render(&buf, v, f))
		require.NotContainsf(t, buf.String(), "refactor", "format %v", f)
	}
}

// With titles_included the owner_redacted fields are kept, but scrubbed
// again on import and cut to a bounded length.
func TestParseSnapshotRescrubsTitles(t *testing.T) {
	long := strings.Repeat("x", 4000)
	raw := `{"schema":"agent-deck.snapshot/v1","box":"boxz","taken_at":"2026-12-06T12:00:00Z","titles_included":true,` +
		`"sessions":[{"id":"s-1","title":"fix ` + secretKey + `","group":"` + long + `","branch":"main"}]}`
	snap, err := fleet.ParseSnapshot([]byte(raw))
	require.NoError(t, err)
	s := snap.Sessions[0]
	require.Contains(t, s.Title, "fix")
	require.NotContains(t, s.Title, secretKey)
	require.LessOrEqual(t, len(s.Group), 256)
	require.Equal(t, "main", s.Branch)
}

// The local snapshot gets the same treatment: an odd value in the report
// never reaches snapshot.json either.
func TestFromReportSanitizesMetadata(t *testing.T) {
	r := fixtureReport()
	r.Sessions[0].Substate = promptProse
	r.Status.Counts[0].Status = promptProse
	snap := fleet.FromReport(r, fleet.Options{})
	data, err := json.Marshal(snap)
	require.NoError(t, err)
	require.NotContains(t, string(data), "refactor")
	require.Equal(t, "claude", snap.Sessions[0].Tool)
}
