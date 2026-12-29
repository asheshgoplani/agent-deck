package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/update"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #3729: nudge-fallback must get the same CheckWithRetry path as nudge so a
// rate-limited first check retries after reset and succeeds instead of giving up.
func TestCheckForTrigger_NudgeFallbackRetriesRateLimitAndSucceeds(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	reset := now.Add(45 * time.Minute)
	var slept []time.Duration
	opts := update.RetryOptions{
		Now: func() time.Time { return now },
		Sleep: func(ctx context.Context, d time.Duration) error {
			slept = append(slept, d)
			now = now.Add(d)
			return ctx.Err()
		},
	}

	calls := 0
	check := checkForTrigger("nudge-fallback", func() (*update.UpdateInfo, error) {
		calls++
		if calls == 1 {
			return nil, &update.RateLimitError{Status: 403, ResetAt: reset}
		}
		return &update.UpdateInfo{Available: true, CurrentVersion: "1.16.43", LatestVersion: "1.16.44"}, nil
	}, opts)

	info, err := check()
	require.NoError(t, err, "nudge-fallback must retry a rate-limited first check and succeed")
	assert.Equal(t, 2, calls, "expected first rate-limited call plus retry")
	assert.Len(t, slept, 1, "expected one wait for rate-limit reset")
	assert.True(t, info.Available)
	assert.Equal(t, "1.16.44", info.LatestVersion)
}

// #3729: when a nudge arrives (either nudge or nudge-fallback), it must
// invalidate the cached "latest" so the headless daemon's next 1-minute tick
// sees the release and installs even if the nudge's own check was rate-limited.
func TestNudgeInvalidatesCacheSoNextDaemonTickInstalls(t *testing.T) {
	t.Setenv("AGENTDECK_SKIP_UPDATE_CHECK", "")
	t.Setenv("CI", "")
	for _, trigger := range []string{"nudge", "nudge-fallback"} {
		t.Run(trigger, func(t *testing.T) {
			writeUpdatesConfig(t, "[updates]\ncheck_enabled = true\nauto_install = true\n")

			// Seed a fresh cache saying this host is already on the latest version.
			cacheDir, err := ensureEffectiveCacheDir()
			require.NoError(t, err)
			cachePath := filepath.Join(cacheDir, update.CacheFileName)
			seed, err := json.Marshal(update.UpdateCache{
				CheckedAt:      time.Now(),
				LatestVersion:  "1.16.43",
				CurrentVersion: "1.16.43",
				ETag:           `"v1.16.43"`,
			})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(cachePath, seed, 0o600))

			cached, err := update.CachedUpdateInfo("1.16.43")
			require.NoError(t, err)
			require.NotNil(t, cached)
			require.False(t, cached.Available)

			// Nudge arrives, but its own check fails with a rate-limit error.
			deps, closeLog := realUnattendedDeps(trigger)
			defer closeLog()
			deps.version = "1.16.43"
			deps.ensureTimer = nil
			deps.sweepRemotes = nil
			deps.whatsNew = nil
			var out bytes.Buffer
			deps.out = &out
			deps.check = func() (*update.UpdateInfo, error) {
				return nil, &update.RateLimitError{Status: 403}
			}

			code := runUnattendedUpdate(deps)
			assert.Equal(t, exitUpdateFailed, code)

			// The stale cached "latest" must be gone so the daemon's next tick
			// does not keep serving the old 1.16.43 answer.
			after, err := update.CachedUpdateInfo("1.16.43")
			require.NoError(t, err)
			require.Nil(t, after, "nudge must invalidate the cached latest even when its own check is rate-limited")

			// Simulate the headless daemon's next RecheckInterval tick: if a
			// fresh cache were still present, it would serve stale 1.16.43 and
			// skip installing; because the cache was invalidated, it fetches
			// 1.16.44 and installs.
			var installed atomic.Int32
			inst := &update.Installer{
				Exe:            "/tmp/fake-agent-deck",
				RunningVersion: "1.16.43",
				Trigger:        "web",
				Interval:       5 * time.Millisecond,
				Enabled:        func() bool { return true },
				Pending:        func() bool { return false },
				Check: func() (*update.UpdateInfo, error) {
					if c, err := update.CachedUpdateInfo("1.16.43"); err == nil && c != nil {
						return c, nil
					}
					return &update.UpdateInfo{Available: true, CurrentVersion: "1.16.43", LatestVersion: "1.16.44"}, nil
				},
				Install: func(context.Context, string, string) (string, error) {
					installed.Add(1)
					return "ok", nil
				},
			}
			ctx, cancel := context.WithCancel(context.Background())
			var wg sync.WaitGroup
			wg.Add(1)
			go func() { defer wg.Done(); inst.Run(ctx) }()
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) && installed.Load() == 0 {
				time.Sleep(5 * time.Millisecond)
			}
			cancel()
			wg.Wait()
			assert.Equal(t, int32(1), installed.Load(), "next daemon tick must install once nudge invalidated the cache")
		})
	}
}

