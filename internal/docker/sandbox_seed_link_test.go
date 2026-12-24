package docker

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// A link in place of the seed folder or the seed file is replaced by a plain
// entry; the file it points at keeps its content.
func TestRefreshAgentConfigs_HomeSeedDoesNotFollowLinks(t *testing.T) {
	for name, plant := range map[string]func(t *testing.T, seedDir, other string){
		"file": func(t *testing.T, seedDir, other string) {
			require.NoError(t, os.MkdirAll(seedDir, 0o700))
			require.NoError(t, os.Symlink(filepath.Join(other, ".claude.json"), filepath.Join(seedDir, ".claude.json")))
		},
		"folder": func(t *testing.T, seedDir, other string) {
			require.NoError(t, os.MkdirAll(filepath.Dir(seedDir), 0o700))
			require.NoError(t, os.Symlink(other, seedDir))
		},
	} {
		t.Run(name, func(t *testing.T) {
			homeDir, other := t.TempDir(), t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(homeDir, ".claude"), 0o755))
			otherFile := filepath.Join(other, ".claude.json")
			require.NoError(t, os.WriteFile(otherFile, []byte("keep"), 0o600))
			seedDir := filepath.Join(SandboxDir(homeDir, ".claude"), ".home-seeds")
			plant(t, seedDir, other)

			_, homeMounts := RefreshAgentConfigs(homeDir, filepath.Join(homeDir, "seeds", "c1"), "")

			got, err := os.ReadFile(otherFile)
			require.NoError(t, err)
			require.Equal(t, "keep", string(got))
			seedPath := filepath.Join(seedDir, ".claude.json")
			require.Len(t, homeMounts, 1)
			fi, err := os.Lstat(seedPath)
			require.NoError(t, err)
			require.True(t, fi.Mode().IsRegular())
			data, err := os.ReadFile(seedPath)
			require.NoError(t, err)
			require.Equal(t, claudeHomeSeed, string(data))
		})
	}
}

// Running containers have the seed file itself mounted, so a refresh must
// rewrite that file and not put a new one in its place. A sandbox folder that
// the user moved elsewhere with a link keeps working.
func TestRefreshAgentConfigs_HomeSeedKeepsFileAndLinkedSandboxDir(t *testing.T) {
	homeDir, moved := t.TempDir(), t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(homeDir, ".claude"), 0o755))
	require.NoError(t, os.Symlink(moved, SandboxDir(homeDir, ".claude")))
	_, homeMounts := RefreshAgentConfigs(homeDir, filepath.Join(homeDir, "seeds", "c1"), "")
	require.Len(t, homeMounts, 1)
	seedPath := filepath.Join(moved, ".home-seeds", ".claude.json")
	before, err := os.Stat(seedPath)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(seedPath, []byte(`{}`), 0o600))

	RefreshAgentConfigs(homeDir, filepath.Join(homeDir, "seeds", "c1"), "")
	after, err := os.Stat(seedPath)
	require.NoError(t, err)
	require.True(t, os.SameFile(before, after))
	data, err := os.ReadFile(seedPath)
	require.NoError(t, err)
	require.Equal(t, claudeHomeSeed, string(data))
}

// A write-once seed file is not written through a link; the entry stays.
func TestSyncAgentConfig_SeedFileDoesNotFollowLink(t *testing.T) {
	homeDir, other := t.TempDir(), t.TempDir()
	sandboxDir := SandboxDir(homeDir, ".tool")
	require.NoError(t, os.MkdirAll(sandboxDir, 0o700))
	target := filepath.Join(other, "new.json")
	require.NoError(t, os.Symlink(target, filepath.Join(sandboxDir, "seed.json")))

	_, err := SyncAgentConfig(homeDir, AgentConfigMount{
		hostRel:   ".tool",
		seedFiles: map[string]string{"seed.json": "{}", "plain.json": "{}"},
	})
	require.NoError(t, err)

	require.NoFileExists(t, target)
	got, err := os.Readlink(filepath.Join(sandboxDir, "seed.json"))
	require.NoError(t, err)
	require.Equal(t, target, got)
	require.FileExists(t, filepath.Join(sandboxDir, "plain.json"))
}

