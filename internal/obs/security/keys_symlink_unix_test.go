//go:build unix

package security

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// sshd follows a symlinked authorized_keys, but the probe reads only inside
// home: a link that resolves out of home is not opened, and the probe says
// so instead of returning a clean, empty result.
func TestAuthorizedKeysSymlinkOutOfHomeIsNotRead(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	outside := filepath.Join(base, "outside", "keys")
	writeFile(t, outside, "ssh-ed25519 "+edBlob+" outside\n", 0o600)
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(home, ".ssh", "authorized_keys")); err != nil {
		t.Fatal(err)
	}
	got, err := AuthorizedKeys(Env{Home: home})
	if len(got) != 0 {
		t.Fatalf("a key read through a link out of home: %v", keysOf(got))
	}
	if !errors.Is(err, errAuthorizedKeysOutsideHome) {
		t.Fatalf("want errAuthorizedKeysOutsideHome, got %v", err)
	}
}

// A link that stays inside home is read, as sshd would.
func TestAuthorizedKeysSymlinkInsideHomeIsRead(t *testing.T) {
	home := t.TempDir()
	target := filepath.Join(home, "dotfiles", "authorized_keys")
	writeFile(t, target, "ssh-ed25519 "+edBlob+" inside\n", 0o600)
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(home, ".ssh", "authorized_keys")); err != nil {
		t.Fatal(err)
	}
	got, err := AuthorizedKeys(Env{Home: home})
	if err != nil || len(got) != 1 {
		t.Fatalf("want the one key and no error, got %v, %v", keysOf(got), err)
	}
}
