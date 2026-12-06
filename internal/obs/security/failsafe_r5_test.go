package security

import (
	"path/filepath"
	"strings"
	"testing"
)

// sshd splits a permit value with hpdelim2 (at the first ':' or '/', the
// host keeping its brackets) and checks the host length with the brackets.
// The parser does not copy that: a permit value with '/', '[' or ']' is
// uncertain (fail safe), so such a line never hides a wider line after it.
func TestPermitValuesSSHDSplitsDifferentlyAreUncertain(t *testing.T) {
	k := "ssh-ed25519 " + edBlob
	for _, v := range []string{
		`permitopen="a/b:22"`,
		`permitlisten="a/b:22"`,
		`permitopen="[` + strings.Repeat("a", 1023) + `]:22"`,
		`permitopen="[::1]:22"`,
	} {
		t.Run(v[:min(len(v), 40)], func(t *testing.T) {
			before := `restrict,command="x" ` + k
			after := `restrict,command="x",` + v + " " + k + "\n" + `restrict,command="y" ` + k
			got := upsertTwice(t, parseKeyed([]byte(before+"\n"), "~/.ssh/authorized_keys"), parseKeyed([]byte(after+"\n"), "~/.ssh/authorized_keys"))
			if len(got) != 1 || got[0].Severity != SeverityHigh {
				t.Fatalf("want one high alert, got %+v", got)
			}
		})
	}
}

// Keys past the 1 MiB read limit are not listed; the file itself is then a
// high signal (not only a probe status), so padding the file to hide a key
// still alerts.
func TestAuthorizedKeysOversizeIsAHighSignal(t *testing.T) {
	home := t.TempDir()
	junk := strings.Repeat("#", maxAuthorizedKeysSize) + "\n"
	writeFile(t, filepath.Join(home, ".ssh", "authorized_keys"), "ssh-ed25519 "+edBlob+"\n"+junk+"ssh-rsa "+tinyRSABlob+"\n", 0o600)
	got, _ := AuthorizedKeys(Env{Home: home, DigestKey: fixtureDigestKey})
	var found bool
	for _, s := range got {
		if s.Kind == "authorized_keys_oversize" && s.Key == "~/.ssh/authorized_keys" {
			found = s.Severity == SeverityHigh
		}
	}
	if !found {
		t.Fatalf("want a high authorized_keys_oversize signal, got %v", keysOf(got))
	}
}
