package security

import (
	"context"
	"testing"
	"time"
)

// An authorized_keys key already in the store alerts again when its access
// widens: a forced-command key that gains a line without command= (or
// whose only lines become ones sshd rejects, so forced is unknown), a key
// that loses from=, expiry-time= or its port-forwarding restriction, or a
// key that becomes a cert-authority. The change is returned by Upsert as
// high. A narrowing is returned as info; no change returns nothing.
func TestAuthorizedKeyAccessChangeAlerts(t *testing.T) {
	k := "ssh-ed25519 " + edBlob
	forced := `command="backup" ` + k + "\n"
	for _, c := range []struct {
		name          string
		before, after string
		want          Severity // "" means no alert
	}{
		{"forced, unrestricted line added", forced, forced + k + "\n", SeverityHigh},
		{"forced, replaced by unrestricted", forced, k + "\n", SeverityHigh},
		{"forced, becomes unknown (only rejected options)", forced, `no-such-option,command="backup" ` + k + "\n", SeverityHigh},
		{"from= dropped", `from="10.0.0.1" ` + k + "\n", k + "\n", SeverityHigh},
		{"forced with from=, forced line without from= added", `from="10.0.0.1",command="backup" ` + k + "\n", `from="10.0.0.1",command="backup" ` + k + "\n" + forced, SeverityHigh},
		{"restrict dropped", `restrict,command="backup" ` + k + "\n", forced, SeverityHigh},
		{"no-port-forwarding re-enabled", `no-port-forwarding,command="backup" ` + k + "\n", `no-port-forwarding,port-forwarding,command="backup" ` + k + "\n", SeverityHigh},
		{"expiry-time dropped", `expiry-time="20300101",command="backup" ` + k + "\n", forced, SeverityHigh},
		{"becomes cert-authority", k + "\n", `cert-authority ` + k + "\n", SeverityHigh},
		{"unrestricted narrowed to forced", k + "\n", forced, SeverityInfo},
		{"from= added", k + "\n", `from="10.0.0.1" ` + k + "\n", SeverityInfo},
		{"same forced line again", forced, forced, ""},
		{"same unrestricted line again", k + "\n", k + "\n", ""},
		{"comment change only", k + " a\n", k + " b\n", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			db := openDB(t)
			ctx := context.Background()
			t1 := now.Add(-time.Hour)
			first := parseAuthorizedKeys([]byte(c.before), "~/.ssh/authorized_keys")
			if len(first) != 1 {
				t.Fatalf("fixture before: want one key, got %d", len(first))
			}
			if fresh, err := Upsert(ctx, db, t1, first); err != nil || len(fresh) != 1 {
				t.Fatalf("first run: want the key new, got %+v, %v", fresh, err)
			}
			second := parseAuthorizedKeys([]byte(c.after), "~/.ssh/authorized_keys")
			if len(second) != 1 {
				t.Fatalf("fixture after: want one key, got %d", len(second))
			}
			fresh, err := Upsert(ctx, db, now, second)
			if err != nil {
				t.Fatalf("second run: %v", err)
			}
			if c.want == "" {
				if len(fresh) != 0 {
					t.Fatalf("no access change: want no alert, got %+v", fresh)
				}
				return
			}
			if len(fresh) != 1 {
				t.Fatalf("access change: want one alert, got %+v", fresh)
			}
			if fresh[0].Severity != c.want {
				t.Errorf("access change: want severity %s, got %s", c.want, fresh[0].Severity)
			}
			if fresh[0].Key != second[0].Key {
				t.Errorf("alert key: want %s, got %s", second[0].Key, fresh[0].Key)
			}
			// The stored row keeps the key's first sighting and its high
			// severity; the meta is the latest.
			all, err := List(ctx, db)
			if err != nil || len(all) != 1 {
				t.Fatalf("List: %+v, %v", all, err)
			}
			if !all[0].FirstSeen.Equal(t1) || all[0].Severity != SeverityHigh {
				t.Errorf("stored row: want first_seen %v and high, got %v and %s", t1, all[0].FirstSeen, all[0].Severity)
			}
		})
	}
}

// Widening after a narrowing alerts again: the comparison is against the
// last run, not the first.
func TestAuthorizedKeyReWideningAlertsAgain(t *testing.T) {
	k := "ssh-ed25519 " + edBlob
	forced := `command="backup" ` + k + "\n"
	db := openDB(t)
	ctx := context.Background()
	runs := []struct {
		data string
		want int
	}{
		{forced, 1},   // new key
		{k + "\n", 1}, // widened
		{forced, 1},   // narrowed (info)
		{k + "\n", 1}, // widened again
		{k + "\n", 0}, // unchanged
	}
	for i, r := range runs {
		sigs := parseAuthorizedKeys([]byte(r.data), "~/.ssh/authorized_keys")
		fresh, err := Upsert(ctx, db, now.Add(time.Duration(i)*time.Minute), sigs)
		if err != nil {
			t.Fatalf("run %d: %v", i, err)
		}
		if len(fresh) != r.want {
			t.Fatalf("run %d: want %d alerts, got %+v", i, r.want, fresh)
		}
		if i == 3 && fresh[0].Severity != SeverityHigh {
			t.Fatalf("run %d: re-widening must be high, got %s", i, fresh[0].Severity)
		}
	}
}
