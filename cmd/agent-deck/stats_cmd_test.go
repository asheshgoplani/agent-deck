package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
	"github.com/asheshgoplani/agent-deck/internal/quota"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// `agent-deck stats` end to end on a seeded profile: JSON is the v1 record,
// archived sessions are left out unless --all, unknown usage prints n/a,
// every view and format exits 0, and nothing is written: state.db keeps its
// bytes and mtime, and tmux is only asked (no session is created, changed
// or killed). The status is the one `agent-deck status` resolves: neither
// session has a pane, so the never-started one is idle and the waiting one
// is an error, as status says.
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
	// A codex session in a subgroup on a named account, created 10 days ago
	// and never used since: outside --since 7d.
	old := time.Now().Add(-10 * 24 * time.Hour)
	sub := &session.Instance{ID: "cli-sub", Title: "sub one", Tool: "codex", ProjectPath: project,
		GroupPath: "work/sub", Account: "x", Status: session.StatusWaiting, CreatedAt: old}
	instances := []*session.Instance{live, arch, sub}
	require.NoError(t, storage.SaveWithGroups(instances, session.NewGroupTreeWithGroups(instances, nil)))
	storage.Close()

	dbPath, err := session.GetDBPathForProfile("default")
	require.NoError(t, err)
	// The status_changes and status_history triggers stamped cli-sub's
	// status at insert time; move both back to its creation so the session
	// is inactive for 10 days.
	rw, err := statedb.Open(dbPath)
	require.NoError(t, err)
	_, err = rw.DB().Exec(`UPDATE status_changes SET changed_at = ? WHERE id = 'cli-sub'`, old.UnixMilli())
	require.NoError(t, err)
	// A build that also keeps status_history stamped a row there too (its
	// insert trigger uses the real clock): move it back the same way.
	if hcols, ok, err := stats.DetectHistory(rw.DB()); err != nil {
		t.Fatal(err)
	} else if ok {
		//nolint:gosec // G201: column names come from DetectHistory's fixed allow-lists
		_, err = rw.DB().Exec(fmt.Sprintf(`UPDATE status_history SET %s = ? WHERE %s = 'cli-sub'`, hcols.At, hcols.ID), old.UnixMilli())
		require.NoError(t, err)
	}
	require.NoError(t, rw.Close())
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
	require.Len(t, report.Sessions, 2, stdout)
	require.Equal(t, "cli-live", report.Sessions[1].ID)
	require.False(t, report.Sessions[1].Usage.Known)
	require.Nil(t, report.Sessions[1].Usage.Last7)
	require.Contains(t, stdout, `"last_7d": null`)

	stdout, stderr, code = run("--all", "--json")
	require.Equal(t, 0, code, "stderr=%s", stderr)
	require.NoError(t, json.Unmarshal([]byte(stdout), &report), stdout)
	require.Len(t, report.Sessions, 3, stdout)

	stdout, stderr, code = run()
	require.Equal(t, 0, code, "stderr=%s", stderr)
	require.Contains(t, stdout, "live one")
	require.NotContains(t, stdout, "archived one")
	require.Contains(t, stdout, "n/a")
	require.NotContains(t, stdout, "$0")

	for _, args := range [][]string{
		{"sessions"}, {"costs"}, {"status"}, {"--markdown"}, {"costs", "--json"}, {"status", "--markdown"},
	} {
		stdout, stderr, code = run(args...)
		require.Equal(t, 0, code, "stats %v: stdout=%s stderr=%s", args, stdout, stderr)
		require.Empty(t, stderr, "stats %v", args)
	}

	// Each filter flag selects the sessions it names (error sorts first).
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"--tool", "claude"}, []string{"cli-live"}},
		{[]string{"--tool", "codex"}, []string{"cli-sub"}},
		{[]string{"--group", "work"}, []string{"cli-sub", "cli-live"}},
		{[]string{"--group", "work/sub"}, []string{"cli-sub"}},
		{[]string{"--group", "wor"}, []string{}},
		{[]string{"--account", "x"}, []string{"cli-sub"}},
		{[]string{"--account", "y"}, []string{}},
		{[]string{"--status", "idle,error"}, []string{"cli-sub", "cli-live"}},
		{[]string{"--status", "error"}, []string{"cli-sub"}},
		{[]string{"--status", "waiting"}, []string{}},
		{[]string{"--since", "7d"}, []string{"cli-live"}},
		{[]string{"--since", "7d", "--all"}, []string{"cli-live", "cli-arch"}},
	} {
		stdout, stderr, code = run(append(tc.args, "--json")...)
		require.Equal(t, 0, code, "stats %v: stdout=%s stderr=%s", tc.args, stdout, stderr)
		require.Empty(t, stderr, "stats %v", tc.args)
		var got stats.Report
		require.NoError(t, json.Unmarshal([]byte(stdout), &got), stdout)
		ids := []string{}
		for _, s := range got.Sessions {
			ids = append(ids, s.ID)
		}
		require.Equal(t, tc.want, ids, "stats %v", tc.args)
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
		for _, line := range strings.Split(strings.TrimSpace(string(calls)), "\n") {
			if line == "" {
				continue
			}
			require.True(t, readOnlyTmuxCall(line), "stats ran a tmux command that is not a query: %q", line)
		}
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
	for _, args := range [][]string{{"stats", "--help"}, {"stats", "-h"}, {"stats", "help"}, {"stats", "costs", "--help"}, {"stats", "security", "--help"}} {
		stdout, stderr, code := runAgentDeck(t, home, args...)
		require.Equal(t, 0, code, "%v: stderr=%s", args, stderr)
		require.Empty(t, stderr, "%v", args)
		for _, want := range []string{"Usage: agent-deck stats", "--json", "--markdown", "--tool", "--group", "--account", "--status", "--all", "--since", "sessions", "costs", "status", "security", "harnesses", "errors"} {
			require.Contains(t, stdout, want, "%v", args)
		}
	}
	assertNoFiles(t, home)
	require.True(t, commandRegistry["stats"], "stats is not in commandRegistry")
	require.Contains(t, completionTopLevelNames(), "stats", "stats is not completable")
	out := captureHelp(t)
	require.Contains(t, out, "  stats ", "stats is not in the top-level help")
}

