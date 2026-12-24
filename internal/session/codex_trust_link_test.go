package session

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/docker"
	"github.com/stretchr/testify/require"
)

// Sandboxes can write to the shared Codex folder. A link left there must not lead
// the trust entry, or its lock, to another place.
func TestPreAcceptCodexSandboxWorkspaceTrust_DoesNotFollowLinks(t *testing.T) {
	for _, tc := range []struct {
		name, link string
		exists     bool
	}{
		{"existing file", "config.toml", true},
		{"missing file", "config.toml", false},
		{"lock", "config.toml.lock", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
			shared := docker.SandboxDir(home, ".codex")
			require.NoError(t, os.MkdirAll(shared, 0o700))
			target := filepath.Join(t.TempDir(), "other.toml")
			if tc.exists {
				require.NoError(t, os.WriteFile(target, []byte("keep = 1\n"), 0o600))
			}
			require.NoError(t, os.Symlink(target, filepath.Join(shared, tc.link)))

			require.NoError(t, PreAcceptCodexSandboxWorkspaceTrust(home))

			if tc.exists {
				got, err := os.ReadFile(target)
				require.NoError(t, err)
				require.Equal(t, "keep = 1\n", string(got))
			} else {
				require.NoFileExists(t, target)
			}
			fi, err := os.Lstat(filepath.Join(shared, "config.toml"))
			require.NoError(t, err)
			require.True(t, fi.Mode().IsRegular())
			got, err := os.ReadFile(filepath.Join(shared, "config.toml"))
			require.NoError(t, err)
			require.Contains(t, string(got), `trust_level = "trusted"`)
		})
	}
}
