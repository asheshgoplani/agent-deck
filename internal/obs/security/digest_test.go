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

// fixtureDigestKey keys option-value digests in tests (fixture, not a
// secret).
var fixtureDigestKey = []byte("fixture-digest-key-0123456789abc")

// Option values are compared by a keyed digest: a forced command, from=
// or expiry-time= value change alerts high, and the value text never
// reaches the signal, its JSON or the stored row.
func TestAuthorizedKeyOptionValueChangeAlerts(t *testing.T) {
	k := "ssh-ed25519 " + edBlob
	for _, c := range []struct{ name, before, after string }{
		{"forced command changed", `command="rrsync -ro /backup-SECRETCMD"`, `command="/bin/bash-SECRETCMD2"`},
		{"from= changed", `from="10.0.0.1"`, `from="*"`},
		{"expiry-time extended", `expiry-time="20270101"`, `expiry-time="29991231"`},
		{"permitopen widened", `permitopen="h:1"`, `permitopen="h:1",permitopen="h:2"`},
		{"tunnel changed", `tunnel="1"`, `tunnel="2"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			path := filepath.Join(home, ".ssh", "authorized_keys")
			writeFile(t, path, c.before+" "+k+"\n", 0o600)
			env := Env{Home: home, DigestKey: fixtureDigestKey}
			first, err := AuthorizedKeys(env)
			if err != nil || len(first) != 1 {
				t.Fatalf("before: %v, %v", keysOf(first), err)
			}
			writeFile(t, path, c.after+" "+k+"\n", 0o600)
			second, err := AuthorizedKeys(env)
			if err != nil || len(second) != 1 {
				t.Fatalf("after: %v, %v", keysOf(second), err)
			}
			got := upsertTwice(t, first, second)
			if len(got) != 1 || got[0].Severity != SeverityHigh {
				t.Fatalf("want one high alert, got %+v", got)
			}
			blob, _ := json.Marshal(append(first, second...))
			for _, leak := range []string{"rrsync", "SECRETCMD", "bash", "10.0.0.1", "20270101", "29991231", "h:1", "h:2"} {
				if strings.Contains(string(blob), leak) {
					t.Errorf("signal leaks option text %q: %s", leak, blob)
				}
			}
		})
	}
}

// Another key gives other digests: the stored tokens are useless without
// the key, which never lives in the table.
func TestOptionDigestDependsOnKey(t *testing.T) {
	data := []byte(`command="x" ssh-ed25519 ` + edBlob + "\n")
	a := mergeAuthorizedKeys(nil, map[string]*keyState{}, data, "~/.ssh/authorized_keys", fixtureDigestKey)
	b := mergeAuthorizedKeys(nil, map[string]*keyState{}, data, "~/.ssh/authorized_keys", []byte("another-key"))
	ja, _ := json.Marshal(a[0].Meta.KeyLines)
	jb, _ := json.Marshal(b[0].Meta.KeyLines)
	if string(ja) == string(jb) {
		t.Fatalf("digests do not depend on the key: %s", ja)
	}
}

// Without a digest key the keys are still listed (a new key still
// alerts), no value digest is stored, and the probe says option values
// were not compared.
func TestAuthorizedKeysWithoutDigestKey(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, ".ssh", "authorized_keys"), `command="x" ssh-ed25519 `+edBlob+"\n", 0o600)
	got, err := AuthorizedKeys(Env{Home: home})
	if len(got) != 1 {
		t.Fatalf("keys must still be listed, got %v", keysOf(got))
	}
	if !errors.Is(err, errNoDigestKey) {
		t.Fatalf("want errNoDigestKey, got %v", err)
	}
	blob, _ := json.Marshal(got)
	if strings.Contains(string(blob), "command=") && !strings.Contains(string(blob), `"r:command"`) {
		t.Errorf("unkeyed tokens must carry no digest: %s", blob)
	}
	rep := Collect(context.Background(), Env{GOOS: "linux", ProcRoot: t.TempDir(), Home: home, Runner: &fakeRunner{}, JournalDirs: []string{t.TempDir()}, Now: func() time.Time { return now }})
	for _, p := range rep.Probes {
		if p.Name == probeAuthorizedKeys && (p.Status != ProbeUnavailable || !strings.Contains(p.Reason, "digest key")) {
			t.Errorf("authorized_keys probe without a digest key: got %+v", p)
		}
	}
}

// The digest key file is created once with mode 0600 and read back; a
// wider mode, a symlink or a wrong size is refused.
func TestLoadOrCreateDigestKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "obs-digest.key")
	k1, err := LoadOrCreateDigestKey(path)
	if err != nil || len(k1) != digestKeySize {
		t.Fatalf("create: %d bytes, %v", len(k1), err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode: %v, %v", fi.Mode(), err)
	}
	k2, err := LoadOrCreateDigestKey(path)
	if err != nil || string(k1) != string(k2) {
		t.Fatalf("reload: want the same key, got err %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateDigestKey(path); err == nil {
		t.Error("a group/world readable key file must be refused")
	}
	short := filepath.Join(dir, "short.key")
	writeFile(t, short, "abc", 0o600)
	if _, err := LoadOrCreateDigestKey(short); err == nil {
		t.Error("a key file of the wrong size must be refused")
	}
	link := filepath.Join(dir, "link.key")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateDigestKey(link); err == nil {
		t.Error("a symlinked key file must be refused")
	}
}
