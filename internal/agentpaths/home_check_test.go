package agentpaths

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// prepareHomeDir is what stands between an AGENT_DECK_HOME another user can
// write and the commands its config.toml names.
func TestHomeOverride_CreatesMissingHomePrivate(t *testing.T) {
	setupHome(t)
	deck := filepath.Join(t.TempDir(), "new", "deck")
	t.Setenv(HomeEnv, deck)
	got, err := ConfigDir()
	if err != nil || got != deck {
		t.Fatalf("ConfigDir() = %q, %v; want %q", got, err, deck)
	}
	for _, dir := range []string{deck, filepath.Dir(deck)} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm&0o077 != 0 {
			t.Errorf("%s created with mode %04o, want no group/other bits", dir, perm)
		}
	}
}

func TestHomeOverride_RefusesUnsafeHome(t *testing.T) {
	setupHome(t)
	worldWritable := filepath.Join(t.TempDir(), "ww")
	if err := os.Mkdir(worldWritable, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(worldWritable, 0o1777); err != nil {
		t.Fatal(err)
	}
	notDir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	linkToWorldWritable := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(worldWritable, linkToWorldWritable); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ dir, want string }{
		"world-writable":         {worldWritable, "world-writable"},
		"not a directory":        {notDir, "not a directory"},
		"symlink to unsafe home": {linkToWorldWritable, "world-writable"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(HomeEnv, tc.dir)
			for fn, resolve := range map[string]func() (string, error){
				"ConfigDir": ConfigDir, "DataDir": DataDir, "CacheDir": CacheDir, "LegacyDir": LegacyDir,
			} {
				if got, err := resolve(); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("%s() = %q, %v; want an error naming %q", fn, got, err, tc.want)
				}
			}
		})
	}
}

func TestHomeOverride_AcceptsOwnHomeAndKeepsItsMode(t *testing.T) {
	setupHome(t)
	target := filepath.Join(t.TempDir(), "deck")
	if err := os.Mkdir(target, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o750); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "deck-link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{target, link} {
		t.Setenv(HomeEnv, dir)
		if got, err := DataDir(); err != nil || got != dir {
			t.Fatalf("DataDir() = %q, %v; want %q", got, err, dir)
		}
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o750 {
		t.Fatalf("an existing home's mode changed to %04o, want 0750 kept", perm)
	}
}

func TestHomeOverride_RefusesHomeOfAnotherUser(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("needs root to chown a directory to another uid")
	}
	setupHome(t)
	dir := filepath.Join(t.TempDir(), "foreign")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(dir, 65534, 65534); err != nil {
		t.Skipf("chown: %v", err)
	}
	t.Setenv(HomeEnv, dir)
	if got, err := ConfigDir(); err == nil || !strings.Contains(err.Error(), "owned by uid 65534") {
		t.Fatalf("ConfigDir() = %q, %v; want the foreign-owner refusal", got, err)
	}
}