type stubNudgeLogProber struct {
	version string
	logData []byte
}

func (s stubNudgeLogProber) CheckBinary(context.Context) (string, bool) { return s.version, true }
func (s stubNudgeLogProber) FetchTimerStatus(context.Context) update.TimerStatus {
	return update.TimerStatus{Kind: "systemd", Installed: true, Active: true}
}
func (s stubNudgeLogProber) FetchNudgeOutcome(context.Context, string) ([]byte, error) {
	return s.logData, nil
}

// #3729: once the controller's poll (`probeRemoteVersions`) reads the remote's
// update.log, `update --check --json` and `printFailedRemoteNudges` surface the
// remote's own outcome and error instead of blind fire-and-forget "nudged".
func TestCheckJSON_SurfacesPolledRemoteUpdateLogOutcome(t *testing.T) {
	setupRemoteListJSONTest(t)
	nudgedAt := time.Now().UTC().Add(-15 * time.Second).Truncate(time.Second)
	seedNudgeRun(t, nudgedAt, "nudged")

	failedLog := fmt.Sprintf(
		`{"time":%q,"level":"ERROR","msg":"unattended_check_failed","component":"update","trigger":"nudge","run_id":"aaaaaaaabbbbbbbbccccccccdddddddd","pid":4242,"err":"GitHub API rate limit exceeded /home/user99 user99@host99 token=sample99"}`+"\n",
		nudgedAt.Add(3*time.Second).Format(time.RFC3339),
	)
	prev := remoteProbeRunner
	remoteProbeRunner = func(string, session.RemoteConfig) remoteProber {
		return stubNudgeLogProber{version: "1.16.43", logData: []byte(failedLog)}
	}
	t.Cleanup(func() { remoteProbeRunner = prev })

	_ = probeRemoteVersions(context.Background(), map[string]session.RemoteConfig{
		"deckbox": {Host: "u@deckbox"},
	})

	nudges := session.LoadRemoteNudges()
	doc := buildUpdateCheckJSON(&update.UpdateInfo{}, session.UpdateSettings{}, update.TimerStatus{}, "", nil, nil, nudges...)
	var buf bytes.Buffer
	require.NoError(t, printUpdateCheckJSON(&buf, doc))

	var got struct {
		RemoteNudges []map[string]any `json:"remote_nudges"`
	}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &got))
	require.Len(t, got.RemoteNudges, 1)
	assert.Equal(t, false, got.RemoteNudges[0]["ok"])
	assert.Equal(t, "failed", got.RemoteNudges[0]["outcome"])
	assert.Equal(t, "failed", got.RemoteNudges[0]["remote_outcome"])
	assert.Contains(t, got.RemoteNudges[0]["error"], "rate limit exceeded")
	assert.NotEmpty(t, got.RemoteNudges[0]["remote_at"])

	var text bytes.Buffer
	printFailedRemoteNudges(&text, nudges)
	assert.Contains(t, text.String(), "deckbox: asked for v1.16.44")
	assert.Contains(t, text.String(), "rate limit exceeded")
	raw, err := os.ReadFile(session.RemoteNudgesPath())
	require.NoError(t, err)
	for _, s := range []string{"user99", "host99", "sample99", "/home/"} {
		assert.NotContains(t, string(raw)+buf.String()+text.String(), s)
	}
	assert.NotContains(t, buf.String(), fixtureNudgeID)
}

