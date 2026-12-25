package session

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
	"github.com/stretchr/testify/require"
)

// Adapted from the maintainer's five cases on #3771. Read commands in the
// foreground shell so polling never creates short-lived child processes.
func startLiveAgy(t *testing.T) (*Storage, *Instance) {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires process file descriptor discovery")
	}
	requireTmux(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ANTIGRAVITY_DATA_DIR", "")
	t.Setenv("PATH", home+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Cleanup(resetUserConfigCache(t, &UserConfig{}))
	dir := filepath.Join(home, ".gemini", "antigravity-cli", "presence")
	require.NoError(t, os.MkdirAll(dir, 0700))
	stub := `#!/bin/bash
set -eu
cd "${0%/*}/.gemini/antigravity-cli/presence"
id=fresh-conv
if [[ ${1:-} == --conversation ]]; then id=$2; fi
exec 3>"$id.lock"
printf 'argv:<%s>\n' "$*"
while IFS= read -r id; do
  case "$id" in
    replaced) exec 3>other.lock; exec bash -c 'echo "held:<replaced>"; read -r line' ;;
    ambiguous) exec 4>second.lock ;;
    unrelated) exec 4>../other.lock 5>subagent.db 6>bad.tmp ;;
    deleted) exec 3>deleted.lock; rm deleted.lock ;;
    *) exec 3>"$id.lock" ;;
  esac
  printf 'held:<%s>\n' "$id"
done
`
	require.NoError(t, os.WriteFile(filepath.Join(home, "agy"), []byte(stub), 0700))
	s := newTestStorage(t)
	prev := statedb.GetGlobal()
	statedb.SetGlobal(s.GetDB())
	t.Cleanup(func() { statedb.SetGlobal(prev) })
	i := NewInstanceWithGroupAndTool("agy-live", home, "", "antigravity")
	i.Command = "agy"
	i.AntigravitySessionID = "conv-old"
	i.AntigravityDetectedAt = time.Now()
	t.Cleanup(func() { _ = i.Kill() })
	require.NoError(t, i.Restart())
	requireAgyLaunch(t, i, "--conversation conv-old")
	require.NoError(t, s.SaveWithGroups([]*Instance{i}, nil))
	return s, i
}

func reloadLiveAgy(t *testing.T, s *Storage) *Instance {
	t.Helper()
	instances, err := s.Load()
	require.NoError(t, err)
	require.Len(t, instances, 1)
	t.Cleanup(func() { _ = instances[0].Kill() })
	return instances[0]
}

func switchLiveAgy(t *testing.T, i *Instance, id string) {
	t.Helper()
	require.NoError(t, i.GetTmuxSession().SendKeysAndEnter(id))
	waitForPaneFull(t, i, "held:<"+id+">", 5*time.Second)
}

func requireAgyLaunch(t *testing.T, i *Instance, args string) {
	t.Helper()
	pane := waitForPaneFull(t, i, "argv:<", 8*time.Second)
	require.Contains(t, pane, "argv:<"+args+">")
}

func TestAntigravityClearInPaneThenRestart(t *testing.T) {
	s, i := startLiveAgy(t)
	switchLiveAgy(t, i, "conv-new")
	in := reloadLiveAgy(t, s)
	require.NoError(t, in.Restart())
	requireAgyLaunch(t, in, "--conversation conv-new")
}

func TestAntigravityExplicitChoice(t *testing.T) {
	for _, tc := range []struct {
		name, value, want string
		poll              bool
	}{
		{"set then restart", "conv-chosen", "--conversation conv-chosen", false},
		{"empty then restart", "", "", false},
		{"set then status tick", "conv-chosen", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, i := startLiveAgy(t)
			_, post, err := SetField(i, FieldAntigravitySessionID, tc.value, nil)
			require.NoError(t, err)
			require.NoError(t, s.SaveWithGroups([]*Instance{i}, nil))
			if tc.poll {
				// A tick can race publication of the environment update.
				in := reloadLiveAgy(t, s)
				in.UpdateAntigravitySession()
				require.Equal(t, tc.value, in.AntigravitySessionID)
				return
			}
			if post != nil {
				post()
			}
			in := reloadLiveAgy(t, s)
			require.NoError(t, in.Restart())
			requireAgyLaunch(t, in, tc.want)
		})
	}
}

