package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/obs/fleet"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/trace"
)

const fleetTitleFixture = "FLEET-TITLE-PRIVATE-5e7d"

// The binary runs with AGENTDECK_PROFILE set by runAgentDeck, so every
// call passes -p default, the profile seeded here.

// seedFleetProfile saves one live session with a private title in a temp
// HOME's default profile and returns its profile dir.
func seedFleetProfile(t *testing.T, home string) string {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("AGENTDECK_PROFILE", "")
	// The same XDG dirs runAgentDeck gives the binary.
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	project := filepath.Join(home, "src", "proj")
	require.NoError(t, os.MkdirAll(project, 0o700))
	storage, err := session.NewStorageWithProfile("default")
	require.NoError(t, err)
	inst := &session.Instance{ID: "fleet-live", Title: fleetTitleFixture, Tool: "claude", ProjectPath: project,
		GroupPath: "work", Status: session.StatusIdle, CreatedAt: time.Now()}
	instances := []*session.Instance{inst}
	require.NoError(t, storage.SaveWithGroups(instances, session.NewGroupTreeWithGroups(instances, nil)))
	storage.Close()
	dir, err := session.GetProfileDir("default")
	require.NoError(t, err)
	return dir
}

// `stats collect` probes, prunes and writes <profile>/obs/snapshot.json
// (0600, schema v1) without the session title by default; --print also
// writes the same snapshot to stdout.
func TestStatsCollectWritesPrivateSnapshot(t *testing.T) {
	home := t.TempDir()
	profileDir := seedFleetProfile(t, home)

	stdout, stderr, code := runAgentDeck(t, home, "-p", "default", "stats", "collect")
	require.Equal(t, 0, code, "stdout=%s stderr=%s", stdout, stderr)
	require.NotContains(t, stdout+stderr, fleetTitleFixture)

	path := filepath.Join(profileDir, "obs", "snapshot.json")
	info, err := os.Stat(path)
	require.NoError(t, err, "stats collect wrote no snapshot")
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NotContains(t, string(data), fleetTitleFixture)
	require.NotContains(t, string(data), home, "snapshot carries a full path")
	snap, err := fleet.ParseSnapshot(data)
	require.NoError(t, err)
	require.False(t, snap.TitlesIncluded)
	require.NotNil(t, snap.Collect)
	require.True(t, snap.Collect.SecurityProbed)
	require.Len(t, snap.Sessions, 1)
	require.Equal(t, "fleet-live", snap.Sessions[0].ID)
	require.Equal(t, "~/src/proj", snap.Sessions[0].Project)
	_, err = os.Stat(trace.DBPath(profileDir))
	require.NoError(t, err, "collect stores the security run in trace.db")

	stdout, stderr, code = runAgentDeck(t, home, "-p", "default", "stats", "collect", "--print")
	require.Equal(t, 0, code, "stderr=%s", stderr)
	printed, err := fleet.ParseSnapshot([]byte(stdout))
	require.NoError(t, err, stdout)
	require.Equal(t, snap.Box, printed.Box)
	require.NotContains(t, stdout, fleetTitleFixture)
}

// [observability] snapshot_titles = true carries the title.
func TestStatsCollectSnapshotTitlesOptIn(t *testing.T) {
	home := t.TempDir()
	profileDir := seedFleetProfile(t, home)
	cfgPath, err := session.GetUserConfigPath()
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(cfgPath), 0o700))
	require.NoError(t, os.WriteFile(cfgPath, []byte("[observability]\nsnapshot_titles = true\n"), 0o600))

	_, stderr, code := runAgentDeck(t, home, "-p", "default", "stats", "collect")
	require.Equal(t, 0, code, "stderr=%s", stderr)
	snap, err := fleet.ReadSnapshot(filepath.Join(profileDir, "obs", "snapshot.json"))
	require.NoError(t, err)
	require.True(t, snap.TitlesIncluded)
	require.Equal(t, fleetTitleFixture, snap.Sessions[0].Title)
}

func writeFleetFixture(t *testing.T, dir, box string, takenAt time.Time, high bool) {
	t.Helper()
	s := &fleet.Snapshot{Schema: fleet.SnapshotSchemaV1, Box: box, Profile: "default", TakenAt: takenAt,
		Sessions: []fleet.SnapshotSession{{ID: box + "-1", Tool: "codex", Status: "running", Project: "~/src/x",
			Usage: fleet.Usage{Known: true, Today: &fleet.Tokens{Input: 7}, Last7: &fleet.Tokens{Input: 70, CostMicrodollars: 700}}}},
		Totals: fleet.SnapshotTotals{Sessions: 1, WithUsage: 1,
			Usage: fleet.Usage{Known: true, Today: &fleet.Tokens{Input: 7}, Last7: &fleet.Tokens{Input: 70, CostMicrodollars: 700}}}}
	if high {
		s.Security = &fleet.SnapshotSecurity{High: 1, Unsafe: []fleet.Signal{{Kind: "ssh_key", Severity: "high", Change: "new", FirstSeen: takenAt, LastSeen: takenAt}}}
	}
	data, err := json.Marshal(s)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, box+".json"), data, 0o600))
}

// `stats --fleet --from DIR` merges the local box with every snapshot in
// DIR, flags the old one stale and puts the unsafe signal at the top;
// `stats --fleet` alone reads <profile>/obs/fleet.
func TestStatsFleetCLI(t *testing.T) {
	home := t.TempDir()
	profileDir := seedFleetProfile(t, home)
	from := filepath.Join(home, "snaps")
	now := time.Now().UTC()
	writeFleetFixture(t, from, "remote-fresh", now.Add(-2*time.Minute), true)
	writeFleetFixture(t, from, "remote-old", now.Add(-2*time.Hour), false)

	stdout, stderr, code := runAgentDeck(t, home, "-p", "default", "stats", "--fleet", "--from", from, "--json")
	require.Equal(t, 0, code, "stderr=%s", stderr)
	require.NotContains(t, stdout, fleetTitleFixture)
	var v fleet.View
	require.NoError(t, json.Unmarshal([]byte(stdout), &v), stdout)
	require.Equal(t, fleet.ViewSchemaV1, v.Schema)
	require.Equal(t, 3, v.Totals.Boxes, stdout)
	require.Equal(t, 1, v.Totals.StaleBoxes)
	require.Len(t, v.Unsafe, 1)
	require.Equal(t, "remote-fresh", v.Unsafe[0].Box)
	local := 0
	for _, b := range v.Boxes {
		if b.Local {
			local++
		}
	}
	require.Equal(t, 1, local, "the local box is merged in")

	stdout, stderr, code = runAgentDeck(t, home, "-p", "default", "stats", "--fleet", "--from", from)
	require.Equal(t, 0, code, "stderr=%s", stderr)
	require.Less(t, strings.Index(stdout, "UNSAFE"), strings.Index(stdout, "remote-old"))
	require.Contains(t, stdout, "stale")

	writeFleetFixture(t, filepath.Join(profileDir, "obs", "fleet"), "cached-box", now.Add(-time.Minute), false)
	stdout, stderr, code = runAgentDeck(t, home, "-p", "default", "stats", "--fleet", "--json")
	require.Equal(t, 0, code, "stderr=%s", stderr)
	require.NoError(t, json.Unmarshal([]byte(stdout), &v), stdout)
	require.Equal(t, 2, v.Totals.Boxes, stdout)

	_, _, code = runAgentDeck(t, home, "-p", "default", "stats", "--from", from)
	require.Equal(t, 2, code, "--from without --fleet must be a usage error")
}