// A preserved file belongs to the sandbox even when the container made it a
// link that means nothing on the host. The host copy must not take its place.
// Other files are replaced as entries; a link's target keeps its content.
func TestSyncAgentConfig_FileCopiesDoNotFollowLinks(t *testing.T) {
	homeDir, other := t.TempDir(), t.TempDir()
	hostDir, sandboxDir := filepath.Join(homeDir, ".tool"), SandboxDir(homeDir, ".tool")
	require.NoError(t, os.MkdirAll(sandboxDir, 0o700))
	for _, name := range []string{"login.json", "settings.json"} {
		require.NoError(t, os.WriteFile(filepath.Join(hostDir, name), []byte("host"), 0o755))
	}
	kept := filepath.Join(other, "kept")
	require.NoError(t, os.WriteFile(kept, []byte("keep"), 0o600))
	require.NoError(t, os.Symlink("/only/in/container", filepath.Join(sandboxDir, "login.json")))
	require.NoError(t, os.Symlink(kept, filepath.Join(sandboxDir, "settings.json")))

	_, err := SyncAgentConfig(homeDir, AgentConfigMount{
		hostRel:       ".tool",
		skipEntries:   []string{"sandbox"},
		preserveFiles: []string{"login.json"},
	})
	require.NoError(t, err)

	link, err := os.Readlink(filepath.Join(sandboxDir, "login.json"))
	require.NoError(t, err, "the sandbox's own entry was replaced")
	require.Equal(t, "/only/in/container", link)
	fi, err := os.Lstat(filepath.Join(sandboxDir, "settings.json"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), fi.Mode())
	data, err := os.ReadFile(kept)
	require.NoError(t, err)
	require.Equal(t, "keep", string(data))
	entries, err := os.ReadDir(sandboxDir)
	require.NoError(t, err)
	require.Len(t, entries, 2, "temp file left behind")
}

// Host folders (plugins, skills) are copied into real folders of the sandbox. A
// link in place of one, at the top or further down, is replaced.
func TestSyncAgentConfig_FolderCopiesDoNotFollowLinks(t *testing.T) {
	for _, linked := range []string{"plugins", filepath.Join("plugins", "sub")} {
		t.Run(linked, func(t *testing.T) {
			homeDir, other := t.TempDir(), t.TempDir()
			hostDir, sandboxDir := filepath.Join(homeDir, ".tool"), SandboxDir(homeDir, ".tool")
			require.NoError(t, os.MkdirAll(filepath.Join(hostDir, "plugins", "sub"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(hostDir, "plugins", "sub", "p.txt"), []byte("host"), 0o644))
			require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(sandboxDir, linked)), 0o700))
			require.NoError(t, os.Symlink(other, filepath.Join(sandboxDir, linked)))

			_, err := SyncAgentConfig(homeDir, AgentConfigMount{
				hostRel:     ".tool",
				skipEntries: []string{"sandbox"},
				copyDirs:    []string{"plugins"},
			})
			require.NoError(t, err)

			entries, err := os.ReadDir(other)
			require.NoError(t, err)
			require.Empty(t, entries, "copied outside the sandbox folder")
			data, err := os.ReadFile(filepath.Join(sandboxDir, "plugins", "sub", "p.txt"))
			require.NoError(t, err)
			require.Equal(t, "host", string(data))
		})
	}
}

// Docker resolves a mount source itself after agent-deck wrote it, so no home
// seed may be mounted from a folder that containers can write to.
func TestRefreshAgentConfigs_HomeMountsOutsideSharedFolders(t *testing.T) {
	homeDir := t.TempDir()
	for _, m := range agentConfigMounts {
		require.NoError(t, os.MkdirAll(filepath.Join(homeDir, m.hostRel), 0o755))
	}
	bindMounts, homeMounts := RefreshAgentConfigs(homeDir, filepath.Join(homeDir, "seeds", "c1"), "")
	require.Len(t, bindMounts, len(agentConfigMounts))
	require.NotEmpty(t, homeMounts)
	for _, h := range homeMounts {
		for _, b := range bindMounts {
			require.False(t, pathWithin(h.hostPath, b.hostPath), "%s is below the shared folder %s", h.hostPath, b.hostPath)
		}
	}
	_, homeMounts = RefreshAgentConfigs(homeDir, "", "")
	require.Empty(t, homeMounts, "without a seed folder there is no fallback to the shared one")
}
