package main

import (
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/obs/fleet"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// `agent-deck stats` (and `stats --fleet`) report the status `agent-deck
// status` and `list --json` report, not the status last stored in state.db.
// With no TUI or notify daemon running nothing writes the observed status
// back, so the stored one goes stale ("starting" for hours while status says
// waiting or idle). Stats still never writes state.db.
func TestStatsCLIReportsLiveStatusLikeStatus(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("AGENTDECK_PROFILE", "")
	project := filepath.Join(home, "proj")
	require.NoError(t, os.MkdirAll(project, 0o700))

	// Stored statuses no live check keeps: none of these sessions has a
	// tmux pane, so `status` resolves each of them to something else.
	storage, err := session.NewStorageWithProfile("default")
	require.NoError(t, err)
	now := time.Now()
	instances := []*session.Instance{
		{ID: "live-starting", Title: "was starting", Tool: "claude", ProjectPath: project,
			GroupPath: "work", Status: session.StatusStarting, CreatedAt: now.Add(-20 * time.Minute)},
		{ID: "live-running", Title: "was running", Tool: "codex", ProjectPath: project,
			GroupPath: "work", Status: session.StatusRunning, CreatedAt: now.Add(-30 * time.Minute)},
		{ID: "live-waiting", Title: "was waiting", Tool: "shell", ProjectPath: project,
			GroupPath: "work", Status: session.StatusWaiting, CreatedAt: now.Add(-40 * time.Minute)},
	}
	require.NoError(t, storage.SaveWithGroups(instances, session.NewGroupTreeWithGroups(instances, nil)))
	require.NoError(t, storage.Close())

	stdout, stderr, code := runAgentDeck(t, home, "-p", "default", "status", "-v", "--json")
	require.Equal(t, 0, code, "status: stdout=%s stderr=%s", stdout, stderr)
	var st struct {
		Sessions []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"sessions"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &st), stdout)
	want := map[string]string{}
	wantCounts := map[string]int{}
	for _, s := range st.Sessions {
		want[s.ID] = s.Status
		wantCounts[s.Status]++
	}
	require.Len(t, want, 3, stdout)
	stored := map[string]string{"live-starting": "starting", "live-running": "running", "live-waiting": "waiting"}
	differs := false
	for id, s := range want {
		if s != stored[id] {
			differs = true
		}
	}
	require.True(t, differs, "fixture is not useful: status reports the stored statuses %v", want)

	dbPath, err := session.GetDBPathForProfile("default")
	require.NoError(t, err)
	fingerprint := func() string {
		data, err := os.ReadFile(dbPath)
		require.NoError(t, err)
		sum := sha256.Sum256(data)
		return string(sum[:])
	}
	before := fingerprint()

	stdout, stderr, code = runAgentDeck(t, home, "-p", "default", "stats", "--json")
	require.Equal(t, 0, code, "stats: stdout=%s stderr=%s", stdout, stderr)
	var report stats.Report
	require.NoError(t, json.Unmarshal([]byte(stdout), &report), stdout)
	got := map[string]string{}
	for _, s := range report.Sessions {
		got[s.ID] = s.Status
	}
	require.Equal(t, want, got, "stats --json status differs from status -v --json")
	for _, c := range report.Status.Counts {
		require.Equal(t, wantCounts[c.Status], c.Sessions, "stats status count of %q", c.Status)
	}

	// The status filter selects on the status stats shows.
	for id, s := range want {
		stdout, stderr, code = runAgentDeck(t, home, "-p", "default", "stats", "--status", s, "--json")
		require.Equal(t, 0, code, "stats --status %s: stderr=%s", s, stderr)
		var filtered stats.Report
		require.NoError(t, json.Unmarshal([]byte(stdout), &filtered), stdout)
		found := false
		for _, fs := range filtered.Sessions {
			if fs.ID == id {
				found = true
			}
		}
		require.True(t, found, "stats --status %s left out %s: %s", s, id, stdout)
	}

	// The fleet view's local box counts the same statuses.
	stdout, stderr, code = runAgentDeck(t, home, "-p", "default", "stats", "--fleet", "--json")
	require.Equal(t, 0, code, "stats --fleet: stdout=%s stderr=%s", stdout, stderr)
	var view fleet.View
	require.NoError(t, json.Unmarshal([]byte(stdout), &view), stdout)
	require.NotEmpty(t, view.Boxes, stdout)
	local := view.Boxes[0]
	require.True(t, local.Local, stdout)
	gotCounts := map[string]int{}
	for _, c := range local.ByStatus {
		if c.Sessions > 0 {
			gotCounts[c.Status] = c.Sessions
		}
	}
	require.Equal(t, wantCounts, gotCounts, "stats --fleet local by_status differs from status")

	require.Equal(t, before, fingerprint(), "stats changed state.db")
}