func TestNudgeInstallRechecksUnderLock(t *testing.T) {
	h := newUnattendedHarness(t, availableInfo())
	exe := filepath.Join(h.deps.lockDir, "agent-deck")
	writeVersion := func(v string) {
		// The fake binary refuses a version probe outside the lock.
		script := fmt.Sprintf("#!/bin/sh\ntest -f '%s' || exit 1\necho 'Agent Deck v%s'\n", filepath.Join(h.deps.lockDir, update.UpdateLockFileName), v)
		require.NoError(t, os.WriteFile(exe, []byte(script), 0755))
	}
	writeVersion(h.deps.version)
	h.deps.detectHomebrew = func() (string, string, bool, error) { return exe, "", false, nil }
	installs := 0
	h.deps.install = func(v string, _ *update.FlipRecorder) error { installs++; writeVersion(v); return nil }
	// Pause the nudge after its decision. A daemon with the same decision
	// wins and releases the lock before the nudge resumes.
	nudge := h.deps
	nudge.trigger = "nudge"
	nudge.check = func() (*update.UpdateInfo, error) {
		info := availableInfo()
		require.Equal(t, exitUpdateOK, runUnattendedUpdate(h.deps))
		return info, nil
	}
	require.Equal(t, exitUpdateOK, runUnattendedUpdate(nudge))
	require.Equal(t, 1, installs)
}

const fixtureNudgeID = "aaaaaaaabbbbbbbbccccccccdddddddd"

func seedNudgeRun(t *testing.T, at time.Time, launch string) {
	t.Helper()
	path := session.RemoteNudgesPath()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
	record := fmt.Sprintf(`{"remotes":{"deckbox":{"remote":"deckbox","ok":true,"asked_version":"1.16.44","outcome":%q,"at":%q,"run_id":%q}}}`, launch, at.Format(time.RFC3339Nano), fixtureNudgeID)
	require.NoError(t, os.WriteFile(path, []byte(record), 0600))
}

func TestNudgePollRunIdentityAndExpiry(t *testing.T) {
	for _, tc := range []struct {
		name, launch, id, want string
		age                    time.Duration
	}{
		{"earlier run", "nudged", "11111111222222223333333344444444", "nudged", time.Minute},
		{"no identity", "nudged", "", "nudged", time.Minute},
		{"expired", "nudged", fixtureNudgeID, "nudged", 3 * time.Hour},
		{"detached fallback", "fallback", fixtureNudgeID, "installed", 45 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupRemoteListJSONTest(t)
			at := time.Now().Add(-tc.age)
			seedNudgeRun(t, at, tc.launch)
			trigger := "nudge"
			if tc.launch == "fallback" {
				trigger = "nudge-fallback"
			}
			data := fmt.Sprintf(`{"time":%q,"msg":"unattended_update_done","trigger":%q,"run_id":%q,"installed":"1.16.44"}`, at.Add(time.Second).Format(time.RFC3339), trigger, tc.id)
			prev := remoteProbeRunner
			remoteProbeRunner = func(string, session.RemoteConfig) remoteProber {
				return stubNudgeLogProber{version: "1.16.43", logData: []byte(data)}
			}
			t.Cleanup(func() { remoteProbeRunner = prev })
			_ = probeRemoteVersions(context.Background(), map[string]session.RemoteConfig{"deckbox": {Host: "u@deckbox"}})
			require.Equal(t, tc.want, session.LoadRemoteNudges()[0].Outcome)
		})
	}
}

func TestNudgeRetriesPublishingTag(t *testing.T) {
	calls := 0
	check := checkForTrigger("nudge-fallback", func() (*update.UpdateInfo, error) {
		calls++
		if calls == 1 {
			return &update.UpdateInfo{LatestVersion: "1.17.0", PublishingVersion: "1.17.0"}, nil
		}
		return availableInfo(), nil
	}, update.RetryOptions{Sleep: func(context.Context, time.Duration) error { return nil }})
	got, err := check()
	require.NoError(t, err)
	require.True(t, got.Available)
	require.Equal(t, 2, calls)
}

