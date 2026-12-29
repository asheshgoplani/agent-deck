package docker

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSyncAgentConfig_CopiesFiles(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	hostDir := filepath.Join(homeDir, ".claude")
	require.NoError(t, os.MkdirAll(hostDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(hostDir, "config.json"), []byte(`{"key":"val"}`), 0o644))

	// Subdirectory should NOT be copied (not in copyDirs).
	require.NoError(t, os.Mkdir(filepath.Join(hostDir, "subdir"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(hostDir, "subdir", "nested.txt"), []byte("nested"), 0o644))

	mount := AgentConfigMount{hostRel: ".claude"}
	sandboxDir, err := SyncAgentConfig(homeDir, mount)
	require.NoError(t, err)

	// File should be copied.
	data, err := os.ReadFile(filepath.Join(sandboxDir, "config.json"))
	require.NoError(t, err)
	require.Equal(t, `{"key":"val"}`, string(data))

	// Subdirectory should NOT be copied.
	_, err = os.Stat(filepath.Join(sandboxDir, "subdir"))
	require.True(t, os.IsNotExist(err))
}

func TestSyncAgentConfig_SkipsEntries(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	hostDir := filepath.Join(homeDir, ".claude")
	require.NoError(t, os.MkdirAll(hostDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(hostDir, "keep.txt"), []byte("keep"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(hostDir, "skip-me.txt"), []byte("skip"), 0o644))

	mount := AgentConfigMount{
		hostRel:     ".claude",
		skipEntries: []string{"skip-me.txt"},
	}
	_, err := SyncAgentConfig(homeDir, mount)
	require.NoError(t, err)

	sandboxDir := SandboxDir(homeDir, ".claude")
	_, err = os.ReadFile(filepath.Join(sandboxDir, "keep.txt"))
	require.NoError(t, err)

	_, err = os.Stat(filepath.Join(sandboxDir, "skip-me.txt"))
	require.True(t, os.IsNotExist(err))
}

func TestSyncAgentConfig_SeedFilesWriteOnce(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	hostDir := filepath.Join(homeDir, ".claude")
	require.NoError(t, os.MkdirAll(hostDir, 0o755))

	mount := AgentConfigMount{
		hostRel: ".claude",
		seedFiles: map[string]string{
			"seed.json": `{"seeded":true}`,
		},
	}

	// First sync writes the seed file.
	sandboxDir, err := SyncAgentConfig(homeDir, mount)
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(sandboxDir, "seed.json"))
	require.NoError(t, err)
	require.Equal(t, `{"seeded":true}`, string(data))

	// Simulate container modifying the seed file.
	require.NoError(t, os.WriteFile(filepath.Join(sandboxDir, "seed.json"), []byte("container-modified"), 0o644))

	// Second sync should NOT overwrite the existing seed file.
	_, err = SyncAgentConfig(homeDir, mount)
	require.NoError(t, err)

	data, err = os.ReadFile(filepath.Join(sandboxDir, "seed.json"))
	require.NoError(t, err)
	require.Equal(t, "container-modified", string(data))
}

func TestSyncAgentConfig_HostOverwritesNonSeedFiles(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	hostDir := filepath.Join(homeDir, ".claude")
	require.NoError(t, os.MkdirAll(hostDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(hostDir, "creds.json"), []byte("v1"), 0o644))

	mount := AgentConfigMount{hostRel: ".claude"}

	// First sync.
	sandboxDir, err := SyncAgentConfig(homeDir, mount)
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(sandboxDir, "creds.json"))
	require.NoError(t, err)
	require.Equal(t, "v1", string(data))

	// Update host file.
	require.NoError(t, os.WriteFile(filepath.Join(hostDir, "creds.json"), []byte("v2"), 0o644))

	// Second sync should pick up the change.
	_, err = SyncAgentConfig(homeDir, mount)
	require.NoError(t, err)

	data, err = os.ReadFile(filepath.Join(sandboxDir, "creds.json"))
	require.NoError(t, err)
	require.Equal(t, "v2", string(data))
}

