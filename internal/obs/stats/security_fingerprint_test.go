package stats_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/security"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
	"github.com/asheshgoplani/agent-deck/internal/obs/stats/statstest"
)

func authKey(key string) security.Signal {
	return security.Signal{Kind: security.KindAuthorizedKey, Key: key, Severity: security.SeverityHigh,
		Meta: security.Meta{Fingerprint: key, KeyType: "ssh-ed25519", Path: "~/.ssh/authorized_keys"}}
}

// The authorized_key signal is keyed by the SHA256 fingerprint ssh-keygen -l
// prints (43 base64 characters). The trace scrubber's long-base64 rule used
// to turn it into "SHA256:[redacted]" in text, markdown, JSON and
// /api/stats, so a user could not tell which key was new. The fingerprint
// of a public key is not a secret: it is shown as it is, but only for that
// kind and only in that exact shape; everything else is still scrubbed.
func TestSecurityAuthorizedKeyFingerprintShown(t *testing.T) {
	sum := sha256.Sum256([]byte("public key blob"))
	fp := "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
	gh := "ghp_" + strings.Repeat("A1b2C3d4E5", 3) + "f6G7h8"
	// Same shape as a fingerprint, but under another kind: still scrubbed.
	otherKind := security.Signal{Kind: security.KindListenPort, Key: "tcp4/" + fp + "/1", Severity: security.SeverityHigh, Meta: security.Meta{Port: 1}}
	// Fingerprint-like keys that are not exactly the shape: still scrubbed.
	tooLong := "SHA256:" + strings.Repeat("Ab12", 15)
	withTail := fp + " " + gh

	db, _ := fixtureDB(t, statstest.FixtureOptions{})
	ctx := context.Background()
	var fresh []security.Signal
	tdb, _ := traceFixture(t, func(tdb *sql.DB) {
		if _, err := security.StoreRun(ctx, tdb, statstest.Now.Add(-48*time.Hour), probeReport(port("tcp4/any/22", security.SeverityHigh))); err != nil {
			t.Fatal(err)
		}
		var err error
		fresh, err = security.StoreRun(ctx, tdb, statstest.Now.Add(-time.Hour), probeReport(
			port("tcp4/any/22", security.SeverityHigh), authKey(fp), authKey(tooLong), authKey(withTail), otherKind))
		if err != nil {
			t.Fatal(err)
		}
	})
	r := buildWith(t, db, tdb, &stats.LiveSecurity{Fresh: fresh, Probes: probeReport().Probes})
	if r.Security == nil {
		t.Fatal("security block missing")
	}

	keys := func(list []stats.SecuritySignal) map[string]bool {
		m := map[string]bool{}
		for _, s := range list {
			m[s.Key] = true
		}
		return m
	}
	for name, list := range map[string][]stats.SecuritySignal{"unsafe": r.Security.Unsafe, "signals": r.Security.Signals, "new": r.Security.New} {
		if !keys(list)[fp] {
			t.Fatalf("%s does not carry the fingerprint %q: %+v", name, fp, list)
		}
	}

	for _, f := range []stats.Format{stats.FormatText, stats.FormatMarkdown, stats.FormatJSON} {
		out := render(t, r, "security", f)
		if !strings.Contains(out, fp) {
			t.Fatalf("security view (%v) does not show the fingerprint %q:\n%s", f, fp, out)
		}
		for _, bad := range []string{gh, tooLong, "tcp4/" + fp} {
			if strings.Contains(out, bad) {
				t.Fatalf("security view (%v) carries unscrubbed %q:\n%s", f, bad, out)
			}
		}
	}
	var decoded stats.Report
	if err := json.Unmarshal([]byte(render(t, r, "security", stats.FormatJSON)), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Security == nil || !keys(decoded.Security.Unsafe)[fp] {
		t.Fatalf("JSON unsafe lacks the fingerprint: %+v", decoded.Security)
	}
}
