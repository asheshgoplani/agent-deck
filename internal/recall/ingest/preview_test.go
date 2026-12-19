package ingest

import (
	"math/rand"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/recall"
	"github.com/asheshgoplani/agent-deck/internal/recall/testcorpus"
)

func hasPiece(out, secret string, n int) bool {
	for i := 0; i+n <= len(secret); i++ {
		if strings.Contains(out, secret[i:i+n]) {
			return true
		}
	}
	return false
}

func randSecret(r *rand.Rand, n int) string {
	const al = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, n)
	for i := range b {
		b[i] = al[r.Intn(len(al))]
	}
	return string(b)
}

// TestCardPreview_PropertyNoSecretPiece: for random secrets, injected control
// or invisible bytes before or inside them, and every cut point, the stored
// preview holds no 8 byte piece of the secret.
func TestCardPreview_PropertyNoSecretPiece(t *testing.T) {
	r := rand.New(rand.NewSource(11646))
	inject := []string{"", "\x1b[ ", "\x1b[0 ", "\x1b[1;", "\u009b", "\a", "\u200b", "\u2066", "\x1b=", "\x00", "\r"}
	for i := 0; i < 4000; i++ {
		secret := randSecret(r, 40+r.Intn(30))
		if r.Intn(3) == 0 {
			secret = "sk-ant-api03-" + randSecret(r, 40)
		}
		in := inject[r.Intn(len(inject))]
		var body string
		if r.Intn(2) == 0 && in != "" {
			k := 1 + r.Intn(len(secret)-1)
			body = secret[:k] + in + secret[k:]
		} else {
			body = in + secret
		}
		pad := strings.Repeat("w ", r.Intn(140))
		prompt := pad + body + " end"
		got := cardPreview(prompt)
		if len(got) > previewChars {
			t.Fatalf("preview %d bytes", len(got))
		}
		if hasPiece(got, secret, 8) {
			t.Fatalf("leak: %q in prompt %q -> %q", secret, prompt, got)
		}
	}
}

func TestCardPreview_BenignUnchanged(t *testing.T) {
	short := "Fix the flaky auth test, the clock skew one: see https://example.com/a/b?c=d"
	if got := cardPreview(short); got != short {
		t.Fatalf("short benign changed: %q", got)
	}
	long := strings.Repeat("the quick brown fox ", 20)
	if got, want := cardPreview(long), recall.ClipBytes(long, previewChars); got != want {
		t.Fatalf("long benign changed: %q", got)
	}
	multi := strings.Repeat("héllo wörld 日本語 ", 30)
	if got, want := cardPreview(multi), recall.ClipBytes(multi, previewChars); got != want {
		t.Fatalf("multibyte benign changed: %q", got)
	}
}

func TestCardPreview_DropsCutWordRun(t *testing.T) {
	s := strings.Repeat("a ", 99) + "abcdefghij klm" // cut lands inside "abcdefghij"
	got := cardPreview(s)
	if strings.HasSuffix(got, "abc") || !strings.HasSuffix(got, "a ") {
		t.Fatalf("cut run kept: %q", got[150:])
	}
}

func TestCardPreview_DisagreementFailsClosed(t *testing.T) {
	secret := "Zq8Lw3Rt5Yp7Hn2Kd9Fb4Gc6Xv1Mj0SaPeUoIiT"
	if got := cardPreview("\x1b[ " + secret); strings.Contains(got, secret[:8]) {
		t.Fatalf("leak: %q", got)
	}
}

// An index written before the bump holds a raw clipped secret fragment; the
// next sweep reparses the source (reader version moved) and rewrites it.
func TestSweep_OldRawPreviewIsRewrittenAfterBump(t *testing.T) {
	f := newFixture(t, testcorpus.Options{Files: 2, Seed: 3})
	f.sweep(Options{})
	frag := "Zq8Lw3Rt5Yp7Hn2Kd9Fb4Gc6Xv1Mj0"
	if _, err := f.st.W.Exec(`UPDATE card SET preview=? WHERE sess_id=1`, "old text "+frag); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.W.Exec(`UPDATE source SET reader_ver=? `, recall.ReaderVersion-1); err != nil {
		t.Fatal(err)
	}
	f.sweep(Options{})
	var p string
	if err := f.st.R.QueryRow(`SELECT preview FROM card WHERE sess_id=1`).Scan(&p); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(p, "Zq8L") || p == "" {
		t.Fatalf("old row not recomputed: %q", p)
	}
}
