//go:build unix

package security

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Sealed Claude r8-1: restrict also sets sshd's "restricted" flag (it
// refuses tunnel forwarding and covers future restrictions), which no
// per-flag option turns back on. Dropping restrict while re-enabling its
// five flags widens.
func TestDroppingRestrictWidens(t *testing.T) {
	k := "ssh-ed25519 " + edBlob
	before := "restrict,pty,user-rc,agent-forwarding,port-forwarding,x11-forwarding " + k + "\n"
	got := upsertTwice(t, parseKeyed([]byte(before), "~/.ssh/authorized_keys"), parseKeyed([]byte(k+"\n"), "~/.ssh/authorized_keys"))
	if len(got) != 1 || got[0].Severity != SeverityHigh || got[0].Change != ChangeWidened {
		t.Fatalf("want one high widened alert, got %+v", got)
	}
}

// Sealed Claude r8-2: with StrictModes sshd skips an authorized_keys file
// that is group/world writable, owned by another user, or under such a
// directory up to home, and goes on to authorized_keys2. Lines of such a
// file are uncertain, so they never shadow later lines.
func TestStrictModesRefusableFileIsUncertain(t *testing.T) {
	k := "ssh-ed25519 " + edBlob
	for _, c := range []struct {
		name   string
		breakf func(t *testing.T, home string)
	}{
		{"group-writable authorized_keys", func(t *testing.T, home string) {
			chmod(t, filepath.Join(home, ".ssh", "authorized_keys"), 0o620)
		}},
		{"world-writable ~/.ssh", func(t *testing.T, home string) {
			chmod(t, filepath.Join(home, ".ssh"), 0o702)
		}},
		{"group-writable home", func(t *testing.T, home string) {
			chmod(t, home, 0o770)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			chmod(t, home, 0o700)
			writeFile(t, filepath.Join(home, ".ssh", "authorized_keys"), "no-agent-forwarding,no-pty "+k+"\n", 0o600)
			env := Env{GOOS: "linux", Home: home, DigestKey: fixtureDigestKey}
			first, err := AuthorizedKeys(env)
			if err != nil {
				t.Fatal(err)
			}
			if len(first) != 1 || first[0].Meta.ForcedCommand == nil {
				t.Fatalf("a safe file's line is certain: %+v", first)
			}
			c.breakf(t, home)
			writeFile(t, filepath.Join(home, ".ssh", "authorized_keys2"), k+"\n", 0o600)
			second, err := AuthorizedKeys(env)
			if err != nil {
				t.Fatal(err)
			}
			db := openDB(t)
			ctx := context.Background()
			if _, err := Upsert(ctx, db, now.Add(-time.Hour), first); err != nil {
				t.Fatal(err)
			}
			got, err := Upsert(ctx, db, now, second)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].Severity != SeverityHigh || got[0].Change != ChangeWidened {
				t.Fatalf("want one high widened alert, got %+v", got)
			}
			if got[0].Meta.ForcedCommand != nil {
				t.Errorf("forced state must be unknown for a file sshd may skip")
			}
		})
	}
}

func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}
