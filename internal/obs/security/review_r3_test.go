package security

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// The file read is checked again after the open: it must still be the file
// the path resolves to, inside home. A descriptor of another file (a parent
// directory swapped for a link between check and open) is refused.
func TestVerifyOpenedRefusesASwappedFile(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	in := filepath.Join(home, ".ssh", "authorized_keys")
	out := filepath.Join(base, "outside", "keys")
	writeFile(t, in, "x\n", 0o600)
	writeFile(t, out, "y\n", 0o600)
	fiOut, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyOpened(home, in, fiOut); err == nil {
		t.Fatal("a descriptor of another file must be refused")
	}
	fiIn, err := os.Stat(in)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyOpened(home, in, fiIn); err != nil {
		t.Fatalf("the same file: %v", err)
	}
}

// Every sshd "Failed <method> for" form counts.
func TestFailedAuthLineAllMethods(t *testing.T) {
	for _, m := range []string{"hostbased", "gssapi-with-mic", "keyboard-interactive/pam", "none", "publickey", "password"} {
		line := "2026-12-06T10:00:00+0000 box sshd[1]: Failed " + m + " for root from 203.0.113.7 port 1 ssh2"
		if !failedAuthLine.MatchString(line) {
			t.Errorf("%s: failed auth not counted", m)
		}
	}
}

// permitopen / permitlisten are allow lists: removing an entry narrows,
// adding one widens.
func TestPermitListsAreAllowLists(t *testing.T) {
	k := "ssh-ed25519 " + edBlob
	for _, c := range []struct {
		name, before, after string
		want                Severity
	}{
		{"permitopen entry removed", `permitopen="h:1",permitopen="h:2" ` + k, `permitopen="h:1" ` + k, SeverityInfo},
		{"permitopen entry added", `permitopen="h:1" ` + k, `permitopen="h:1",permitopen="h:2" ` + k, SeverityHigh},
		{"permitopen entry replaced", `permitopen="h:1" ` + k, `permitopen="h:2" ` + k, SeverityHigh},
		{"permitopen added to a line without one", k, `permitopen="h:1" ` + k, SeverityInfo},
		{"permitlisten entry removed", `permitlisten="1",permitlisten="2" ` + k, `permitlisten="1" ` + k, SeverityInfo},
		{"permitlisten list dropped", `permitlisten="1" ` + k, k, SeverityHigh},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := upsertTwice(t, parseKeyed([]byte(c.before+"\n"), "~/.ssh/authorized_keys"), parseKeyed([]byte(c.after+"\n"), "~/.ssh/authorized_keys"))
			if len(got) != 1 || got[0].Severity != c.want {
				t.Fatalf("want one %s alert, got %+v", c.want, got)
			}
		})
	}
}

// A run whose authorized_keys or secret_files probe failed did not see
// those rows: UpsertReport carries them forward, so the next good run does
// not call them reappeared. A run without a digest key still listed the
// keys, so a key gone in it and back later is reappeared.
func TestUpsertReportCarriesUncheckedKinds(t *testing.T) {
	ctx := context.Background()
	key := parseKeyed([]byte("ssh-ed25519 "+edBlob+"\n"), "~/.ssh/authorized_keys")
	good := Report{Signals: key, Probes: []ProbeStatus{{Name: probeAuthorizedKeys, Status: ProbeOK}}}
	for _, c := range []struct {
		name   string
		middle ProbeStatus
		want   int
	}{
		{"probe unreadable in between", ProbeStatus{Name: probeAuthorizedKeys, Status: ProbeUnavailable, Reason: "authorized_keys not readable"}, 0},
		{"probe skipped in between", ProbeStatus{Name: probeAuthorizedKeys, Status: ProbeSkipped, Reason: "no home directory"}, 0},
		{"no digest key in between", ProbeStatus{Name: probeAuthorizedKeys, Status: ProbeUnavailable, Reason: reasonNoDigestKey}, 1},
		{"probe ok in between, key gone", ProbeStatus{Name: probeAuthorizedKeys, Status: ProbeOK}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			db := openDB(t)
			if _, err := UpsertReport(ctx, db, now, good); err != nil {
				t.Fatal(err)
			}
			if _, err := UpsertReport(ctx, db, now, Report{Probes: []ProbeStatus{c.middle}}); err != nil {
				t.Fatal(err)
			}
			fresh, err := UpsertReport(ctx, db, now, good)
			if err != nil {
				t.Fatal(err)
			}
			if len(fresh) != c.want {
				t.Fatalf("want %d alerts, got %+v", c.want, fresh)
			}
		})
	}
}
