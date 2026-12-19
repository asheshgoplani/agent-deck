package ingest

import (
	"github.com/asheshgoplani/agent-deck/internal/recall/store"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/recall"
	"github.com/asheshgoplani/agent-deck/internal/recall/previewtext"
	"github.com/asheshgoplani/agent-deck/internal/recall/testcorpus"
)

// storedPreview mirrors projectCard: the stored msg body is the prompt clipped
// at the body limit, and the preview is derived from that body.
func storedPreview(prompt string) string {
	body := recall.ClipBytes(prompt, recall.TextClipBytes)
	return previewtext.IngestPreview(body, previewtext.BodyClipped(len(body)))
}

func cardPreview(prompt string) string { return storedPreview(prompt) }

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

// A large blob then a secret cut at the 8 KiB body limit: the cut tail of the
// body must not reach the preview as a secret fragment.
func TestCardPreview_BodyClipTailDropped(t *testing.T) {
	key := "AKIAIOSFODNN7EXAMPLE"
	for _, tail := range []string{" and more", ""} {
		// place the key so the body clip cuts it at every offset
		for cut := 4; cut < len(key); cut++ {
			head := strings.Repeat("Qx7v", 2043)
			pad := strings.Repeat("a", recall.TextClipBytes-len(head)-1-cut)
			prompt := head + " " + pad + key + tail
			got := cardPreview(prompt)
			if hasPiece(got, key, 8) {
				t.Fatalf("cut %d: key fragment in %q", cut, got)
			}
		}
	}
	got := cardPreview(strings.Repeat("Qx7v", 2043) + "z " + key + " and more")
	if hasPiece(got, key, 8) || strings.Contains(got, "AKIA") && !strings.Contains(got, "[redacted]") {
		t.Fatalf("leak: %q", got)
	}
}

// One placeholder string, shared with card sync.
func TestCardPreview_SinglePlaceholder(t *testing.T) {
	got := previewtext.IngestPreview("\x1b[ Zq8Lw3Rt5Yp7Hn2Kd9Fb4Gc6Xv1Mj0SaPeUoIiT", false)
	if strings.Contains(got, "Zq8L") {
		t.Fatalf("leak: %q", got)
	}
	if got != "[preview unavailable]" {
		t.Fatalf("placeholder differs from #3684's: %q", got)
	}
}

// Ingest must not scrub a huge text over and over: an 8 MiB prompt (text_tier
// full) costs about what its first 2 KiB cost. Compared as a ratio of best
// times, so it holds under -race and on a slow runner (4096x the input would
// show as a ratio in the hundreds).
func TestCardPreview_HugeTextIsBounded(t *testing.T) {
	unit := "lorem ipsum dolor sit amet "
	huge := strings.Repeat(unit, 8<<20/len(unit)) + " AKIAIOSFODNN7EXAMPLE"
	small := huge[:2048]
	best := func(s string) time.Duration {
		m := time.Hour
		for i := 0; i < 7; i++ {
			start := time.Now()
			_ = previewtext.IngestPreview(s, false)
			if d := time.Since(start); d < m {
				m = d
			}
		}
		return m
	}
	if h, s := best(huge), best(small); h > 20*s+time.Millisecond {
		t.Fatalf("8 MiB prompt took %v, 2 KiB prefix %v", h, s)
	}
}

// CRLF text and a BOM-prefixed prompt with a path are benign and unchanged.
func TestCardPreview_CRLFBOMBenign(t *testing.T) {
	for _, in := range []string{
		"fix the build\r\nsee https://example.com/docs/guide/page.html\r\nthanks",
		"\ufeffopen internal/recall/some_long_name.go please",
	} {
		want := strings.ReplaceAll(strings.TrimPrefix(in, "\ufeff"), "\r\n", "\n")
		if got := cardPreview(in); got != in && got != want {
			t.Fatalf("benign withheld or changed: %q -> %q", in, got)
		}
	}
}

func BenchmarkCardPreview8KiB(b *testing.B) {
	prompt := recall.ClipBytes(strings.Repeat("investigate the flaky auth test in internal/recall/ingest and token handling ", 200), recall.TextClipBytes)
	b.SetBytes(int64(len(prompt)))
	for i := 0; i < b.N; i++ {
		_ = cardPreview(prompt)
	}
}

// Sol 3694-1: an old stored preview must not stay readable after the version
// bump when the transcript is gone, so no sweep can recompute it. Opening the
// store replaces it with the placeholder (fail closed).
func TestOpen_OldPreviewWithoutTranscriptIsPlaceholder(t *testing.T) {
	f := newFixture(t, testcorpus.Options{Files: 2, Seed: 3})
	f.sweep(Options{})
	frag := "Zq8Lw3Rt5Yp7Hn2Kd9Fb4Gc6Xv1Mj0"
	for _, q := range []string{
		`UPDATE card SET preview='old text ` + frag + `'`,
		`UPDATE source SET reader_ver=` + strconv.Itoa(recall.ReaderVersion-1),
		`DELETE FROM meta WHERE k='preview_scrub_ver'`,
	} {
		if _, err := f.st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	// A card with no source row (imported) holds an old preview too.
	if _, err := f.st.W.Exec(`DELETE FROM source WHERE sess_id=2`); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(f.root); err != nil { // transcripts unavailable
		t.Fatal(err)
	}
	path := f.st.Path
	f.st.Close()
	st, err := store.OpenCurrent(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rows, err := st.R.Query(`SELECT preview FROM card`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			t.Fatal(err)
		}
		n++
		if p != "[preview unavailable]" {
			t.Fatalf("old preview still readable: %q", p)
		}
	}
	if n == 0 {
		t.Fatal("no cards")
	}
}