func TestSyncAgentConfig_CopyDirsRecursive(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	hostDir := filepath.Join(homeDir, ".claude")
	pluginsDir := filepath.Join(hostDir, "plugins")
	require.NoError(t, os.MkdirAll(filepath.Join(pluginsDir, "myplugin"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(pluginsDir, "myplugin", "init.js"), []byte("plugin"), 0o644))

	// Also create a directory NOT in copyDirs.
	require.NoError(t, os.MkdirAll(filepath.Join(hostDir, "cache"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(hostDir, "cache", "c.txt"), []byte("c"), 0o644))

	mount := AgentConfigMount{
		hostRel:  ".claude",
		copyDirs: []string{"plugins"},
	}
	sandboxDir, err := SyncAgentConfig(homeDir, mount)
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(sandboxDir, "plugins", "myplugin", "init.js"))
	require.NoError(t, err)
	require.Equal(t, "plugin", string(data))

	// Unlisted directory should not be copied.
	_, err = os.Stat(filepath.Join(sandboxDir, "cache"))
	require.True(t, os.IsNotExist(err))
}

func TestSyncAgentConfig_FollowsSymlinks(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	hostDir := filepath.Join(homeDir, ".claude")
	require.NoError(t, os.MkdirAll(hostDir, 0o755))

	// Create a real directory INSIDE the host dir and symlink to it.
	realDir := filepath.Join(hostDir, "real-skills")
	require.NoError(t, os.MkdirAll(realDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(realDir, "skill.yaml"), []byte("skill"), 0o644))
	require.NoError(t, os.Symlink(realDir, filepath.Join(hostDir, "skills")))

	// Also create a symlinked file within the host dir.
	realFile := filepath.Join(hostDir, "real-config.json")
	require.NoError(t, os.WriteFile(realFile, []byte("symlinked"), 0o644))
	require.NoError(t, os.Symlink(realFile, filepath.Join(hostDir, "config.json")))

	mount := AgentConfigMount{
		hostRel:     ".claude",
		copyDirs:    []string{"skills"},
		skipEntries: []string{"sandbox", "real-skills"},
	}
	sandboxDir, err := SyncAgentConfig(homeDir, mount)
	require.NoError(t, err)

	// Symlinked directory within host dir should be copied recursively.
	data, err := os.ReadFile(filepath.Join(sandboxDir, "skills", "skill.yaml"))
	require.NoError(t, err)
	require.Equal(t, "skill", string(data))

	// Symlinked file within host dir should be copied as a file.
	data, err = os.ReadFile(filepath.Join(sandboxDir, "config.json"))
	require.NoError(t, err)
	require.Equal(t, "symlinked", string(data))
}

func TestSyncAgentConfig_RejectsExternalSymlinks(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	hostDir := filepath.Join(homeDir, ".claude")
	require.NoError(t, os.MkdirAll(hostDir, 0o755))

	// Create a symlink pointing outside the host dir.
	externalDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(externalDir, "secret.txt"), []byte("secret"), 0o644))
	require.NoError(t, os.Symlink(filepath.Join(externalDir, "secret.txt"), filepath.Join(hostDir, "secret.txt")))

	// Also create a valid local file so we can verify sync still works.
	require.NoError(t, os.WriteFile(filepath.Join(hostDir, "local.txt"), []byte("local"), 0o644))

	mount := AgentConfigMount{
		hostRel:     ".claude",
		skipEntries: []string{"sandbox"},
	}
	sandboxDir, err := SyncAgentConfig(homeDir, mount)
	require.NoError(t, err)

	// External symlink should be rejected.
	_, err = os.ReadFile(filepath.Join(sandboxDir, "secret.txt"))
	require.Error(t, err)

	// Local file should still be copied.
	data, err := os.ReadFile(filepath.Join(sandboxDir, "local.txt"))
	require.NoError(t, err)
	require.Equal(t, "local", string(data))
}

