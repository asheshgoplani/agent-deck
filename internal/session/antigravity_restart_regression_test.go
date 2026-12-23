package session

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Exercise the public lifecycle on both sides of the fix. The stand-in holds
// conv-live.lock just as agy does after an in-pane conversation switch.
func TestAntigravityRestartConversationChoice(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires process file descriptor discovery")
	}
	requireTmux(t)
	for _, tc := range []struct {
		name, want  string
		poll, fresh bool
	}{
		{name: "explicit choice", want: "conv-chosen"},
		{name: "explicit clear"},
		{name: "poll after choice", poll: true, want: "conv-chosen"},
		{name: "poll during fresh restart", fresh: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("ANTIGRAVITY_DATA_DIR", "")
			defer resetUserConfigCache(t, &UserConfig{})()
			dir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
			require.NoError(t, os.MkdirAll(dir, 0700))
			agy := filepath.Join(home, "agy")
			require.NoError(t, os.WriteFile(agy, []byte(`#!/bin/sh
exec 3>"$(dirname "$0")/.gemini/antigravity-cli/presence/conv-live.lock"
printf 'agy argv:<%s>\n' "$*"
sleep 30
`), 0700))
			inst := NewInstanceWithTool("agy-choice", home, "antigravity")
			inst.Command = agy
			inst.AntigravitySessionID = "conv-old"
			t.Cleanup(func() { _ = inst.Kill() })
			require.NoError(t, inst.Start())
			waitForPaneFull(t, inst, "agy argv:<--conversation conv-old>", 5*time.Second)
			if !tc.fresh {
				_, publish, err := SetField(inst, FieldAntigravitySessionID, tc.want, nil)
				require.NoError(t, err)
				if publish != nil {
					publish()
				}
				// Simulate a separate CLI command loading the saved choice.
				store := newTestStorage(t)
				require.NoError(t, store.SaveWithGroups([]*Instance{inst}, nil))
				loaded, err := store.Load()
				require.NoError(t, err)
				require.Len(t, loaded, 1)
				inst = loaded[0]
				require.Equal(t, tc.want, inst.AntigravitySessionID)
			}
			if tc.poll {
				inst.UpdateAntigravitySession()
				require.Equal(t, tc.want, inst.AntigravitySessionID)
			}
			if tc.fresh {
				prev := restartFreshBindingCleared
				defer func() { restartFreshBindingCleared = prev }()
				restartFreshBindingCleared = func(i *Instance) {
					require.Empty(t, i.SyncAntigravitySessionID())
				}
				require.NoError(t, inst.RestartFresh())
			} else {
				require.NoError(t, inst.Restart())
			}
			args := ""
			if tc.want != "" {
				args = "--conversation " + tc.want
			}
			pane := waitForPaneFull(t, inst, "agy argv:<", 5*time.Second)
			require.Contains(t, pane, "agy argv:<"+args+">")
		})
	}
}
