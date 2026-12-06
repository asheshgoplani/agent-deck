package security

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Sealed Claude r6, judged by the fail-safe rule:
//   - a key with a cert-authority line: certificate logins skip plain lines
//     and plain logins skip CA lines, which the line model does not split,
//     so any change to such a key is high;
//   - more than one tunnel= (last wins in sshd) or two environment= for one
//     name (first wins) are order-dependent: the line is uncertain;
//   - an authorized_keys over 1 MiB or linked out of home stays high on
//     every run, since what is behind it is not checked.
func TestCertAuthorityAndDuplicateOptionsFailSafe(t *testing.T) {
	k := "ssh-ed25519 " + edBlob
	for _, c := range []struct{ name, before, after string }{
		{"CA line widened behind a plain line", "restrict " + k + "\n" + `cert-authority,restrict,principals="backup",command="/bin/backup" ` + k, "restrict " + k + "\n" + `cert-authority,restrict,pty,agent-forwarding ` + k},
		{"tunnel order swapped", `tunnel="0",tunnel="1" ` + k, `tunnel="1",tunnel="0" ` + k},
		{"second tunnel added", `tunnel="0" ` + k, `tunnel="0",tunnel="1" ` + k},
		{"environment order swapped", `environment="LD_PRELOAD=/a",environment="LD_PRELOAD=/b" ` + k, `environment="LD_PRELOAD=/b",environment="LD_PRELOAD=/a" ` + k},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := upsertTwice(t, parseKeyed([]byte(c.before+"\n"), "~/.ssh/authorized_keys"), parseKeyed([]byte(c.after+"\n"), "~/.ssh/authorized_keys"))
			if len(got) != 1 || got[0].Severity != SeverityHigh {
				t.Fatalf("want one high alert, got %+v", got)
			}
		})
	}
}

func TestUncheckedAuthorizedKeysStayHighEveryRun(t *testing.T) {
	home := t.TempDir()
	junk := strings.Repeat("#", maxAuthorizedKeysSize) + "\n"
	writeFile(t, filepath.Join(home, ".ssh", "authorized_keys"), "ssh-ed25519 "+edBlob+"\n"+junk, 0o600)
	env := Env{GOOS: "linux", ProcRoot: t.TempDir(), Home: home, DigestKey: fixtureDigestKey, Runner: &fakeRunner{}, JournalDirs: []string{t.TempDir()}, Now: func() time.Time { return now }}
	db := openDB(t)
	ctx := context.Background()
	for run := 0; run < 3; run++ {
		fresh, err := UpsertReport(ctx, db, now.Add(time.Duration(run)*time.Minute), Collect(ctx, env))
		if err != nil {
			t.Fatal(err)
		}
		var oversize int
		for _, s := range fresh {
			if s.Kind == KindAuthorizedKeysOversize && s.Severity == SeverityHigh {
				oversize++
			}
		}
		if oversize != 1 {
			t.Fatalf("run %d: want the oversize signal high again, got %+v", run, fresh)
		}
	}
}