func TestRefreshAgentConfigs_ReturnsMounts(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	// Create a host config dir for claude.
	hostDir := filepath.Join(homeDir, ".claude")
	require.NoError(t, os.MkdirAll(hostDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(hostDir, "settings.json"), []byte("{}"), 0o644))

	bindMounts, homeMounts := RefreshAgentConfigs(homeDir, filepath.Join(homeDir, "seeds", "c1"), "")

	// Claude sandbox should have been created as a bind mount.
	require.NotEmpty(t, bindMounts)

	// Home seed file (.claude.json) should be in homeMounts, stored in the seed folder.
	require.NotEmpty(t, homeMounts)
	found := false
	for _, m := range homeMounts {
		if m.containerPath == "/root/.claude.json" {
			found = true
			require.Equal(t, filepath.Join(homeDir, "seeds", "c1", ".claude.json"), m.hostPath)
			data, err := os.ReadFile(m.hostPath)
			require.NoError(t, err)
			require.Equal(t, claudeHomeSeed, string(data))
		}
	}
	require.True(t, found)
}

func TestRefreshAgentConfigs_SkipsMissingHostDirs(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	// Don't create any host dirs.
	bindMounts, _ := RefreshAgentConfigs(homeDir, filepath.Join(homeDir, "seeds", "c1"), "")

	// All tools should be skipped.
	require.Empty(t, bindMounts)
}

func TestRefreshAgentConfigs_PreservesContainerState(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	hostDir := filepath.Join(homeDir, ".claude")
	require.NoError(t, os.MkdirAll(hostDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(hostDir, "host.txt"), []byte("host"), 0o644))

	RefreshAgentConfigs(homeDir, filepath.Join(homeDir, "seeds", "c1"), "")

	// Simulate a container writing a file to the sandbox dir.
	sandboxDir := SandboxDir(homeDir, ".claude")
	require.NoError(t, os.WriteFile(filepath.Join(sandboxDir, "container-only.txt"), []byte("runtime"), 0o644))

	// Refresh — container-written files should survive since sandbox is shared.
	RefreshAgentConfigs(homeDir, filepath.Join(homeDir, "seeds", "c1"), "")

	// Host file should be updated.
	data, err := os.ReadFile(filepath.Join(sandboxDir, "host.txt"))
	require.NoError(t, err)
	require.Equal(t, "host", string(data))

	// Container-written file should still exist.
	data, err = os.ReadFile(filepath.Join(sandboxDir, "container-only.txt"))
	require.NoError(t, err)
	require.Equal(t, "runtime", string(data))
}

func TestRefreshAgentConfigs_HomeSeedFilesAlwaysRewritten(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()

	hostDir := filepath.Join(homeDir, ".claude")
	require.NoError(t, os.MkdirAll(hostDir, 0o755))

	// First sync writes the home seed file, and the copy for older containers.
	_, homeMounts := RefreshAgentConfigs(homeDir, filepath.Join(homeDir, "seeds", "c1"), "")
	require.NotEmpty(t, homeMounts)

	seedPaths := []string{homeMounts[0].hostPath, filepath.Join(SandboxDir(homeDir, ".claude"), ".home-seeds", ".claude.json")}

	// Simulate the container overwriting the seed file (dropping bootstrap flags).
	for _, p := range seedPaths {
		require.NoError(t, os.WriteFile(p, []byte(`{"oauthAccount":"x"}`), 0o644))
	}

	// Second sync should overwrite with the original seed content.
	_, homeMounts = RefreshAgentConfigs(homeDir, filepath.Join(homeDir, "seeds", "c1"), "")
	require.NotEmpty(t, homeMounts)

	for _, p := range seedPaths {
		data, err := os.ReadFile(p)
		require.NoError(t, err)
		require.Equal(t, claudeHomeSeed, string(data))
	}
}

