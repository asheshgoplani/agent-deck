package security

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A stored authorized_key row without key_lines (written before they
// existed) counts as widened by any current line, whatever the class says.
func TestLegacyRowWithoutKeyLinesWidens(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	key := parseKeyed([]byte("ssh-ed25519 "+edBlob+"\n"), "~/.ssh/authorized_keys")
	if _, err := Upsert(ctx, db, now.Add(-time.Hour), key); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE obs_security_signal SET meta_json = '{"forced_command":false}'`); err != nil {
		t.Fatal(err)
	}
	fresh, err := Upsert(ctx, db, now, key)
	if err != nil || len(fresh) != 1 || fresh[0].Severity != SeverityHigh || fresh[0].Change != ChangeWidened {
		t.Fatalf("legacy row: want one high widened alert, got %+v, %v", fresh, err)
	}
}

// A blob the strict decoder refuses but a lenient one reads (non-zero
// trailing bits, missing padding) is still listed, as uncertain: a key is
// never hidden because of how its base64 is spelled.
func TestNonCanonicalBase64KeyIsListedUncertain(t *testing.T) {
	nonCanon := strings.TrimSuffix(tinyRSABlob, "Q==") + "Y=="
	unpadded := strings.TrimRight(tinyRSABlob, "=")
	for name, line := range map[string]string{
		"non-zero trailing bits": "ssh-rsa " + nonCanon,
		"missing padding":        "ssh-rsa " + unpadded,
	} {
		t.Run(name, func(t *testing.T) {
			got := parseKeyed([]byte(`command="x" `+line+"\n"), "~/.ssh/authorized_keys")
			if len(got) != 1 {
				t.Fatalf("want the key listed, got %v", keysOf(got))
			}
			if got[0].Meta.ForcedCommand != nil || !hasUncertainLine(got[0].Meta.KeyLines) {
				t.Fatalf("want an uncertain line and unknown forced state, got %+v", got[0].Meta)
			}
		})
	}
}

// Only the permit value changes: an otherwise narrowing edit is high,
// because the line became uncertain.
func TestPermitValueAloneMakesTheLineUncertain(t *testing.T) {
	k := "ssh-ed25519 " + edBlob
	before := parseKeyed([]byte(`restrict,command="x" `+k+"\n"), "~/.ssh/authorized_keys")
	after := parseKeyed([]byte(`restrict,command="x",permitopen="a/b:22" `+k+"\n"), "~/.ssh/authorized_keys")
	if after[0].Meta.ForcedCommand != nil || !hasUncertainLine(after[0].Meta.KeyLines) {
		t.Fatalf("a permit value with '/' must make the line uncertain, got %+v", after[0].Meta)
	}
	got := upsertTwice(t, before, after)
	if len(got) != 1 || got[0].Severity != SeverityHigh {
		t.Fatalf("want one high alert, got %+v", got)
	}
}

// Past the read limit: the later key is not listed, the oversize signal is
// high and the probe is unavailable.
func TestAuthorizedKeysOversizeHidesNothingSilently(t *testing.T) {
	home := t.TempDir()
	junk := strings.Repeat("#", maxAuthorizedKeysSize) + "\n"
	writeFile(t, filepath.Join(home, ".ssh", "authorized_keys"), "ssh-ed25519 "+edBlob+"\n"+junk+"ssh-rsa "+tinyRSABlob+"\n", 0o600)
	rep := Collect(context.Background(), Env{GOOS: "linux", ProcRoot: t.TempDir(), Home: home, DigestKey: fixtureDigestKey, Runner: &fakeRunner{}, JournalDirs: []string{t.TempDir()}, Now: func() time.Time { return now }})
	var keys, oversize int
	for _, s := range rep.Signals {
		switch s.Kind {
		case KindAuthorizedKey:
			keys++
			if s.Meta.KeyType != "ssh-ed25519" {
				t.Errorf("a key past the limit was listed: %+v", s)
			}
		case KindAuthorizedKeysOversize:
			oversize++
			if s.Severity != SeverityHigh {
				t.Errorf("oversize severity: %s", s.Severity)
			}
		}
	}
	if keys != 1 || oversize != 1 {
		t.Fatalf("want one key and one oversize signal, got %d and %d", keys, oversize)
	}
	for _, p := range rep.Probes {
		if p.Name == probeAuthorizedKeys && p.Status != ProbeUnavailable {
			t.Errorf("authorized_keys probe: want unavailable, got %+v", p)
		}
	}
}
