package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A session on account "work" whose account config_dir was changed in
// config.toml after it started keeps running on the old dir. Switching it
// onto "work" again must not be a no-op just because the account NAME
// matches: it has to restart the session (same conversation, new scratch
// generation from the configured dir).
func TestSwitchSameAccount_StaleLiveConfigDir(t *testing.T) {
	cases := []struct {
		name        string
		running     bool
		liveOff     bool
		noStart     bool
		wantRestart bool
		wantText    string
	}{
		{name: "live process on old dir restarts", running: true, liveOff: true, wantRestart: true, wantText: "restarted onto"},
		{name: "live process already on account dir stays a no-op", running: true, liveOff: false, wantText: "no-op"},
		{name: "stopped session stays a no-op", running: false, liveOff: true, wantText: "no-op"},
		{name: "no-restart reports the stale dir without restarting", running: true, liveOff: true, noStart: true, wantText: "restart the session"},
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
			wantDir := cfg.GetProfileClaudeConfigDir("work")
			require.NotEmpty(t, wantDir)

			origRunning, origOff, origRestart, origStart, origStop := nativeSwitchRunning, nativeSwitchLiveOffAccount, nativeSwitchRestart, nativeSwitchStart, nativeSwitchStop
			t.Cleanup(func() {
				nativeSwitchRunning, nativeSwitchLiveOffAccount, nativeSwitchRestart, nativeSwitchStart, nativeSwitchStop = origRunning, origOff, origRestart, origStart, origStop
			})
			nativeSwitchRunning = func(*Instance) bool { return tc.running }
			var checkedDir string
			nativeSwitchLiveOffAccount = func(_ *Instance, dir string) bool { checkedDir = dir; return tc.liveOff }
			restarts := 0
			nativeSwitchRestart = func(*Instance) error { restarts++; return nil }
			nativeSwitchStart = func(*Instance) error { t.Fatal("same-account switch must not start a new process"); return nil }
			nativeSwitchStop = func(*Instance) error { t.Fatal("same-account switch must not stop the session"); return nil }

			const sid = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
			inst := &Instance{ID: "same-acct-" + strings.ReplaceAll(tc.name, " ", "-"), Title: "worker", ProjectPath: project, GroupPath: "test", Tool: "claude", Command: "claude", Account: "work", ClaudeSessionID: sid, Status: StatusWaiting, CreatedAt: time.Now()}

			result, err := ExecuteHarnessSwitch(cfg, inst, HarnessSwitchOptions{Target: SwitchPreviewTarget{Harness: "claude", Account: "work"}, NoStart: tc.noStart})
			require.NoError(t, err)
			require.NotNil(t, result)
			require.True(t, result.Committed)
			require.Equal(t, "work", result.NewAccount)
			require.Equal(t, sid, inst.ClaudeSessionID, "the conversation id must be kept")
			require.Contains(t, result.Conversation, tc.wantText)
			if tc.wantRestart {
				require.Equal(t, 1, restarts)
				require.True(t, result.Restarted)
			} else {
				require.Zero(t, restarts)
				require.False(t, result.Restarted)
			}
			if tc.running {
				require.Equal(t, wantDir, checkedDir, "the live process must be checked against the configured dir")
			}
		})
	}
}

func TestSameAccountSwitchRestarts(t *testing.T) {
	home := withTempAgentDeckHome(t, `
[profiles.work.claude]
config_dir = "~/acct-work"
[profiles.home.claude]
config_dir = "~/acct-home"
`)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	cfg, err := LoadUserConfig()
	require.NoError(t, err)
	origRunning, origOff := nativeSwitchRunning, nativeSwitchLiveOffAccount
	t.Cleanup(func() { nativeSwitchRunning, nativeSwitchLiveOffAccount = origRunning, origOff })
	nativeSwitchRunning = func(*Instance) bool { return true }
	nativeSwitchLiveOffAccount = func(*Instance, string) bool { return true }

	inst := &Instance{ID: "same-acct-handoff", Tool: "claude", Account: "work"}
	require.True(t, SameAccountSwitchRestarts(cfg, inst, "work"))
	require.False(t, SameAccountSwitchRestarts(cfg, inst, "home"), "a different account is an ordinary switch")
	nativeSwitchLiveOffAccount = func(*Instance, string) bool { return false }
	require.False(t, SameAccountSwitchRestarts(cfg, inst, "work"))
}