func TestNudgeRunAuditCorrelation(t *testing.T) {
	for _, trigger := range []string{"nudge", "nudge-fallback"} {
		t.Run(trigger, func(t *testing.T) {
			writeUpdatesConfig(t, "[updates]\ncheck_enabled=true\nauto_install=true\n")
			t.Setenv("AGENTDECK_NUDGE_RUN_ID", fixtureNudgeID)
			d, closeLog := realUnattendedDeps(trigger)
			d.ensureTimer = nil
			d.drainPending = nil
			d.check = func() (*update.UpdateInfo, error) { return &update.UpdateInfo{}, nil }
			code := runUnattendedUpdate(d)
			closeLog()
			require.Equal(t, exitUpdateOK, code)
			raw, err := os.ReadFile(filepath.Join(d.lockDir, update.AuditLogFileName))
			require.NoError(t, err)
			require.Contains(t, string(raw), `"run_id":"`+fixtureNudgeID+`"`)
		})
	}
}

type nestedNudgeProbe struct {
	stubNudgeLogProber
	beforeReturn func()
}

func (n nestedNudgeProbe) FetchNudgeOutcome(context.Context, string) ([]byte, error) {
	if n.beforeReturn != nil {
		n.beforeReturn()
	}
	return n.logData, nil
}

func TestNudgePollCannotUndoTerminal(t *testing.T) {
	setupRemoteListJSONTest(t)
	at := time.Now().Add(-time.Minute)
	seedNudgeRun(t, at, "nudged")
	remotes := map[string]session.RemoteConfig{"deckbox": {Host: "u@deckbox"}}
	ctx := context.Background()
	prev := remoteProbeRunner
	t.Cleanup(func() { remoteProbeRunner = prev })
	entry := func(msg string, offset time.Duration) stubNudgeLogProber {
		data := fmt.Sprintf(`{"time":%q,"msg":%q,"trigger":"nudge","run_id":%q,"installed":"1.16.44"}`, at.Add(offset).Format(time.RFC3339), msg, fixtureNudgeID)
		return stubNudgeLogProber{version: "1.16.43", logData: []byte(data)}
	}
	remoteProbeRunner = func(string, session.RemoteConfig) remoteProber {
		return nestedNudgeProbe{entry("unattended_check_retry_scheduled", time.Second), func() {
			remoteProbeRunner = func(string, session.RemoteConfig) remoteProber { return entry("unattended_update_done", 2*time.Second) }
			_ = probeRemoteVersions(ctx, remotes)
		}}
	}
	_ = probeRemoteVersions(ctx, remotes)
	require.Equal(t, "installed", session.LoadRemoteNudges()[0].Outcome)
}

func TestNudgeOutputRedactsOldRecords(t *testing.T) {
	raw := []session.RemoteNudgeRecord{{Remote: "deckbox", AskedVersion: "1.16.44", Outcome: "failed", Error: "/home/user99 user99@host99 token=sample99"}}
	doc := buildUpdateCheckJSON(&update.UpdateInfo{}, session.UpdateSettings{}, update.TimerStatus{}, "", nil, nil, raw...)
	var buf bytes.Buffer
	require.NoError(t, printUpdateCheckJSON(&buf, doc))
	printFailedRemoteNudges(&buf, raw)
	for _, s := range []string{"user99", "host99", "sample99", "/home/"} {
		assert.NotContains(t, buf.String(), s)
	}
}

