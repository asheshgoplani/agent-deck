package session

import (
	"os"
	"path/filepath"
	"testing"
)

// Regression for #2367: a global config reached through a symlink (the file
// itself, or a symlinked ~/.agent-deck from a dotfiles checkout) was not
// recognised as the global config during dir-local discovery, so it was
// re-read as a directory-local config and launching a worktree session failed
// with "invalid directory-local config".
func TestRegression_Issue2367_SymlinkedGlobalConfigIsNotDirLocal(t *testing.T) {
	// A [claude] section is valid globally but not in a dir-local file, so a
	// double-counted global config makes ResolveWorktreeSettingsForDir fail.
	const globalBody = "[claude]\nconfig_dir = \"/tmp/claude-2367\"\n"
	cases := []struct {
		name  string
		setup func(t *testing.T, home string)
	}{
		{
			name: "issue2367 config.toml is a symlink into dotfiles",
			setup: func(t *testing.T, home string) {
				real := filepath.Join(home, "dotfiles", "agent-deck.toml")
				mustWrite2367(t, real, globalBody)
				if err := os.MkdirAll(filepath.Join(home, ".agent-deck"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(real, filepath.Join(home, ".agent-deck", "config.toml")); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "issue2367 ~/.agent-deck is a symlinked directory",
			setup: func(t *testing.T, home string) {
				realDir := filepath.Join(home, "dotfiles", "agent-deck")
				mustWrite2367(t, filepath.Join(realDir, "config.toml"), globalBody)
				if err := os.Symlink(realDir, filepath.Join(home, ".agent-deck")); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "plain global config (control)",
			setup: func(t *testing.T, home string) {
				mustWrite2367(t, filepath.Join(home, ".agent-deck", "config.toml"), globalBody)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := setupDirLocalHome(t)
			tc.setup(t, home)
			ClearUserConfigCache()
			target := filepath.Join(home, "projects", "example", "main")
			if err := os.MkdirAll(target, 0o755); err != nil {
				t.Fatal(err)
			}

			paths, err := DiscoverDirLocalConfigPaths(target)
			if err != nil {
				t.Fatalf("DiscoverDirLocalConfigPaths: %v", err)
			}
			if len(paths) != 0 {
				t.Errorf("dir-local paths = %v, want none (the only config is the global one)", paths)
			}
			if _, _, _, err := ResolveWorktreeSettingsForDir(target); err != nil {
				t.Errorf("ResolveWorktreeSettingsForDir: %v (global config must not be validated as dir-local)", err)
			}
		})
	}
}

func mustWrite2367(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