// TestClaudeHomeSeed_PreTrustsWorkspace parses the seed and asserts it actually
// pre-trusts the container workspace at startup, rather than relying on a
// circular whole-string match against the const. Keyed on containerWorkDir so
// the seed and the mount target cannot silently diverge.
func TestClaudeHomeSeed_PreTrustsWorkspace(t *testing.T) {
	t.Parallel()

	var seed struct {
		HasCompletedOnboarding bool `json:"hasCompletedOnboarding"`
		Projects               map[string]struct {
			HasTrustDialogAccepted bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	require.NoError(t, json.Unmarshal([]byte(claudeHomeSeed), &seed))
	require.True(t, seed.HasCompletedOnboarding, "seed must keep global onboarding")

	ws, ok := seed.Projects[containerWorkDir]
	require.True(t, ok, "seed must pre-trust the container workdir %q", containerWorkDir)
	require.True(t, ws.HasTrustDialogAccepted, "%q must be trusted at startup for project-scope plugins to load", containerWorkDir)
}

func TestSyncAgentConfig_PreserveFiles(t *testing.T) {
	t.Parallel()

	homeDir := t.TempDir()
	hostDir := filepath.Join(homeDir, ".claude")
	require.NoError(t, os.MkdirAll(hostDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(hostDir, ".credentials.json"), []byte("host-creds"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(hostDir, "settings.json"), []byte("host-settings"), 0o644))

	mount := AgentConfigMount{
		hostRel:       ".claude",
		preserveFiles: []string{".credentials.json"},
	}

	// First sync copies everything.
	sandboxDir, err := SyncAgentConfig(homeDir, mount)
	require.NoError(t, err)

	data, err := os.ReadFile(filepath.Join(sandboxDir, ".credentials.json"))
	require.NoError(t, err)
	require.Equal(t, "host-creds", string(data))

	// Simulate container modifying the preserved file.
	require.NoError(t, os.WriteFile(filepath.Join(sandboxDir, ".credentials.json"), []byte("container-creds"), 0o644))

	// Update host file — non-preserved file should update.
	require.NoError(t, os.WriteFile(filepath.Join(hostDir, "settings.json"), []byte("host-settings-v2"), 0o644))

	// Second sync should NOT overwrite the preserved file.
	_, err = SyncAgentConfig(homeDir, mount)
	require.NoError(t, err)

	data, err = os.ReadFile(filepath.Join(sandboxDir, ".credentials.json"))
	require.NoError(t, err)
	require.Equal(t, "container-creds", string(data))

	// Non-preserved file should be updated.
	data, err = os.ReadFile(filepath.Join(sandboxDir, "settings.json"))
	require.NoError(t, err)
	require.Equal(t, "host-settings-v2", string(data))
}

func TestSandboxDir(t *testing.T) {
	t.Parallel()

	dir := SandboxDir("/home/user", ".claude")
	require.Equal(t, "/home/user/.claude/sandbox", dir)
}

func TestCopyDirRecursive(t *testing.T) {
	t.Parallel()

	src := t.TempDir()
	dst := filepath.Join(t.TempDir(), "dest")

	// Build a small directory tree.
	require.NoError(t, os.MkdirAll(filepath.Join(src, "a", "b"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(src, "top.txt"), []byte("top"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "a", "mid.txt"), []byte("mid"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(src, "a", "b", "deep.txt"), []byte("deep"), 0o644))

	parent, err := os.OpenRoot(filepath.Dir(dst))
	require.NoError(t, err)
	defer parent.Close()
	require.NoError(t, copyDirRecursive(src, parent, filepath.Base(dst)))

	data, err := os.ReadFile(filepath.Join(dst, "top.txt"))
	require.NoError(t, err)
	require.Equal(t, "top", string(data))

	data, err = os.ReadFile(filepath.Join(dst, "a", "mid.txt"))
	require.NoError(t, err)
	require.Equal(t, "mid", string(data))

	data, err = os.ReadFile(filepath.Join(dst, "a", "b", "deep.txt"))
	require.NoError(t, err)
	require.Equal(t, "deep", string(data))
}

func TestPathWithin(t *testing.T) {
	t.Parallel()

	// Create a real directory so EvalSymlinks works (needed on macOS /var → /private/var).
	parent := t.TempDir()

	t.Run("child inside parent", func(t *testing.T) {
		t.Parallel()
		child := filepath.Join(parent, "sub", "file.txt")
		require.NoError(t, os.MkdirAll(filepath.Dir(child), 0o755))
		require.NoError(t, os.WriteFile(child, []byte("x"), 0o644))
		require.True(t, pathWithin(child, parent))
	})

	t.Run("child equals parent", func(t *testing.T) {
		t.Parallel()
		require.True(t, pathWithin(parent, parent))
	})

	t.Run("child outside parent", func(t *testing.T) {
		t.Parallel()
		other := t.TempDir()
		require.False(t, pathWithin(other, parent))
	})

	t.Run("dotdot-prefixed directory name is valid", func(t *testing.T) {
		t.Parallel()
		// A directory named "..foo" is a legitimate name, not a traversal.
		dotdotDir := filepath.Join(parent, "..foo")
		require.NoError(t, os.MkdirAll(dotdotDir, 0o755))
		require.True(t, pathWithin(dotdotDir, parent))
	})
}

func TestResolveAndValidateSymlink(t *testing.T) {
	t.Parallel()

	t.Run("valid symlink within boundary", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		target := filepath.Join(dir, "real.txt")
		require.NoError(t, os.WriteFile(target, []byte("data"), 0o644))
		link := filepath.Join(dir, "link.txt")
		require.NoError(t, os.Symlink(target, link))

		resolved, err := resolveAndValidateSymlink(link, dir)
		require.NoError(t, err)
		// EvalSymlinks may resolve macOS /var → /private/var, so compare
		// the resolved target rather than the raw path.
		wantResolved, resolveErr := filepath.EvalSymlinks(target)
		require.NoError(t, resolveErr)
		require.Equal(t, wantResolved, resolved)
	})

	t.Run("symlink outside boundary", func(t *testing.T) {
		t.Parallel()
		boundary := t.TempDir()
		external := t.TempDir()
		target := filepath.Join(external, "secret.txt")
		require.NoError(t, os.WriteFile(target, []byte("secret"), 0o644))
		link := filepath.Join(boundary, "escape.txt")
		require.NoError(t, os.Symlink(target, link))

		_, err := resolveAndValidateSymlink(link, boundary)
		require.Error(t, err)
		require.Contains(t, err.Error(), "outside boundary")
	})

	t.Run("broken symlink", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		link := filepath.Join(dir, "broken.txt")
		require.NoError(t, os.Symlink("/nonexistent/target", link))

		_, err := resolveAndValidateSymlink(link, dir)
		require.Error(t, err)
		require.Contains(t, err.Error(), "cannot resolve")
	})

	t.Run("regular file (no symlink)", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		file := filepath.Join(dir, "regular.txt")
		require.NoError(t, os.WriteFile(file, []byte("data"), 0o644))

		resolved, err := resolveAndValidateSymlink(file, dir)
		require.NoError(t, err)
		// On macOS, TempDir is under /var which symlinks to /private/var.
		// EvalSymlinks resolves this, so compare against the resolved path.
		expected, err := filepath.EvalSymlinks(file)
		require.NoError(t, err)
		require.Equal(t, expected, resolved)
	})
}

// fakeKeychain installs a Keychain reader that returns fixed fake tokens and
// counts calls. Not parallel-safe: it swaps a package-level hook.
func fakeKeychain(t *testing.T, secret string) *int {
	t.Helper()
	calls := 0
	orig := keychainReader
	keychainReader = func(string) (string, error) {
		calls++
		return secret, nil
	}
	t.Cleanup(func() { keychainReader = orig })
	return &calls
}

func claudeKeychainMount() AgentConfigMount {
	return AgentConfigMount{
		hostRel:       ".claude",
		preserveFiles: []string{".credentials.json"},
		keychainCredential: &keychainEntry{
			service:  "fake-service",
			filename: ".credentials.json",
		},
	}
}

// Issue #2153: the sandbox credential file is canonical once it exists. Re-extracting
// the Keychain token on every start forks the OAuth refresh chain (the refresh token
// is single-use), so the host and the sandbox invalidate each other.
func TestSyncAgentConfig_KeychainSkippedWhenSandboxCredentialExists(t *testing.T) {
	homeDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(homeDir, ".claude"), 0o755))
	calls := fakeKeychain(t, `{"fake":"host-chain-token"}`)

	sandboxDir := SandboxDir(homeDir, ".claude")
	require.NoError(t, os.MkdirAll(sandboxDir, 0o700))
	credPath := filepath.Join(sandboxDir, ".credentials.json")
	require.NoError(t, os.WriteFile(credPath, []byte(`{"fake":"sandbox-chain-token"}`), 0o600))

	_, err := SyncAgentConfig(homeDir, claudeKeychainMount(), WithKeychainSeed())
	require.NoError(t, err)

	data, err := os.ReadFile(credPath)
	require.NoError(t, err)
	require.Equal(t, `{"fake":"sandbox-chain-token"}`, string(data), "existing sandbox credential must stay canonical")
	require.Equal(t, 0, *calls, "Keychain must not be read when the sandbox already owns a credential")
}