func TestAntigravityFreshRestartRacingStatusTick(t *testing.T) {
	_, i := startLiveAgy(t)
	orig := restartFreshBindingCleared
	restartFreshBindingCleared = func(in *Instance) { orig(in); in.UpdateAntigravitySession() }
	t.Cleanup(func() { restartFreshBindingCleared = orig })
	i.lastAntigravityScanAt = time.Time{}
	require.NoError(t, i.RestartFresh())
	requireAgyLaunch(t, i, "")
	require.NotEqual(t, "conv-old", i.AntigravitySessionID)
}

// tmuxOnce makes the next tmux call whose arguments contain pattern run script
// first. HOME is already first on PATH.
func tmuxOnce(t *testing.T, pattern, script string) {
	t.Helper()
	real, err := exec.LookPath("tmux")
	require.NoError(t, err)
	wrapper := fmt.Sprintf(`#!/bin/bash
if [[ "$*" == *%s* && ! -e "${0%%/*}/once" ]]; then
  : > "${0%%/*}/once"
  %s
fi
exec %s "$@"
`, pattern, script, real)
	require.NoError(t, os.WriteFile(filepath.Join(os.Getenv("HOME"), "tmux"), []byte(wrapper), 0700))
}

// A set or clear made while the probe fails must still win.
func TestAntigravityChoiceSurvivesFailedProbe(t *testing.T) {
	for _, tc := range []struct{ name, value, want string }{
		{"set", "conv-chosen", "--conversation conv-chosen"},
		{"empty", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, i := startLiveAgy(t)
			switchLiveAgy(t, i, "conv-live") // /clear, not picked up yet
			tmuxOnce(t, "list-panes", "exit 1")
			_, post, err := SetField(i, FieldAntigravitySessionID, tc.value, nil)
			require.NoError(t, err)
			require.NoError(t, s.SaveWithGroups([]*Instance{i}, nil))
			if post != nil {
				post()
			}
			in := reloadLiveAgy(t, s)
			require.NoError(t, in.Restart())
			requireAgyLaunch(t, in, tc.want)
		})
	}
}

// A tick that read the old pane must not bind it once the pane is replaced.
func TestAntigravityTickAcrossFreshRestart(t *testing.T) {
	_, i := startLiveAgy(t)
	home := os.Getenv("HOME")
	done := make(chan struct{})
	orig := restartFreshBindingCleared
	restartFreshBindingCleared = func(in *Instance) {
		orig(in)
		tmuxOnce(t, "show-environment", `: > "${0%/*}/at-gate"; until [[ -e "${0%/*}/release" ]]; do sleep 0.05; done`)
		in.lastAntigravityScanAt = time.Time{}
		go func() { defer close(done); in.UpdateAntigravitySession() }()
		require.Eventually(t, func() bool {
			_, err := os.Stat(filepath.Join(home, "at-gate"))
			return err == nil
		}, 5*time.Second, 10*time.Millisecond)
	}
	t.Cleanup(func() { restartFreshBindingCleared = orig })
	require.NoError(t, i.RestartFresh())
	require.NoError(t, os.WriteFile(filepath.Join(home, "release"), nil, 0600))
	<-done
	require.NotEqual(t, "conv-old", i.AntigravitySessionID)
}

func TestAntigravityRetryMarkerRemoval(t *testing.T) {
	_, i := startLiveAgy(t)
	_, post, err := SetField(i, FieldAntigravitySessionID, "chosen", nil)
	require.NoError(t, err)
	if post != nil {
		post()
	}
	switchLiveAgy(t, i, "conv-later")
	tmuxOnce(t, "'set-environment -u'", "exit 1")
	require.Equal(t, "chosen", i.SyncAntigravitySessionID())
	require.Equal(t, "conv-later", i.SyncAntigravitySessionID())
}

func TestAntigravityDelayedPublication(t *testing.T) {
	_, i := startLiveAgy(t)
	_, post, err := SetField(i, FieldAntigravitySessionID, "chosen", nil)
	require.NoError(t, err)
	require.NotNil(t, post)
	switchLiveAgy(t, i, "conv-later")
	require.Equal(t, "conv-later", i.SyncAntigravitySessionID())
	post()
	got, err := i.GetTmuxSession().ReadEnvironment("ANTIGRAVITY_SESSION_ID")
	require.NoError(t, err)
	require.Equal(t, "conv-later", got)
}
