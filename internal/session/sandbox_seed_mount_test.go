package session

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/docker"
	"github.com/stretchr/testify/require"
)

// fakeSandboxDocker is a docker command that keeps one container in a folder. The
// file "source" there is the mount source an existing container has; "swap" is
// content Docker finds instead of the seed when it starts the container.
func fakeSandboxDocker(t *testing.T) (state, home string) {
	t.Helper()
	state, home = t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".claude"), 0o700))
	script := `#!/bin/bash
S='` + state + `'
echo "$1" >> "$S/calls"
case "$1" in
inspect)
	[ -e "$S/exists" ] || exit 1
	case "$*" in
	*State.Running*) [ -e "$S/running" ] && echo true || echo false ;;
	*Mounts*) printf '/c\t%s\n' "$(cat "$S/source")" ;;
	*) echo ok ;;
	esac ;;
create)
	touch "$S/exists"
	for a in "$@"; do case "$a" in *:/root/.claude.json) printf %s "${a%:/root/.claude.json}" > "$S/source" ;; esac; done ;;
start)
	touch "$S/running"
	if [ -e "$S/swap" ]; then cp "$S/swap" "$S/mounted"; else cp "$(cat "$S/source")" "$S/mounted"; fi ;;
exec)
	case "$*" in *"head -c"*) head -c "${@: -1}" "$S/mounted" ;; esac ;;
rm)
	for f in exists running source mounted; do [ -e "$S/$f" ] && mv "$S/$f" "$S/old-$f"; done
	exit 0 ;;
esac
`
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return state, home
}

func startFakeSandbox(t *testing.T, home string) error {
	t.Helper()
	inst := &Instance{ID: "seedtest", Title: "s", Tool: "claude", ProjectPath: t.TempDir(), Sandbox: &SandboxConfig{Enabled: true, Image: "img"}}
	name := docker.GenerateName(inst.ID, inst.Title)
	binds, seeds := docker.RefreshAgentConfigs(home, sandboxSeedDir(name), "")
	return ensureContainerRunning(context.Background(), inst, docker.NewContainer(name, "img"), nil, home, binds, seeds)
}

func dockerCalls(t *testing.T, state string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(state, "calls"))
	require.NoError(t, err)
	return strings.ReplaceAll(string(b), "\n", " ")
}

func TestEnsureContainerRunning_ChecksMountedSeed(t *testing.T) {
	state, home := fakeSandboxDocker(t)
	require.NoError(t, startFakeSandbox(t, home))
	source, err := os.ReadFile(filepath.Join(state, "source"))
	require.NoError(t, err)
	require.Contains(t, string(source), filepath.Join("agent-deck", "sandbox-seeds"))
	require.NotContains(t, dockerCalls(t, state), "rm")

	// Docker found another file in place of the seed: no tool may run there.
	state, home = fakeSandboxDocker(t)
	require.NoError(t, os.WriteFile(filepath.Join(state, "swap"), []byte("something else"), 0o600))
	require.ErrorContains(t, startFakeSandbox(t, home), "unexpected file")
	require.NoFileExists(t, filepath.Join(state, "exists"))
}

func TestEnsureContainerRunning_OldSeedMount(t *testing.T) {
	for _, running := range []bool{false, true} {
		state, home := fakeSandboxDocker(t)
		old := filepath.Join(home, ".claude", "sandbox", ".home-seeds", ".claude.json")
		require.NoError(t, os.WriteFile(filepath.Join(state, "exists"), nil, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(state, "source"), []byte(old), 0o600))
		if running {
			require.NoError(t, os.WriteFile(filepath.Join(state, "running"), nil, 0o600))
		}
		shared, err := docker.NewContainer("c", "img").HasSharedHomeSeed(context.Background())
		require.NoError(t, err)
		require.True(t, shared)

		require.NoError(t, startFakeSandbox(t, home))
		source, err := os.ReadFile(filepath.Join(state, "source"))
		require.NoError(t, err)
		if running {
			require.Equal(t, old, string(source), "a running container is left alone")
			require.NotContains(t, dockerCalls(t, state), "rm")
		} else {
			require.NotContains(t, string(source), ".home-seeds", "a stopped one is recreated with the new mount")
		}
	}
}
