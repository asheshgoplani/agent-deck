package security

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// sshd uses the first line, in file order, whose from= (and expiry-time=)
// lets the login through. Reordering lines, or removing an earlier
// restricted line so a later wider one applies, widens access for some
// sources and must alert high, even when the set of lines is unchanged.
func TestAuthorizedKeyLineOrderWidening(t *testing.T) {
	k := "ssh-ed25519 " + edBlob
	narrow := `from="10.0.0.1",command="backup" ` + k
	wide := `from="10.0.0.0/8" ` + k
	plain := `command="backup" ` + k
	for _, c := range []struct {
		name          string
		before, after string
		want          Severity // "" means no alert
	}{
		{"restricted line moved behind a wider one", narrow + "\n" + wide, wide + "\n" + narrow, SeverityHigh},
		{"earlier restricted line removed, later wider line applies", narrow + "\n" + wide, wide, SeverityHigh},
		{"wider line moved first", narrow + "\n" + wide, wide + "\n" + narrow, SeverityHigh},
		{"conditional line inserted before nothing", plain, `from="10.0.0.1" ` + k + "\n" + plain, SeverityHigh},
		{"last line removed", narrow + "\n" + wide, narrow, SeverityInfo},
		{"line behind an unconditional line removed", plain + "\n" + wide, plain, SeverityInfo},
		{"restricted line inserted before a wider unconditional one", k, narrow + "\n" + k, SeverityInfo},
		{"same lines, same order", narrow + "\n" + wide, narrow + "\n" + wide, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			parse := func(s string) []Signal {
				return mergeAuthorizedKeys(nil, map[string]*keyState{}, []byte(s+"\n"), "~/.ssh/authorized_keys", fixtureDigestKey)
			}
			got := upsertTwice(t, parse(c.before), parse(c.after))
			if c.want == "" {
				if len(got) != 0 {
					t.Fatalf("want no alert, got %+v", got)
				}
				return
			}
			if len(got) != 1 || got[0].Severity != c.want {
				t.Fatalf("want one %s alert, got %+v", c.want, got)
			}
		})
	}
}

// Without a digest key a value change cannot be seen, so a key with
// value options is not trusted: every run returns it as high
// (change=unverified) until a key is configured.
func TestAuthorizedKeyWithoutDigestKeyIsUnverifiedEveryRun(t *testing.T) {
	k := "ssh-ed25519 " + edBlob
	before := parseAuthorizedKeys([]byte(`from="10.0.0.1" `+k+"\n"), "~/.ssh/authorized_keys")
	after := parseAuthorizedKeys([]byte(`from="*" `+k+"\n"), "~/.ssh/authorized_keys")
	got := upsertTwice(t, before, after)
	if len(got) != 1 || got[0].Severity != SeverityHigh || got[0].Change != ChangeUnverified {
		t.Fatalf("value change without a digest key: want one high unverified alert, got %+v", got)
	}
	// A key with no value options has nothing to verify: quiet.
	plain := parseAuthorizedKeys([]byte(k+"\n"), "~/.ssh/authorized_keys")
	if got := upsertTwice(t, plain, plain); len(got) != 0 {
		t.Fatalf("no value options: want no alert, got %+v", got)
	}
}

// Runs within the same second still see a key that went and came back.
func TestReappearanceWithinOneSecond(t *testing.T) {
	db := openDB(t)
	ctx := context.Background()
	key := parseAuthorizedKeys([]byte("ssh-ed25519 "+edBlob+"\n"), "~/.ssh/authorized_keys")
	for i, run := range [][]Signal{key, nil, key} {
		fresh, err := Upsert(ctx, db, now, run)
		if err != nil {
			t.Fatal(err)
		}
		if i == 2 && len(fresh) != 1 {
			t.Fatalf("same-second reappearance: want one alert, got %+v", fresh)
		}
	}
}

// /proc reads are bounded: an oversized socket table fails the probe
// instead of being read whole.
func TestProcNetReadIsBounded(t *testing.T) {
	proc := t.TempDir()
	writeFile(t, filepath.Join(proc, "net", "tcp"), procNetTCP+strings.Repeat("x", 4096)+"\n", 0o644)
	old := maxProcFileSize
	maxProcFileSize = 1024
	defer func() { maxProcFileSize = old }()
	if _, err := ListeningPorts(context.Background(), Env{GOOS: "linux", ProcRoot: proc, Now: func() time.Time { return now }}); err == nil {
		t.Fatal("an oversized /proc/net/tcp must be an error")
	}
	if err := os.WriteFile(filepath.Join(proc, "net", "tcp"), []byte(procNetTCP), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ListeningPorts(context.Background(), Env{GOOS: "linux", ProcRoot: proc, Now: func() time.Time { return now }}); err != nil {
		t.Fatalf("a normal table: %v", err)
	}
}
