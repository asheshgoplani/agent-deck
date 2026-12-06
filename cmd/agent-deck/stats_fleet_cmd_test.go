package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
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

	// trace.db already exists (an earlier `stats security` or scan), so
	// collect probes security into it.
	st, err := trace.Open(trace.DBPath(profileDir))
	require.NoError(t, err)
	require.NoError(t, st.Close())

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

// There is no opt-in to put titles, groups or branches into the snapshot:
// the [observability] snapshot_titles key is gone.
func TestObservabilityHasNoSnapshotTitlesKey(t *testing.T) {
	rt := reflect.TypeOf(session.ObservabilitySettings{})
	for i := 0; i < rt.NumField(); i++ {
		tag, _, _ := strings.Cut(rt.Field(i).Tag.Get("toml"), ",")
		require.NotEqual(t, "snapshot_titles", tag, "field %s", rt.Field(i).Name)
	}
}

// "Is anything unsafe" is a core ask: on a box with no supported
// transcript and no trace.db yet, stats collect still runs the security
// probe and stores its run, creating trace.db 0600 in the 0700 obs dir.
// Only the transcript link/error scan is skipped.
func TestStatsCollectAlwaysProbesSecurity(t *testing.T) {
	home := t.TempDir()
	profileDir := seedFleetProfile(t, home)
	stdout, stderr, code := runAgentDeck(t, home, "-p", "default", "stats", "collect")
	require.Equal(t, 0, code, "stdout=%s stderr=%s", stdout, stderr)
	info, err := os.Stat(trace.DBPath(profileDir))
	require.NoError(t, err, "stats collect stored no security run")
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	data, err := os.ReadFile(filepath.Join(profileDir, "obs", "snapshot.json"))
	require.NoError(t, err)
	snap, err := fleet.ParseSnapshot(data)
	require.NoError(t, err)
	require.NotNil(t, snap.Collect)
	require.True(t, snap.Collect.SecurityProbed)
	require.Zero(t, snap.Collect.TranscriptsScanned)
	require.NotNil(t, snap.Security, "the snapshot carries no security run")
	require.NotNil(t, snap.Security.LastRunAt)
}

// The link scan opens (and so creates) trace.db only when a live session
// has a transcript of a harness the scanner supports.
func TestScanSessionLinksNoTraceDBWithoutSupportedTranscript(t *testing.T) {
	home := t.TempDir()
	profileDir := seedFleetProfile(t, home)
	transcript := filepath.Join(home, "gemini.json")
	require.NoError(t, os.WriteFile(transcript, []byte("{}"), 0o600))
	gem := &session.Instance{ID: "gem-1", Title: "g", Tool: "gemini", ProjectPath: home, Status: session.StatusIdle, CreatedAt: time.Now()}
	shell := &session.Instance{ID: "sh-1", Title: "s", Tool: "shell", ProjectPath: home, Status: session.StatusIdle, CreatedAt: time.Now()}
	old := listedTranscriptPaths
	listedTranscriptPaths = func(insts []*session.Instance) map[*session.Instance]string {
		out := map[*session.Instance]string{}
		for _, i := range insts {
			out[i] = transcript
		}
		return out
	}
	t.Cleanup(func() { listedTranscriptPaths = old })

	scanned, failed, err := scanLiveSessionLinks(context.Background(), []*session.Instance{gem, shell}, profileDir)
	require.NoError(t, err)
	require.Zero(t, scanned)
	require.Zero(t, failed)
	_, err = os.Lstat(trace.DBPath(profileDir))
	require.True(t, os.IsNotExist(err), "trace.db created with no supported transcript")
}

