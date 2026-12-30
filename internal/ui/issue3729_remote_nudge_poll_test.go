package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type nudgeLogFetchRunner struct {
	stubFetchRunner
	logData []byte
	logErr  error
	calls   *int
}

func (r nudgeLogFetchRunner) FetchNudgeOutcome(context.Context, string) ([]byte, error) {
	if r.calls != nil {
		*r.calls++
	}
	return r.logData, r.logErr
}

func remoteNudgeRecordMap(t *testing.T, rec session.RemoteNudgeRecord) map[string]any {
	t.Helper()
	raw, err := json.Marshal(rec)
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal(raw, &m))
	return m
}

// #3729: the controller's next poll must surface the remote's own update.log
// outcome in remote_nudges instead of blindly leaving fire-and-forget "nudged"
// marked ok=true when the remote's check failed (or installed).
func TestFetchOneRemote_SurfacesRemoteUpdateLogOutcome(t *testing.T) {
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(homeDir, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(homeDir, ".local", "share"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(homeDir, ".cache"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(homeDir, ".local", "state"))

	nudgedAt := time.Now().UTC().Add(-15 * time.Second).Truncate(time.Second)
	seedUINudge(t, "1.16.44", nudgedAt, "11111111111111111111111111111111")

	// Initially the record only reflects fire-and-forget launch.
	before := session.LoadRemoteNudges()
	require.Len(t, before, 1)
	require.Equal(t, "nudged", before[0].Outcome)
	require.True(t, before[0].OK)

	// Remote's update.log reports that the nudge's update check failed with 403 rate limit.
	logTime := nudgedAt.Add(3 * time.Second).Format(time.RFC3339)
	failedLog := fmt.Sprintf(
		`{"time":%q,"level":"INFO","msg":"unattended_update_start","component":"update","trigger":"nudge","mode":"unattended","run_id":"11111111111111111111111111111111","version":"1.16.43","current":"1.16.43"}`+"\n"+
			`{"time":%q,"level":"ERROR","msg":"unattended_check_failed","component":"update","trigger":"nudge","mode":"unattended","run_id":"11111111111111111111111111111111","version":"1.16.43","err":"GitHub API rate limit exceeded (anonymous limit is 60/hour)"}`+"\n",
		nudgedAt.Add(1*time.Second).Format(time.RFC3339),
		logTime,
	)

	h := newTestHomeWithItems(100, 30, nil)
	defer h.cancel()
	rc := session.RemoteConfig{Host: "u@deckbox", CommandTimeoutSeconds: 5}
	logCalls := 0
	h.newRemoteFetchRunner = func(name string, _ session.RemoteConfig) remoteFetchRunner {
		return nudgeLogFetchRunner{
			stubFetchRunner: stubFetchRunner{name: name},
			logData:         []byte(failedLog),
			calls:           &logCalls,
		}
	}

	_ = h.fetchOneRemote(0, "deckbox", rc, []string{"deckbox"})

	after := session.LoadRemoteNudges()
	require.Len(t, after, 1)
	assert.False(t, after[0].OK, "next poll must surface remote check failure as ok=false instead of blind nudged")
	assert.Equal(t, "failed", after[0].Outcome)
	assert.Contains(t, after[0].Error, "rate limit exceeded")
	assert.Equal(t, "failed", remoteNudgeRecordMap(t, after[0])["remote_outcome"])
	assert.Equal(t, 1, logCalls)

	// Subsequent poll after terminal outcome must not keep re-reading update.log.
	_ = h.fetchOneRemote(1, "deckbox", rc, []string{"deckbox"})
	assert.Equal(t, 1, logCalls, "terminal outcome must stop polling update.log")

	// A new nudge that succeeds on the remote surfaces as "installed" with version.
	nudgedAt2 := time.Now().UTC().Add(-5 * time.Second).Truncate(time.Second)
	seedUINudge(t, "1.16.45", nudgedAt2, "22222222222222222222222222222222")
	installedLog := fmt.Sprintf(
		`{"time":%q,"level":"INFO","msg":"unattended_update_done","component":"update","trigger":"nudge","mode":"unattended","run_id":"22222222222222222222222222222222","version":"1.16.44","installed":"1.16.45"}`+"\n",
		nudgedAt2.Add(2*time.Second).Format(time.RFC3339),
	)
	h.newRemoteFetchRunner = func(name string, _ session.RemoteConfig) remoteFetchRunner {
		return nudgeLogFetchRunner{
			stubFetchRunner: stubFetchRunner{name: name},
			logData:         []byte(installedLog),
			calls:           &logCalls,
		}
	}
	_ = h.fetchOneRemote(2, "deckbox", rc, []string{"deckbox"})
	after2 := session.LoadRemoteNudges()
	require.Len(t, after2, 1)
	assert.True(t, after2[0].OK)
	assert.Equal(t, "installed", after2[0].Outcome)
	assert.Empty(t, after2[0].Error)
	m2 := remoteNudgeRecordMap(t, after2[0])
	assert.Equal(t, "installed", m2["remote_outcome"])
	assert.Equal(t, "1.16.45", m2["remote_version"])
}

func seedUINudge(t *testing.T, version string, at time.Time, id string) {
	t.Helper()
	path := session.RemoteNudgesPath()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
	record := fmt.Sprintf(`{"remotes":{"deckbox":{"remote":"deckbox","ok":true,"asked_version":%q,"outcome":"nudged","at":%q,"run_id":%q}}}`, version, at.Format(time.RFC3339Nano), id)
	require.NoError(t, os.WriteFile(path, []byte(record), 0600))
}
