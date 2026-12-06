//go:build unix

package security

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	got, err := AuthorizedKeys(Env{Home: home, DigestKey: fixtureDigestKey})
	for _, s := range got {
		if s.Kind == KindAuthorizedKey {
			t.Fatalf("a key read through a link out of home: %v", keysOf(got))
		}
	}
	if !errors.Is(err, errAuthorizedKeysOutsideHome) {
		t.Fatalf("want errAuthorizedKeysOutsideHome, got %v", err)
	}
}

// The unread link out of home is not only a probe status: it is a high
// signal under the in-home name (keys behind it may grant access), and the
// target path never appears. It reaches the report through Collect.
func TestAuthorizedKeysSymlinkOutOfHomeIsAHighSignal(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	outside := filepath.Join(base, "offhome-DIR", "keys-NAME")
	writeFile(t, outside, "ssh-ed25519 "+edBlob+" outside\n", 0o600)
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(home, ".ssh", "authorized_keys2")); err != nil {
		t.Fatal(err)
	}
	rep := Collect(context.Background(), Env{GOOS: "linux", ProcRoot: t.TempDir(), Home: home, Runner: &fakeRunner{}, JournalDirs: []string{t.TempDir()}, Now: func() time.Time { return now }})
	var found bool
	for _, s := range rep.Signals {
		if s.Kind == "authorized_keys_link" && s.Key == "~/.ssh/authorized_keys2" {
			found = true
			if s.Severity != SeverityHigh {
				t.Errorf("severity: want high, got %s", s.Severity)
			}
		}
	}
	if !found {
		t.Fatalf("want an authorized_keys_link signal for ~/.ssh/authorized_keys2, got %v", keysOf(rep.Signals))
	}
	blob, _ := json.Marshal(rep)
	if !strings.Contains(string(blob), `"symlink outside home"`) {
		t.Errorf("signal must carry the fixed note: %s", blob)
	}
	for _, leak := range []string{"offhome-DIR", "keys-NAME", base, edBlob} {
		if strings.Contains(string(blob), leak) {
			t.Errorf("report leaks %q: %s", leak, blob)
		}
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
	got, err := AuthorizedKeys(Env{Home: home, DigestKey: fixtureDigestKey})
	if err != nil || len(got) != 1 {
		t.Fatalf("want the one key and no error, got %v, %v", keysOf(got), err)
	}
}