// --since accepts durations and whole days, and rejects a day count so
// large it would overflow a time.Duration instead of wrapping negative or
// to a small window.
func TestParseStatsSince(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    time.Duration
		wantErr bool
	}{
		{"", 0, false},
		{"30m", 30 * time.Minute, false},
		{"7d", 7 * 24 * time.Hour, false},
		{"3650d", 3650 * 24 * time.Hour, false},
		{"0d", 0, true},
		{"-1d", 0, true},
		{"x", 0, true},
		{"106752d", 0, true},
		// 213504 days wraps to a positive 25 minutes without a bound.
		{"213504d", 0, true},
		{"9999999999999d", 0, true},
		// -213504 days wraps to a positive duration without a lower bound.
		{"-213504d", 0, true},
		{"-9999999999999d", 0, true},
	} {
		got, err := parseStatsSince(tc.in)
		if tc.wantErr {
			require.Error(t, err, tc.in)
			continue
		}
		require.NoError(t, err, tc.in)
		require.Equal(t, tc.want, got, tc.in)
	}
}

// A Claude session with no account slot runs on the default login, whose
// quota cache the statusLine feed fills under the same name `limits` and
// `hooks install` use ("default" when no slot owns ~/.claude). The stats
// lookup reads it for account "".
func TestStatsQuotaLookupDefaultLogin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	now := time.Now()

	_, ok := statsQuotaLookup(now)("")
	require.False(t, ok, "no default login yet: no limit")

	require.NoError(t, os.MkdirAll(filepath.Join(home, ".claude"), 0o700))
	store, err := quota.NewStore("default")
	require.NoError(t, err)
	require.NoError(t, store.Save(quota.Snapshot{
		ID:        quota.ProviderClaude,
		Windows:   []quota.Window{{Kind: quota.WindowFiveHour, Label: "5h", UsedPercentage: 17}},
		UpdatedAt: now.Unix(),
	}))
	l, ok := statsQuotaLookup(now)("")
	require.True(t, ok, "default login quota not read")
	require.NotNil(t, l.FiveHourPct)
	require.InDelta(t, 17, *l.FiveHourPct, 0.001)
}

// readOnlyTmuxCall reports whether a logged tmux command line (its
// arguments) only queries the server: the subcommand, after the global
// flags, is a list, show, has, display or capture command.
func readOnlyTmuxCall(line string) bool {
	args := strings.Fields(line)
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-V" {
			return true
		}
		if strings.HasPrefix(a, "-") {
			// Global flags with a value: -L socket, -S path, -f file.
			if a == "-L" || a == "-S" || a == "-f" {
				i++
			}
			continue
		}
		for _, prefix := range []string{"list-", "show-", "has-session", "display-message", "capture-pane"} {
			if strings.HasPrefix(a, prefix) {
				return true
			}
		}
		return false
	}
	return false
}
