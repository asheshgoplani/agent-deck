package security

import (
	"context"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

// A line sshd rejects grants nothing; when its options are fixed so sshd
// accepts it, access widens and must alert high even when the parser
// still cannot tell (service-name ports, "+" numbers) or no other token
// changes (an unknown option removed, a duplicate command dropped).
func TestRejectedLineBecomingAcceptedAlerts(t *testing.T) {
	k := "ssh-ed25519 " + edBlob
	for _, c := range []struct{ name, before, after string }{
		{"unknown option removed, service-name port", `restrict,permitopen="localhost:http",bogus ` + k, `restrict,permitopen="localhost:http" ` + k},
		{"unknown option removed, plus port", `restrict,permitlisten="+8080",bogus ` + k, `restrict,permitlisten="+8080" ` + k},
		{"unknown option removed, plus tunnel", `restrict,tunnel="+1",bogus ` + k, `restrict,tunnel="+1" ` + k},
		{"duplicate identical command dropped", `command="x",command="x" ` + k, `command="x" ` + k},
		{"unknown option removed", `no-pty,bogus ` + k, `no-pty ` + k},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := upsertTwice(t, parseKeyed([]byte(c.before+"\n"), "~/.ssh/authorized_keys"), parseKeyed([]byte(c.after+"\n"), "~/.ssh/authorized_keys"))
			if len(got) != 1 || got[0].Severity != SeverityHigh {
				t.Fatalf("want one high alert, got %+v", got)
			}
		})
	}
}

// sshd's a2port and a2tun read numbers with strtonum (leading "+" and
// space allowed). a2port also takes a service name, but the services
// database is not read here: a name-shaped port, like port 0 (refused by
// handle_permit), makes the line count as rejected, on the safe side.
func TestPortAndTunnelValuesAsSSHDReadsThem(t *testing.T) {
	for _, opts := range []string{
		`permitopen="localhost:+22",command="x"`,
		`permitlisten="+8080",command="x"`,
		`permitlisten=" 22",command="x"`,
		`tunnel="+1",command="x"`,
	} {
		if !optionsValid(opts) {
			t.Errorf("%s: sshd accepts these options", opts)
		}
	}
	for _, opts := range []string{
		`permitopen="localhost:",command="x"`,
		`permitopen="localhost:http",command="x"`,
		`permitlisten="ssh",command="x"`,
		`permitopen="h:0",command="x"`,
		`permitopen="localhost:99999",command="x"`,
		`tunnel="-1",command="x"`,
		`tunnel="x1",command="x"`,
	} {
		if optionsValid(opts) {
			t.Errorf("%s: sshd rejects these options", opts)
		}
	}
}

// The journal is read from the start of the UTC hour the last run fell
// in, so every hour's count is the whole hour and a brute-force hour split
// over several runs still reaches warn.
func TestFailedLoginsReadsWholeHours(t *testing.T) {
	r := &fakeRunner{out: map[string]string{"journalctl": ""}}
	since := time.Date(2026, 12, 6, 10, 37, 12, 0, time.UTC)
	env := Env{GOOS: "linux", Runner: r, JournalDirs: journalFixture(t), Since: since, Now: func() time.Time { return now }}
	if _, _, err := FailedLogins(context.Background(), env); err != nil {
		t.Fatalf("FailedLogins: %v", err)
	}
	hour := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC).Unix()
	want := "journalctl _COMM=sshd _COMM=sshd-session --since @" + strconv.FormatInt(hour, 10) + " -o short-iso --no-pager -q"
	if len(r.calls) != 1 || r.calls[0] != want {
		t.Fatalf("journalctl argv:\n got %q\nwant %q", r.calls, want)
	}
}

// Two first runs racing to create the digest key end up with the same
// key, and neither fails.
func TestLoadOrCreateDigestKeyConcurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "obs-digest.key")
	const n = 8
	keys := make([][]byte, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			keys[i], errs[i] = LoadOrCreateDigestKey(path)
		}(i)
	}
	wg.Wait()
	for i := 0; i < n; i++ {
		if errs[i] != nil || string(keys[i]) != string(keys[0]) {
			t.Fatalf("caller %d: err %v, same key %v", i, errs[i], string(keys[i]) == string(keys[0]))
		}
	}
}
