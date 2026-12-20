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
	reset := now.Add(4 * time.Minute)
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
func (s stubNudgeLogProber) FetchUpdateLogTail(context.Context) ([]byte, error) {
	return s.logData, nil
}

// #3729: once the controller's poll (`probeRemoteVersions`) reads the remote's
// update.log, `update --check --json` and `printFailedRemoteNudges` surface the
// remote's own outcome and error instead of blind fire-and-forget "nudged".
func TestCheckJSON_SurfacesPolledRemoteUpdateLogOutcome(t *testing.T) {
	setupRemoteListJSONTest(t)
	nudgedAt := time.Now().UTC().Add(-15 * time.Second).Truncate(time.Second)
	require.NoError(t, session.RecordRemoteNudges("1.16.44", []session.NudgeResult{
		{Name: "deckbox", Outcome: session.NudgeOutcomeSent},
	}, nudgedAt))

	failedLog := fmt.Sprintf(
		`{"time":%q,"level":"ERROR","msg":"unattended_check_failed","component":"update","trigger":"nudge","pid":4242,"err":"GitHub API rate limit exceeded"}`+"\n",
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
}
