package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/obs/retention"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/sqliteuri"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/asheshgoplani/agent-deck/internal/trace"
)

// secretFixture is the content of a fake private key; it must never show
// up in any stats output.
const secretFixture = "STATS-SECRET-FIXTURE-7f3a9c"

// `stats security` probes the host, stores the signals in the profile's
// trace.db (created at schema v2, 0600) and reports the live run; the
// first run is the baseline, so nothing is UNSAFE yet. Every other view
// only reads: trace.db keeps its bytes. No key material in any output.
func TestStatsSecurityCLIProbesAndStores(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("AGENTDECK_PROFILE", "")
	// The binary runs under agentDeckTestEnv, which points XDG_* under the
	// temp home; resolve the profile directory here the same way, and name
	// the profile on every run (that env also sets AGENTDECK_PROFILE).
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	run := func(args ...string) (string, string, int) {
		return runAgentDeck(t, home, append([]string{"-p", "default", "stats"}, args...)...)
	}
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".ssh"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(home, ".ssh", "id_ed25519"), []byte(secretFixture+"\n"), 0o644))
	require.NoError(t, os.Chmod(filepath.Join(home, ".ssh", "id_ed25519"), 0o644))

	stdout, stderr, code := run("security", "--json")
	require.Equal(t, 0, code, "stdout=%s stderr=%s", stdout, stderr)
	require.NotContains(t, stdout+stderr, secretFixture)
	var report stats.Report
	require.NoError(t, json.Unmarshal([]byte(stdout), &report), stdout)
	require.NotNil(t, report.Security, stdout)
	require.True(t, report.Security.Live)
	require.NotEmpty(t, report.Security.Probes)
	require.Empty(t, report.Security.Unsafe, "the first run is the baseline")
	found := false
	for _, s := range report.Security.Signals {
		if s.Kind == "secret_file_mode" && strings.Contains(s.Key, "id_ed25519") && s.Severity == "high" {
			found = true
		}
	}
	require.True(t, found, "0644 private key not reported: %+v", report.Security.Signals)

	profileDir, err := session.GetProfileDir("default")
	require.NoError(t, err)
	path := trace.DBPath(profileDir)
	info, err := os.Stat(path)
	require.NoError(t, err, "stats security did not create trace.db")
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	raw, err := sql.Open("sqlite", sqliteuri.File(path)+"?mode=ro")
	require.NoError(t, err)
	var version int
	require.NoError(t, raw.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&version))
	raw.Close()
	require.Equal(t, trace.SchemaVersion, version)
	require.Equal(t, 2, version)

	fingerprint := func() string {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		sum := sha256.Sum256(data)
		return string(sum[:])
	}
	before := fingerprint()
	for _, args := range [][]string{{"--json"}, {}, {"status"}, {"harnesses"}, {"errors"}, {"--markdown"}} {
		out, errOut, code := run(args...)
		require.Equal(t, 0, code, "stats %v: stderr=%s", args, errOut)
		require.NotContains(t, out+errOut, secretFixture)
		if len(args) == 1 && args[0] == "--json" {
			var r stats.Report
			require.NoError(t, json.Unmarshal([]byte(out), &r), out)
			require.NotNil(t, r.Security, "default path must read the stored signals")
			require.False(t, r.Security.Live, "default path must not probe")
			require.True(t, r.Sources.TraceDB && r.Sources.SecuritySignals)
		}
	}
	require.Equal(t, before, fingerprint(), "a read-only stats view changed trace.db")
}

// The harnesses and errors views work on an empty profile and create no
// trace.db.
func TestStatsHarnessesAndErrorsCLI(t *testing.T) {
	home := t.TempDir()
	stdout, stderr, code := runAgentDeck(t, home, "stats", "harnesses")
	require.Equal(t, 0, code, "stderr=%s", stderr)
	require.Contains(t, stdout, "antigravity")
	require.Contains(t, stdout, "claude")
	stdout, stderr, code = runAgentDeck(t, home, "stats", "harnesses", "--json")
	require.Equal(t, 0, code, "stderr=%s", stderr)
	var r stats.Report
	require.NoError(t, json.Unmarshal([]byte(stdout), &r), stdout)
	require.NotEmpty(t, r.Harnesses)
	_, stderr, code = runAgentDeck(t, home, "stats", "errors")
	require.Equal(t, 0, code, "stderr=%s", stderr)
	require.NoError(t, filepath.WalkDir(home, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasPrefix(d.Name(), trace.DBFileName) {
			t.Errorf("a read-only stats view created %s", p)
		}
		return nil
	}))
}