func TestNudgePollReportsSafeProgressAndTerminalStatus(t *testing.T) {
	setupRemoteListJSONTest(t)
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	prev := remoteProbeRunner
	t.Cleanup(func() { remoteProbeRunner = prev })
	for _, tc := range []struct{ msg, fields, want, detail string }{
		{"unattended_update_start", "", "running", ""},
		{"unattended_check_retry_scheduled", `,"err":"user99@host99","reason":"rate_limit"`, "retrying", "rate_limit"},
		{"unattended_check_retry_scheduled", `,"reason":"/home/user99"`, "retrying", ""},
		{"unattended_skipped", `,"reason":"current"`, "current", "current"},
		{"unattended_skipped", `,"reason":"auto_install_off"`, "skipped", "auto_install_off"},
		{"unattended_skipped", `,"reason":"token=sample99"`, "skipped", ""},
		{"unattended_update_done", `,"installed":"1.16.44-user99@host99"`, "nudged", ""},
		{"unattended_hygiene_failed", `,"err":"token=sample99"`, "failed", ""},
	} {
		t.Run(tc.msg+"/"+tc.want, func(t *testing.T) {
			seedNudgeRun(t, at, "nudged")
			data := fmt.Sprintf("partial line\n"+`{"time":%q,"msg":%q,"trigger":"nudge","run_id":%q%s}`+"\n"+`{"time":%q,"msg":"unattended_update_done","trigger":"timer","installed":"1.17.0"}`, at.Format(time.RFC3339), tc.msg, fixtureNudgeID, tc.fields, at.Format(time.RFC3339))
			remoteProbeRunner = func(string, session.RemoteConfig) remoteProber {
				return stubNudgeLogProber{version: "1.16.43", logData: []byte(data)}
			}
			_ = probeRemoteVersions(context.Background(), map[string]session.RemoteConfig{"deckbox": {Host: "u@deckbox"}})
			rec := session.LoadRemoteNudges()[0]
			require.Equal(t, tc.want, rec.Outcome)
			raw, err := os.ReadFile(session.RemoteNudgesPath())
			require.NoError(t, err)
			for _, s := range []string{"user99", "host99", "sample99"} {
				require.NotContains(t, string(raw), s)
			}
			if tc.detail != "" {
				require.Contains(t, string(raw), `"remote_detail": "`+tc.detail+`"`)
			}
		})
	}
}

// Capture both streams where the remote command hands them to SSH, before
// the controller can parse or discard any bytes.
func TestNudgeFiltersAuditBeforeSSH(t *testing.T) {
	setupRemoteListJSONTest(t)
	at := time.Now().Add(-time.Minute).UTC()
	seedNudgeRun(t, at, "nudged")
	dir, err := ensureEffectiveCacheDir()
	require.NoError(t, err)
	const other = "11111111222222223333333344444444"
	log := fmt.Sprintf(`{"time":%q,"msg":"unattended_update_done","trigger":"nudge","run_id":%q,"installed":"9.8.7"}
{"time":%q,"msg":"unattended_check_failed","trigger":"nudge","run_id":%q,"err":"GitHub API rate limit exceeded /home/alex alex@lab99 token=sample99","pid":98765}
`, at.Format(time.RFC3339), other, at.Format(time.RFC3339), fixtureNudgeID)
	require.NoError(t, os.WriteFile(filepath.Join(dir, update.AuditLogFileName), []byte(log), 0600))

	bin := t.TempDir()
	wire := filepath.Join(bin, "wire")
	t.Setenv("NUDGE_WIRE", wire)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	require.NoError(t, os.WriteFile(filepath.Join(bin, "ssh"), []byte(`#!/bin/sh
for last; do :; done
case "$last" in
  *version*) echo 'Agent Deck v1.16.43'; exit 0 ;;
  *timer-status*) exit 0 ;;
esac
sh -c "$last" 2>&1 | tee -a "$NUDGE_WIRE"
`), 0755))
	_ = probeRemoteVersions(context.Background(), map[string]session.RemoteConfig{
		"deckbox": {Host: "lab", AgentDeckPath: channelsCLIBinary(t)},
	})
	data, err := os.ReadFile(wire)
	require.NoError(t, err)
	for _, s := range []string{"/home/", "alex", "lab99", "sample99", "98765", other, "9.8.7", `"err"`} {
		assert.NotContains(t, string(data), s)
	}
	rec := session.LoadRemoteNudges()[0]
	assert.Equal(t, "failed", rec.Outcome)
	assert.Contains(t, rec.Error, "rate limit")
}
