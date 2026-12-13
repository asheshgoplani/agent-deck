package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A running session on account "work" whose account config_dir was changed
// in config.toml after it started keeps running on a scratch generation
// seeded from the old dir. Switching it onto "work" again must not be a
// no-op just because the account NAME matches: it has to restart the session
// (same conversation, new scratch generation from the configured dir).
func TestSwitchSameAccount_StaleLiveConfigDir(t *testing.T) {
	cases := []struct {
		name        string
		running     bool
		seededFrom  string // "old", "account" or "" (no scratch generation)
		noStart     bool
		wantRestart bool
		wantText    string
	}{
		{name: "scratch seeded from old dir restarts", running: true, seededFrom: "old", wantRestart: true, wantText: "restarted onto"},
		{name: "scratch seeded from account dir stays a no-op", running: true, seededFrom: "account", wantText: "no-op"},
		{name: "no scratch and no live evidence stays a no-op", running: true, seededFrom: "", wantText: "no-op"},
		{name: "stopped session stays a no-op", running: false, seededFrom: "old", wantText: "no-op"},
		{name: "no-restart reports the stale dir without restarting", running: true, seededFrom: "old", noStart: true, wantText: "restart the session"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := withTempAgentDeckHome(t, `
[profiles.work.claude]
config_dir = "~/acct-work"
`)
			t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
			cfg, err := LoadUserConfig()
			require.NoError(t, err)
			project := filepath.Join(home, "project")
			require.NoError(t, os.MkdirAll(project, 0o755))
			accountDir := cfg.GetProfileClaudeConfigDir("work")
			require.NotEmpty(t, accountDir)
			oldDir := filepath.Join(home, "acct-old")
			for _, d := range []string{accountDir, oldDir} {
				require.NoError(t, os.MkdirAll(d, 0o700))
			}

			scratch := ""
			if tc.seededFrom != "" {
				scratch = filepath.Join(home, "scratch", "generation-1")
				require.NoError(t, os.MkdirAll(scratch, 0o700))
				source := oldDir
				if tc.seededFrom == "account" {
					source = accountDir
				}
				require.NoError(t, os.WriteFile(filepath.Join(scratch, ".agentdeck-scratch-source"), []byte(source+"\n"), 0o600))
			}

			origRunning, origStart, origStop := nativeSwitchRunning, nativeSwitchStart, nativeSwitchStop
			t.Cleanup(func() { nativeSwitchRunning, nativeSwitchStart, nativeSwitchStop = origRunning, origStart, origStop })
			nativeSwitchRunning = func(*Instance) bool { return tc.running }
			stops, starts := 0, 0
			nativeSwitchStop = func(*Instance) error { stops++; return nil }
			nativeSwitchStart = func(*Instance) error { starts++; return nil }

			const sid = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
			inst := &Instance{ID: "same-acct-" + strings.ReplaceAll(tc.name, " ", "-"), Title: "worker", ProjectPath: project, GroupPath: "test", Tool: "claude", Command: "claude", Account: "work", ClaudeSessionID: sid, Status: StatusWaiting, CreatedAt: time.Now(), WorkerScratchConfigDir: scratch}

			result, err := ExecuteHarnessSwitch(cfg, inst, HarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: "claude", Account: "work"}, NoStart: tc.noStart})
			require.NoError(t, err)
			require.NotNil(t, result)
			require.True(t, result.Committed)
			require.Equal(t, "work", result.NewAccount)
			require.Equal(t, "work", inst.Account)
			require.Equal(t, sid, inst.ClaudeSessionID, "the conversation id must be kept")
			require.Contains(t, result.Conversation, tc.wantText)
			if tc.wantRestart {
				require.Equal(t, 1, stops, "the stale session must be stopped once")
				require.Equal(t, 1, starts, "the stale session must be started once (resume onto a new generation)")
				require.True(t, result.Restarted)
			} else {
				require.Zero(t, stops)
				require.Zero(t, starts)
				require.False(t, result.Restarted)
			}
		})
	}
}