// Issue #2153: by default the sandbox never receives a copy of the host's token.
// It obtains its own credential (/login inside the sandbox, or an env token), so
// the host and the sandbox never share a refresh chain.
func TestSyncAgentConfig_KeychainNotReadByDefault(t *testing.T) {
	homeDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(homeDir, ".claude"), 0o755))
	calls := fakeKeychain(t, `{"fake":"host-chain-token"}`)

	sandboxDir, err := SyncAgentConfig(homeDir, claudeKeychainMount())
	require.NoError(t, err)

	require.Equal(t, 0, *calls, "Keychain must not be read unless seeding is opted in")
	_, err = os.Stat(filepath.Join(sandboxDir, ".credentials.json"))
	require.True(t, os.IsNotExist(err), "no credential may be copied into the sandbox by default")
}

// Opt-in path (seed_credentials_from_keychain): a one-time seed, documented as
// forking the host chain once.
func TestSyncAgentConfig_KeychainSeedsSandboxCredentialOnce(t *testing.T) {
	homeDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(homeDir, ".claude"), 0o755))
	fakeKeychain(t, `{"fake":"host-token-v1"}`)

	sandboxDir, err := SyncAgentConfig(homeDir, claudeKeychainMount(), WithKeychainSeed())
	require.NoError(t, err)
	credPath := filepath.Join(sandboxDir, ".credentials.json")

	data, err := os.ReadFile(credPath)
	require.NoError(t, err)
	require.Equal(t, `{"fake":"host-token-v1"}`, string(data), "first start seeds the sandbox from the Keychain")
	info, err := os.Stat(credPath)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	// Host chain rotates; a later start must not re-fork it into the sandbox.
	fakeKeychain(t, `{"fake":"host-token-v2"}`)
	_, err = SyncAgentConfig(homeDir, claudeKeychainMount(), WithKeychainSeed())
	require.NoError(t, err)
	data, err = os.ReadFile(credPath)
	require.NoError(t, err)
	require.Equal(t, `{"fake":"host-token-v1"}`, string(data), "second start must keep the sandbox-owned credential")
}

// Two session starts can race between the existence check and the write. The
// loser must never replace a credential another sandbox refresher now owns.
func TestExtractKeychainCredential_NeverOverwritesConcurrentOwner(t *testing.T) {
	dest := filepath.Join(t.TempDir(), ".credentials.json")
	orig := keychainReader
	keychainReader = func(string) (string, error) {
		// Simulate another sync landing its file while we were reading the Keychain.
		require.NoError(t, os.WriteFile(dest, []byte(`{"fake":"other-owner"}`), 0o600))
		return `{"fake":"late-copy"}`, nil
	}
	t.Cleanup(func() { keychainReader = orig })

	require.NoError(t, extractKeychainCredential("fake-service", dest))

	data, err := os.ReadFile(dest)
	require.NoError(t, err)
	require.Equal(t, `{"fake":"other-owner"}`, string(data))
}

func TestExtractKeychainCredential_AbsentEntryWritesNothing(t *testing.T) {
	dest := filepath.Join(t.TempDir(), ".credentials.json")
	fakeKeychain(t, "")

	require.NoError(t, extractKeychainCredential("fake-service", dest))
	_, err := os.Stat(dest)
	require.True(t, os.IsNotExist(err), "no Keychain entry must not create a credential file")
}
