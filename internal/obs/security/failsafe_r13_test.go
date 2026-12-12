package security

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// Older sshd (OpenSSH 7.6 and before) split fields only at a space and
// accepted short type names (RSA, DSA, ED25519, ECDSA) in any case. The
// parser models OpenSSH 7.8+; anything older-only is handled fail safe:
// a tab between fields, or a type field that is not a known key type name
// but is followed by a parseable blob, makes the line uncertain, and the
// key is listed under the blob's fingerprint.
func TestOlderSshdSpellingsAreUncertain(t *testing.T) {
	for _, line := range []string{
		"ssh-ed25519\t" + edBlob,
		"ssh-ed25519 " + edBlob + "\tcomment",
		`restrict,command="/bin/true"` + "\tssh-ed25519 " + edBlob,
		"RSA " + rsaCanonB64 + " c",
		"Rsa " + rsaCanonB64,
		"ED25519 " + edBlob,
		"ed25519 " + edBlob,
		"DSA " + edBlob,
		"ECDSA " + edBlob,
		`restrict RSA ` + rsaCanonB64,
		"made-up-type " + edBlob,
	} {
		got, ok := parseAuthorizedKeyLine(line)
		if !ok || !got.uncertain {
			t.Errorf("%q: want the key listed as uncertain, got %+v %v", line, got, ok)
		}
	}
	// Leading and trailing tabs are skipped by every sshd: still certain.
	if got, ok := parseAuthorizedKeyLine("\tssh-ed25519 " + edBlob + "\t"); !ok || got.uncertain {
		t.Errorf("leading/trailing tabs must stay certain, got %+v %v", got, ok)
	}
	// The reviewer's repro: a tab-separated line in front of a restricted
	// one, then the restricted line loosened: high, not info.
	k := "ssh-ed25519 " + edBlob
	before := "ssh-ed25519\t" + edBlob + "\n" + `restrict,command="/bin/true" ` + k + "\n"
	after := "ssh-ed25519\t" + edBlob + "\n" + k + "\n"
	got := upsertTwice(t, parseKeyed([]byte(before), "~/.ssh/authorized_keys"), parseKeyed([]byte(after), "~/.ssh/authorized_keys"))
	if len(got) != 1 || got[0].Severity != SeverityHigh || got[0].Change != ChangeWidened {
		t.Fatalf("want one high widened alert, got %+v", got)
	}
	// A short-name line is listed (it was dropped before).
	if sigs := parseKeyed([]byte("RSA "+rsaCanonB64+" c\n"), "~/.ssh/authorized_keys"); len(sigs) != 1 || sigs[0].Key != rsaCanonFP {
		t.Fatalf("want the key listed under its fingerprint, got %+v", sigs)
	}
}

// Codex r12 (minor): the /proc socket-owner scan listed /proc and each
// fd directory whole. Both listings are capped.
func TestSocketOwnerScanIsCapped(t *testing.T) {
	root := t.TempDir()
	for pid := 1; pid <= 3; pid++ {
		dir := filepath.Join(root, fmt.Sprint(pid))
		writeFile(t, filepath.Join(dir, "comm"), fmt.Sprintf("p%d\n", pid), 0o600)
		if err := os.MkdirAll(filepath.Join(dir, "fd"), 0o700); err != nil {
			t.Fatal(err)
		}
		for fd := 0; fd < 3; fd++ {
			if err := os.Symlink(fmt.Sprintf("socket:[%d%d]", pid, fd), filepath.Join(dir, "fd", fmt.Sprint(fd))); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := socketOwners(root); len(got) != 9 {
		t.Fatalf("uncapped: want 9 sockets, got %v", got)
	}
	old := maxProcDirEntries
	maxProcDirEntries = 2
	defer func() { maxProcDirEntries = old }()
	if got := socketOwners(root); len(got) > 4 {
		t.Fatalf("capped at 2 pids x 2 fds: want at most 4 sockets, got %d (%v)", len(got), got)
	}
}
