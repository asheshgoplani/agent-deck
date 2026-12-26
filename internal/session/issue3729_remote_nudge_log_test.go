package session

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Use the controller's existing launch and storage interfaces so these
// regressions also run when copied to the PR base.
func TestRemoteNudgePrivateRecord(t *testing.T) {
	setupSessionXDGPathEnv(t)
	detail := errors.New("user99@host99 /home/user99/private https://host99/?token=sample99")
	require.NoError(t, RecordRemoteNudges("1.2.3", []NudgeResult{{Name: "lab", Outcome: NudgeOutcomeFailed, Err: detail}}, time.Now()))
	stat, err := os.Stat(RemoteNudgesPath())
	require.NoError(t, err)
	if stat.Mode().Perm() != 0600 {
		t.Errorf("nudge file mode %o", stat.Mode().Perm())
	}
	raw, err := os.ReadFile(RemoteNudgesPath())
	require.NoError(t, err)
	for _, s := range []string{"user99", "host99", "sample99", "/home/"} {
		require.NotContains(t, string(raw), s)
		require.NotContains(t, LoadRemoteNudges()[0].Error, s)
	}
}

func fakeNudgeSSH(t *testing.T, body string) {
	t.Helper()
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\n"+body+"\n"), 0755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestRemoteNudgeLaunchBindsBothTriggers(t *testing.T) {
	setupSessionXDGPathEnv(t)
	calls := filepath.Join(t.TempDir(), "commands")
	t.Setenv("NUDGE_TEST_CALLS", calls)
	fakeNudgeSSH(t, `for last; do :; done
printf '%s\n' "$last" >> "$NUDGE_TEST_CALLS"`)
	results := NudgeRemotes(context.Background(), map[string]RemoteConfig{"a": {Host: "a"}, "b": {Host: "b"}}, nil, NudgeRemoteOptions{Versions: map[string]RemoteVersionState{"b": {Found: true, Version: "1.17.1"}}})
	require.Len(t, results, 2)
	after := time.Now().Add(time.Hour)
	require.NoError(t, RecordRemoteNudges("1.17.2", results, after))
	raw, err := os.ReadFile(RemoteNudgesPath())
	require.NoError(t, err)
	var f struct {
		Remotes map[string]struct {
			RunID string    `json:"run_id"`
			At    time.Time `json:"at"`
		} `json:"remotes"`
	}
	require.NoError(t, json.Unmarshal(raw, &f))
	commands, err := os.ReadFile(calls)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(commands)), "\n")
	require.Len(t, lines, 2)
	require.Contains(t, lines[0], "nohup", "fallback must survive SSH closing before the retry budget expires")
	require.Contains(t, lines[0], "--unattended")
	require.Contains(t, lines[1], "--check-now")
	for i, name := range []string{"a", "b"} {
		r := f.Remotes[name]
		require.True(t, r.At.Before(after))
		require.Regexp(t, "^[0-9a-f]{32}$", r.RunID)
		require.Contains(t, lines[i], "AGENTDECK_NUDGE_RUN_ID="+r.RunID)
	}
	require.NotEqual(t, f.Remotes["a"].RunID, f.Remotes["b"].RunID)
}

func TestRemoteNudgeSSHReceiveLimit(t *testing.T) {
	setupSessionXDGPathEnv(t)
	for _, stream := range []string{"stdout", "stderr"} {
		t.Run(stream, func(t *testing.T) {
			redirect := ""
			if stream == "stderr" {
				redirect = " >&2"
			}
			// The producer only writes the marker if the receiver drained all 8 MiB.
			marker := filepath.Join(t.TempDir(), "drained")
			t.Setenv("NUDGE_MARKER", marker)
			fakeNudgeSSH(t, `head -c 8388608 /dev/zero`+redirect+` && echo done > "$NUDGE_MARKER"`)
			r := NewSSHRunner("lab", RemoteConfig{Host: "u@lab"})
			fetcher, ok := any(r).(interface {
				FetchNudgeOutcome(context.Context, string) ([]byte, error)
			})
			require.True(t, ok)
			out, err := fetcher.FetchNudgeOutcome(context.Background(), "aaaaaaaabbbbbbbbccccccccdddddddd")
			require.NoFileExists(t, marker, "oversized response was fully buffered")
			require.Error(t, err)
			require.Empty(t, out)
		})
	}
}

func TestRemoteNudgeSSHErrorPrivate(t *testing.T) {
	setupSessionXDGPathEnv(t)
	fakeNudgeSSH(t, "echo '/home/user99 user99@host99 token=sample99' >&2; exit 1")
	r := NewSSHRunner("lab", RemoteConfig{Host: "u@lab"})
	fetcher, ok := any(r).(interface {
		FetchNudgeOutcome(context.Context, string) ([]byte, error)
	})
	require.True(t, ok)
	_, err := fetcher.FetchNudgeOutcome(context.Background(), "aaaaaaaabbbbbbbbccccccccdddddddd")
	require.Error(t, err)
	require.NotContains(t, err.Error(), "user99")
	bad := NewSSHRunner("lab", RemoteConfig{Host: "-bad"})
	_, err = any(bad).(interface {
		FetchNudgeOutcome(context.Context, string) ([]byte, error)
	}).FetchNudgeOutcome(context.Background(), "aaaaaaaabbbbbbbbccccccccdddddddd")
	require.Error(t, err)
}
