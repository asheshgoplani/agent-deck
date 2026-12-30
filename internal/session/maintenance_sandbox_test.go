package session

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMaintenancePreservesStoppedSandboxes(t *testing.T) {
	daemon := t.TempDir()
	t.Setenv("PATH", daemon)
	t.Setenv("LAB", daemon)
	t.Setenv("AGENT_DECK_HOME", "")
	require.NoError(t, os.WriteFile(filepath.Join(daemon, "docker"), []byte(`#!/bin/sh
echo "$*" >> "$LAB/calls"
case "$1" in
 ps) echo agent-deck-alpha; echo agent-deck-beta; echo agent-deck-third ;;
 inspect) echo false ;;
 rm) for name do case "$name" in agent-deck-*) : > "$LAB/$name" ;; esac; done ;;
esac
`), 0700))
	first, second := t.TempDir(), t.TempDir()
	var files []string
	for _, row := range []struct{ home, profile, name string }{
		{first, "alpha", "agent-deck-alpha"}, {first, "beta", "agent-deck-beta"}, {second, "alpha", "agent-deck-third"},
	} {
		t.Setenv("HOME", row.home)
		for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME"} {
			t.Setenv(key, filepath.Join(row.home, key))
		}
		ClearUserConfigCache()
		store, err := NewStorageWithProfile(row.profile)
		require.NoError(t, err)
		inst := NewInstanceWithTool(row.name, row.home, "shell")
		inst.Status = StatusStopped
		inst.SandboxContainer = row.name
		require.NoError(t, store.Save([]*Instance{inst}))
		saved, err := store.Load()
		require.NoError(t, err)
		require.Len(t, saved, 1)
		require.Equal(t, StatusStopped, saved[0].Status)
		require.Equal(t, row.name, saved[0].SandboxContainer)
		require.NoError(t, store.Close())
		seed := sandboxSeedDir(row.name)
		require.NotEmpty(t, seed)
		require.NoError(t, os.MkdirAll(seed, 0700))
		for _, path := range []string{filepath.Join(daemon, row.name), filepath.Join(seed, "seed")} {
			require.NoError(t, os.WriteFile(path, []byte("only copy"), 0600))
			files = append(files, path)
		}
	}
	t.Cleanup(ClearUserConfigCache)
	require.True(t, GetDockerSettings().GetAutoCleanup())
	RunMaintenance(t.Context())
	for _, path := range files {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != "only copy" {
			t.Errorf("maintenance changed %s: %v", path, err)
		}
	}
	if calls, err := os.ReadFile(filepath.Join(daemon, "calls")); !os.IsNotExist(err) {
		t.Errorf("unexpected docker calls: %s (%v)", calls, err)
	}
}
