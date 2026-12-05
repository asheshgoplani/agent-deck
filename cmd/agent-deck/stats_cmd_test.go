package main

import (
	"crypto/sha256"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// `agent-deck stats` end to end on a seeded profile: JSON is the v1 record,
// archived sessions are left out unless --all, unknown usage prints n/a,
// every view and format exits 0, and nothing is written: state.db keeps its
// bytes and mtime and tmux is never called.
func TestStatsCLIReadOnlyRecord(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("AGENTDECK_PROFILE", "")
	project := filepath.Join(home, "proj")
	require.NoError(t, os.MkdirAll(project, 0o700))

	storage, err := session.NewStorageWithProfile("default")
	require.NoError(t, err)
	live := &session.Instance{ID: "cli-live", Title: "live one", Tool: "claude", ProjectPath: project,
		GroupPath: "work", Status: session.StatusIdle, CreatedAt: time.Now()}
	arch := &session.Instance{ID: "cli-arch", Title: "archived one", Tool: "codex", ProjectPath: project,
		GroupPath: "work", Status: session.StatusStopped, CreatedAt: time.Now(), ArchivedAt: time.Now().Add(-time.Hour)}
	instances := []*session.Instance{live, arch}
	require.NoError(t, storage.SaveWithGroups(instances, session.NewGroupTreeWithGroups(instances, nil)))
	storage.Close()

	dbPath, err := session.GetDBPathForProfile("default")
	require.NoError(t, err)
	fingerprint := func() string {
		info, err := os.Stat(dbPath)
		require.NoError(t, err)
		data, err := os.ReadFile(dbPath)
		require.NoError(t, err)
		sum := sha256.Sum256(data)
		return info.ModTime().String() + string(sum[:])
	}
	before := fingerprint()

	shimDir := t.TempDir()
	tmuxLog := filepath.Join(shimDir, "tmux.log")
	shim := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + tmuxLog + "'\nexit 1\n"
	require.NoError(t, os.WriteFile(filepath.Join(shimDir, "tmux"), []byte(shim), 0o755))
	env := []string{"PATH=" + shimDir + string(os.PathListSeparator) + os.Getenv("PATH")}
	run := func(args ...string) (string, string, int) {
		return runAgentDeckEnv(t, home, "", env, append([]string{"-p", "default", "stats"}, args...)...)
	}

	stdout, stderr, code := run("--json")
	require.Equal(t, 0, code, "stdout=%s stderr=%s", stdout, stderr)
	var report stats.Report
	require.NoError(t, json.Unmarshal([]byte(stdout), &report), stdout)
	require.Equal(t, "agent-deck.stats/v1", report.Schema)
	require.Equal(t, "default", report.Profile)
	require.Len(t, report.Sessions, 1, stdout)
	require.Equal(t, "cli-live", report.Sessions[0].ID)
	require.False(t, report.Sessions[0].Usage.Known)
	require.Nil(t, report.Sessions[0].Usage.Last7)
	require.Contains(t, stdout, `"last_7d": null`)

	stdout, stderr, code = run("--all", "--json")
	require.Equal(t, 0, code, "stderr=%s", stderr)
	require.NoError(t, json.Unmarshal([]byte(stdout), &report), stdout)
	require.Len(t, report.Sessions, 2, stdout)

	stdout, stderr, code = run()
	require.Equal(t, 0, code, "stderr=%s", stderr)
	require.Contains(t, stdout, "live one")
	require.NotContains(t, stdout, "archived one")
	require.Contains(t, stdout, "n/a")
	require.NotContains(t, stdout, "$0")

	for _, args := range [][]string{
		{"sessions"}, {"costs"}, {"status"}, {"--markdown"}, {"costs", "--json"}, {"status", "--markdown"},
		{"--tool", "claude"}, {"--group", "work"}, {"--account", "x"}, {"--status", "idle,waiting"}, {"--since", "7d"},
	} {
		stdout, stderr, code = run(args...)
		require.Equal(t, 0, code, "stats %v: stdout=%s stderr=%s", args, stdout, stderr)
		require.Empty(t, stderr, "stats %v", args)
	}

	stdout, stderr, code = run("bogus")
	require.NotEqual(t, 0, code, "stats bogus: stdout=%s", stdout)
	require.Contains(t, stderr, "bogus")
	_, stderr, code = run("--since", "soon")
	require.NotEqual(t, 0, code)
	require.NotEmpty(t, stderr)

	require.Equal(t, before, fingerprint(), "stats changed state.db")
	calls, err := os.ReadFile(tmuxLog)
	if err == nil {
		require.Empty(t, strings.TrimSpace(string(calls)), "stats called tmux")
	}
}

// A profile with no state.db yet is an empty record, and asking for it
// creates nothing.
func TestStatsCLIEmptyProfileCreatesNothing(t *testing.T) {
	home := t.TempDir()
	stdout, stderr, code := runAgentDeck(t, home, "stats", "--json")
	require.Equal(t, 0, code, "stdout=%s stderr=%s", stdout, stderr)
	var report stats.Report
	require.NoError(t, json.Unmarshal([]byte(stdout), &report), stdout)
	require.Empty(t, report.Sessions)
	require.False(t, report.Sources.StateDB)
	require.NoError(t, filepath.WalkDir(home, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasPrefix(d.Name(), "state.db") {
			t.Errorf("stats created %s", path)
		}
		return nil
	}))
}

func TestStatsHelp(t *testing.T) {
	home := t.TempDir()
	for _, args := range [][]string{{"stats", "--help"}, {"stats", "-h"}, {"stats", "help"}, {"stats", "costs", "--help"}} {
		stdout, stderr, code := runAgentDeck(t, home, args...)
		require.Equal(t, 0, code, "%v: stderr=%s", args, stderr)
		require.Empty(t, stderr, "%v", args)
		for _, want := range []string{"Usage: agent-deck stats", "--json", "--markdown", "--tool", "--group", "--account", "--status", "--all", "--since", "sessions", "costs", "status"} {
			require.Contains(t, stdout, want, "%v", args)
		}
	}
	assertNoFiles(t, home)
	require.True(t, commandRegistry["stats"], "stats is not in commandRegistry")
	require.Contains(t, completionTopLevelNames(), "stats", "stats is not completable")
	out := captureHelp(t)
	require.Contains(t, out, "  stats ", "stats is not in the top-level help")
}