func TestObservabilityRetentionPolicy(t *testing.T) {
	day := 24 * time.Hour
	require.Equal(t, retention.Policy{StatusHistory: 30 * day, Security: 90 * day, Links: 90 * day, Trace: 30 * day},
		observabilityRetentionPolicy(session.ObservabilitySettings{}))
	require.Equal(t, retention.Policy{StatusHistory: 7 * day, Security: 0, Links: 5 * day, Trace: 0},
		observabilityRetentionPolicy(session.ObservabilitySettings{StatusHistoryDays: 7, SecurityDays: -1, LinksDays: 5, TraceDays: -1}))
	// A day count past what a time.Duration holds would wrap (to a small
	// window for some values, deleting what the user meant to keep); it is
	// clamped to 100 years instead.
	century := time.Duration(stats.MaxSinceDays) * day
	require.Equal(t, retention.Policy{StatusHistory: century, Security: century, Links: century, Trace: century},
		observabilityRetentionPolicy(session.ObservabilitySettings{StatusHistoryDays: 213504, SecurityDays: 106752, LinksDays: 1 << 40, TraceDays: 36501}))
}

// The startup retention run prunes the profile's trace.db when it exists
// and never creates one.
func TestPruneObservability(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	sdb, err := statedb.Open(filepath.Join(dir, "state.db"))
	require.NoError(t, err)
	defer sdb.Close()
	require.NoError(t, sdb.Migrate())

	res, err := pruneObservability(sdb, dir, session.ObservabilitySettings{}, now)
	require.NoError(t, err)
	require.Equal(t, retention.Result{}, res)
	_, err = os.Stat(trace.DBPath(dir))
	require.True(t, errors.Is(err, os.ErrNotExist), "pruning created trace.db")

	st, err := trace.Open(trace.DBPath(dir))
	require.NoError(t, err)
	old := now.Add(-40 * 24 * time.Hour).UnixMilli()
	_, err = st.DB().Exec(`INSERT INTO traces (trace_id, tool, started_at) VALUES ('t', 'claude', ?)`, old)
	require.NoError(t, err)
	_, err = st.DB().Exec(`INSERT INTO spans (span_id, trace_id, kind, started_at) VALUES ('s', 't', 'turn', ?)`, old)
	require.NoError(t, err)
	_, err = st.DB().Exec(`INSERT INTO obs_session_link (session_id, kind, owner, repo, number, url, first_seen) VALUES ('x', 'pr', 'o', 'r', 1, 'https://github.com/o/r/pull/1', ?)`,
		now.Add(-100*24*time.Hour).Unix())
	require.NoError(t, err)
	require.NoError(t, st.Close())

	res, err = pruneObservability(sdb, dir, session.ObservabilitySettings{}, now)
	require.NoError(t, err)
	require.Equal(t, int64(1), res.TraceSpans)
	require.Equal(t, int64(1), res.Traces)
	require.Equal(t, int64(1), res.Links)
}

// The obs dir holds the digest key: an existing one that is wider than
// 0700 is tightened, and a symlink in its place is refused.
func TestEnsureObsDir(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "obs")
	require.NoError(t, ensureObsDir(dir))
	fi, err := os.Stat(dir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), fi.Mode().Perm())

	require.NoError(t, os.Chmod(dir, 0o755))
	require.NoError(t, ensureObsDir(dir))
	fi, err = os.Stat(dir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), fi.Mode().Perm(), "an existing 0755 obs dir was not tightened")

	target := filepath.Join(base, "elsewhere")
	require.NoError(t, os.Mkdir(target, 0o755))
	link := filepath.Join(base, "linked")
	require.NoError(t, os.Symlink(target, link))
	require.Error(t, ensureObsDir(link))
	fi, err = os.Stat(target)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o755), fi.Mode().Perm(), "the symlink target was changed")
}
