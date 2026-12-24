package session

import (
	"os"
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
