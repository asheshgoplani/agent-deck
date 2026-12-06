package security

import (
	"context"
	"testing"
	"time"
)

// Restrictions outside the summary class still count: dropping any of
// them (restrict down to no-port-forwarding, enabling pty or agent
// forwarding, removing permitopen or principals, adding environment=) is a
// high re-alert; a line sshd rejected becoming one it accepts widens too.
func TestAuthorizedKeyOtherOptionChangesAlert(t *testing.T) {
	k := "ssh-ed25519 " + edBlob
	for _, c := range []struct {
		name          string
		before, after string
		want          Severity
	}{
		{"restrict to no-port-forwarding", `restrict,command="x" ` + k, `no-port-forwarding,command="x" ` + k, SeverityHigh},
		{"restrict re-enables pty, agent, x11, user-rc", `restrict ` + k, `restrict,pty,agent-forwarding,x11-forwarding,user-rc ` + k, SeverityHigh},
		{"permitopen removed", `permitopen="h:1",command="x" ` + k, `command="x" ` + k, SeverityHigh},
		{"principals removed from a CA", `cert-authority,principals="backup" ` + k, `cert-authority ` + k, SeverityHigh},
		{"environment added", `command="x" ` + k, `environment="LD_PRELOAD=/tmp/x",command="x" ` + k, SeverityHigh},
		{"verify-required dropped", `verify-required ` + k, k, SeverityHigh},
		{"no-touch-required added", k, `no-touch-required ` + k, SeverityHigh},
		{"rejected line becomes accepted", `bogus,command="x" ` + k, `command="x" ` + k, SeverityHigh},
		{"no-pty added", `command="x" ` + k, `no-pty,command="x" ` + k, SeverityInfo},
		{"restrict added", k, `restrict ` + k, SeverityInfo},
		{"one of two lines removed", k + "\n" + `command="x" ` + k, `command="x" ` + k, SeverityInfo},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := upsertTwice(t, parseAuthorizedKeys([]byte(c.before+"\n"), "~/.ssh/authorized_keys"), parseAuthorizedKeys([]byte(c.after+"\n"), "~/.ssh/authorized_keys"))
			if len(got) != 1 || got[0].Severity != c.want {
				t.Fatalf("want one %s alert, got %+v", c.want, got)
			}
		})
	}
}

// upsertTwice stores before, then after, and returns what the second run
// alerts on.
func upsertTwice(t *testing.T, before, after []Signal) []Signal {
	t.Helper()
	db := openDB(t)
	ctx := context.Background()
	if _, err := Upsert(ctx, db, now.Add(-time.Hour), before); err != nil {
		t.Fatal(err)
	}
	fresh, err := Upsert(ctx, db, now, after)
	if err != nil {
		t.Fatal(err)
	}
	return fresh
}

// A key (or a wide secret-file mode, or a link out of home) that was gone
// in a run and comes back alerts again at its severity, even within the
// retention window. A row present every run does not.
func TestReappearingSignalAlertsAgain(t *testing.T) {
	k := "ssh-ed25519 " + edBlob
	key := parseAuthorizedKeys([]byte(k+"\n"), "~/.ssh/authorized_keys")
	other := parseAuthorizedKeys([]byte("ssh-rsa "+tinyRSABlob+"\n"), "~/.ssh/authorized_keys")
	mode := []Signal{{Kind: KindSecretFileMode, Key: "~/.ssh/id_x@0644", Severity: SeverityHigh, Meta: Meta{Path: "~/.ssh/id_x", Mode: "0644"}}}
	port := []Signal{sig(KindListenPort, "tcp4/any/8080", SeverityHigh)}
	for _, c := range []struct {
		name   string
		sigs   []Signal
		middle []Signal // the run in which it is gone
		want   int      // alerts in the third run
	}{
		{"key removed then re-added, nothing else", key, nil, 1},
		{"key removed then re-added, other key stays", key, other, 1},
		{"secret mode fixed then widened again", mode, nil, 1},
		{"listen port comes and goes", port, nil, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			db := openDB(t)
			ctx := context.Background()
			first := append(append([]Signal{}, c.sigs...), c.middle...)
			if _, err := Upsert(ctx, db, now.Add(-2*time.Hour), first); err != nil {
				t.Fatal(err)
			}
			if _, err := Upsert(ctx, db, now.Add(-time.Hour), c.middle); err != nil {
				t.Fatal(err)
			}
			third := append(append([]Signal{}, c.sigs...), c.middle...)
			fresh, err := Upsert(ctx, db, now, third)
			if err != nil {
				t.Fatal(err)
			}
			if len(fresh) != c.want {
				t.Fatalf("want %d alerts, got %+v", c.want, fresh)
			}
			if c.want == 1 && (fresh[0].Key != c.sigs[0].Key || fresh[0].Severity != c.sigs[0].Severity) {
				t.Fatalf("want %s at %s, got %+v", c.sigs[0].Key, c.sigs[0].Severity, fresh[0])
			}
			// Seen in every run: no alert.
			fresh, err = Upsert(ctx, db, now.Add(time.Hour), third)
			if err != nil || len(fresh) != 0 {
				t.Fatalf("unchanged run: want no alerts, got %+v, %v", fresh, err)
			}
		})
	}
}

// sshd reads expiry-time with strptime and mktime, which take a day past
// the month's end and second 60: such a line is accepted, so the forced
// flag is not made unknown by it.
func TestExpiryTimeRangesMatchStrptime(t *testing.T) {
	for v, want := range map[string]bool{
		"20270231":       true,
		"20270101235960": true,
		"20270132":       false,
		"20271301":       false,
		"20270100":       false,
		"202701012400":   false,
		"202701012360":   false,
		"20270101235962": false,
	} {
		if got := validExpiryTime(v); got != want {
			t.Errorf("validExpiryTime(%q): want %v, got %v", v, want, got)
		}
	}
}