// When this box's record cannot be built (here: a state.db that is not a
// database), stats --fleet shows the local box as an error with a fixed
// reason and does not use the cached snapshot.json as "local".
func TestStatsFleetLocalBuildFailureNoCachedFallback(t *testing.T) {
	home := t.TempDir()
	profileDir := seedFleetProfile(t, home)
	cached := &fleet.Snapshot{Schema: fleet.SnapshotSchemaV1, Box: "cached-local", Profile: "default", TakenAt: time.Now().UTC(),
		Totals: fleet.SnapshotTotals{Sessions: 5}}
	require.NoError(t, fleet.WriteSnapshot(filepath.Join(profileDir, "obs", "snapshot.json"), cached))
	dbPath, err := session.GetDBPathForProfile("default")
	require.NoError(t, err)
	for _, p := range []string{dbPath + "-wal", dbPath + "-shm"} {
		_ = os.Truncate(p, 0)
	}
	require.NoError(t, os.WriteFile(dbPath, []byte(strings.Repeat("not a database ", 512)), 0o600))
	empty := filepath.Join(home, "empty-fleet")
	require.NoError(t, os.Mkdir(empty, 0o700))

	stdout, stderr, code := runAgentDeck(t, home, "-p", "default", "stats", "--fleet", "--from", empty, "--json")
	require.Equal(t, 0, code, "stderr=%s", stderr)
	var v fleet.View
	require.NoError(t, json.Unmarshal([]byte(stdout), &v), stdout)
	require.NotContains(t, stdout, "cached-local", "the cached snapshot stood in for the local box")
	require.Len(t, v.Boxes, 1, stdout)
	require.True(t, v.Boxes[0].Local)
	require.Equal(t, fleet.ReasonLocalBuildFailed, v.Boxes[0].Error)
	require.Equal(t, 0, v.Totals.Sessions)
}

func writeFleetFixture(t *testing.T, dir, box string, takenAt time.Time, high bool) {
	t.Helper()
	s := &fleet.Snapshot{Schema: fleet.SnapshotSchemaV1, Box: box, Profile: "default", TakenAt: takenAt,
		Sessions: []fleet.SnapshotSession{{ID: box + "-1", Tool: "codex", Status: "running", Project: "~/src/x", Billing: "estimate",
			Usage: fleet.Usage{Known: true, Today: &fleet.Tokens{Input: 7}, Last7: &fleet.Tokens{Input: 70, CostMicrodollars: 700}}}},
		Totals: fleet.SnapshotTotals{Sessions: 1, WithUsage: 1,
			Usage: fleet.Usage{Known: true, Today: &fleet.Tokens{Input: 7}, Last7: &fleet.Tokens{Input: 70, CostMicrodollars: 700}}}}
	if high {
		s.Security = &fleet.SnapshotSecurity{High: 1, Unsafe: []fleet.Signal{{Kind: "authorized_key", Severity: "high", Change: "new", FirstSeen: takenAt, LastSeen: takenAt}}}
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

// A failing stats collect reports and logs fixed reasons only: an error
// string can carry a local path (here one with a secret-shaped directory
// name), and stderr of a forced-command pull leaves the box.
func TestStatsCollectFailureReportsFixedReasons(t *testing.T) {
	secretDir := "ghp_" + strings.Repeat("A1b2C3d4E5", 3) + "f6G7h8"
	home := filepath.Join(t.TempDir(), secretDir)
	require.NoError(t, os.MkdirAll(home, 0o700))
	seedFleetProfile(t, home)
	dbPath, err := session.GetDBPathForProfile("default")
	require.NoError(t, err)
	for _, p := range []string{dbPath + "-wal", dbPath + "-shm"} {
		_ = os.Truncate(p, 0)
	}
	require.NoError(t, os.WriteFile(dbPath, []byte(strings.Repeat("not a database ", 512)), 0o600))

	stdout, stderr, code := runAgentDeck(t, home, "-p", "default", "stats", "collect", "--print")
	require.Equal(t, 1, code, "stdout=%s stderr=%s", stdout, stderr)
	require.NotContains(t, stdout+stderr, secretDir, "stats collect echoed a local path")
	require.Contains(t, stderr, "stats collect failed")
	require.NoError(t, filepath.WalkDir(home, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".log") {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		require.NotContainsf(t, string(data), secretDir, "log %s carries a local path", p)
		return nil
	}))
}

// The collector's log lines name the failed step, never an error string.
func TestStatsCollectLogsNoErrorStrings(t *testing.T) {
	src, err := os.ReadFile("stats_fleet.go")
	require.NoError(t, err)
	for i, line := range strings.Split(string(src), "\n") {
		if strings.Contains(line, "statsLog.") && strings.Contains(line, ".Error()") {
			t.Fatalf("stats_fleet.go:%d logs an error string: %s", i+1, strings.TrimSpace(line))
		}
	}
}
