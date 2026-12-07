package security

import (
	"encoding/base64"
	"testing"
)

// Sealed Claude r7: the parser stripped "webauthn-" from any type name, so
// a line sshd rejects (webauthn-ssh-ed25519) was read as a certain line of
// the real key and hid the key's later lines. A line is certain only when
// its type field is exactly the blob's own type or one of sshd's aliases
// for it; anything else is uncertain (fail-safe rule).
func TestWebauthnPrefixLineDoesNotHideWidening(t *testing.T) {
	k := "ssh-ed25519 " + edBlob
	bogus := `restrict,command="/bin/true" webauthn-` + k
	before := bogus + "\n" + `restrict,command="/usr/local/bin/backup" ` + k + "\n"
	after := bogus + "\n" + `command="/bin/bash",no-port-forwarding ` + k + "\n"
	got := upsertTwice(t, parseKeyed([]byte(before), "~/.ssh/authorized_keys"), parseKeyed([]byte(after), "~/.ssh/authorized_keys"))
	if len(got) != 1 || got[0].Severity != SeverityHigh || got[0].Change != ChangeWidened {
		t.Fatalf("want one high widened alert, got %+v", got)
	}
}

func TestKeyTypeFieldExactAllowlist(t *testing.T) {
	skEd := keyBlob("sk-ssh-ed25519@openssh.com", []byte(edRaw[len(edRaw)-32:]), []byte("ssh:"))
	b := base64.StdEncoding.EncodeToString
	for _, c := range []struct {
		name      string
		line      string
		blob      []byte
		uncertain bool
	}{
		{"own type", "ssh-ed25519 " + edBlob, edRaw, false},
		{"rsa-sha2-256", "rsa-sha2-256 " + b(rsaRaw), rsaRaw, false},
		{"rsa-sha2-512", "rsa-sha2-512 " + b(rsaRaw), rsaRaw, false},
		{"rsa-sha2-256 cert", "rsa-sha2-256-cert-v01@openssh.com " + b(rsaCertRaw), rsaCertRaw, false},
		{"rsa-sha2-512 cert", "rsa-sha2-512-cert-v01@openssh.com " + b(rsaCertRaw), rsaCertRaw, false},
		{"webauthn sk-ecdsa p256", "webauthn-sk-ecdsa-sha2-nistp256@openssh.com " + b(skRaw), skRaw, false},
		{"webauthn ed25519", "webauthn-ssh-ed25519 " + edBlob, edRaw, true},
		{"webauthn sk-ed25519", "webauthn-sk-ssh-ed25519@openssh.com " + b(skEd), skEd, true},
		{"webauthn ssh-rsa", "webauthn-ssh-rsa " + b(rsaRaw), rsaRaw, true},
		{"webauthn rsa-sha2-256", "webauthn-rsa-sha2-256 " + b(rsaRaw), rsaRaw, true},
		{"webauthn sk-ecdsa p384", "webauthn-sk-ecdsa-sha2-nistp384@openssh.com " + b(sk384Raw), sk384Raw, true},
		{"webauthn sk-ecdsa cert", "webauthn-sk-ecdsa-sha2-nistp256-cert-v01@openssh.com " + b(skCertRaw), skCertRaw, true},
		{"rsa-sha2-256 for an ed25519 blob", "rsa-sha2-256 " + edBlob, edRaw, true},
		{"type of another key", "ssh-rsa " + edBlob, edRaw, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := parseAuthorizedKeyLine(c.line)
			if !ok {
				t.Fatalf("the key must still be listed")
			}
			if got.fingerprint != fingerprint(c.blob) {
				t.Errorf("fingerprint: want the blob's, got %s", got.fingerprint)
			}
			if got.uncertain != c.uncertain {
				t.Errorf("uncertain: want %v, got %v", c.uncertain, got.uncertain)
			}
		})
	}
}
