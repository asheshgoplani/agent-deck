package cards

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/recall"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
	"github.com/asheshgoplani/agent-deck/internal/trace"
)

// pieceOf returns a piece of value of minLen bytes or more found in s.
func pieceOf(s, value string, minLen int) string {
	for k := len(value); k >= minLen; k-- {
		for off := 0; off+k <= len(value); off++ {
			if p := value[off : off+k]; strings.Contains(s, p) {
				return p
			}
		}
	}
	return ""
}

// allPaths runs raw (a full first prompt) through every preview path and
// returns path name -> stored preview. The cut paths see the 200-byte clip.
func allPaths(raw string) map[string]string {
	clip := recall.ClipBytes(raw, PreviewChars)
	exp := exportPreview(raw, clip)
	fb := syncPreview(clip)
	return map[string]string{
		"export wire":            exp,
		"marked import":          importPreview(exp, true),
		"fallback wire":          fb,
		"marked import fallback": importPreview(fb, true),
		"legacy import raw":      importPreview(clip, false),
		"legacy import scrubbed": importPreview(recall.ClipBytes(trace.Scrub(clip), PreviewChars), false),
	}
}

// Opus round-5 cases (and siblings): a recognised secret split by bytes
// CleanText removes. value is the joined secret; main's
// Scrub(CleanText(raw)) redacts it whole.
var splitCases = []struct{ name, raw, value string }{
	{"ghp+ZWSP", "tok ghp_ABCDEFGHIJKLMN\u200bOPQRSTUVWXYZ0123456789ab ok", "OPQRSTUVWXYZ0123456789ab"},
	{"password+grep", "line: password=\x1b[01;31m\x1b[Khunter2Secret\x1b[m\x1b[KValue99 end", "hunter2SecretValue99"},
	{"skant+grep", "key sk-ant-api03-ABCDEFGHIJKL\x1b[01;31m\x1b[KMNOPQRST\x1b[m\x1b[KUVWXYZ0123456789 ok", "MNOPQRSTUVWXYZ0123456789"},
	{"glpat+BOM", "tok glpat-ABCDEFGHIJKL\ufeffMNOPQRSTUVWX ok", "MNOPQRSTUVWX"},
	{"hex+LRM", "h 0123456789abcdef\u200e0123456789abcdef0123456789abcdef ok", "0123456789abcdef0123456789abcdef"},
	{"API_TOKEN+grep", "API_TOKEN: abcdefgh\x1b[01;31m\x1b[Kijklmnop\x1b[m\x1b[Kqrstuvwx end", "ijklmnopqrstuvwx"},
	{"Bearer+grep", "Authorization: Bearer abcdefgh\x1b[01;31m\x1b[Kijklmnop\x1b[m\x1b[Kqrstuvwx end", "ijklmnopqrstuvwx"},
}

func TestFailClosed_SplitSecretsEveryPath(t *testing.T) {
	for _, c := range splitCases {
		main := trace.Scrub(termtext.CleanText(c.raw))
		if p := pieceOf(main, c.value, 8); p != "" {
			t.Fatalf("%s: test premise: main's Scrub(CleanText) keeps %q", c.name, p)
		}
		for path, got := range allPaths(c.raw) {
			if p := pieceOf(got, c.value, 8); p != "" {
				t.Errorf("%s via %s: preview %q stores a piece %q of the secret", c.name, path, got, p)
			}
		}
		// The three wire paths on an uncut prompt equal main's output.
		if got := exportPreview(c.raw, recall.ClipBytes(c.raw, PreviewChars)); got != main && got != legacyPlaceholder {
			t.Errorf("%s: export = %q, want main's %q", c.name, got, main)
		}
	}
}

func TestFailClosed_LegacyImportIsPlaceholder(t *testing.T) {
	for _, in := range []string{"", "hello", strings.Repeat("read ", 40), "key ghp_ABCDEFGHIJKLMN"} {
		if got := importPreview(in, false); got != legacyPlaceholder {
			t.Errorf("importPreview(%q, false) = %q", in, got)
		}
	}
}

var injections = []string{
	"\x1b[01;31m\x1b[K", "\x1b[m\x1b[K", "\u200b", "\ufeff", "\u200e", "\a", "\x7f", "\x1b[0m", "\x01",
}

// TestFailClosed_Property: random secrets of every scrubbed kind, random
// removable bytes injected at random positions, random lead (so random cut
// points). Invariant: no 8-byte piece of the secret in any path, and the
// export of an uncut prompt is exactly main's Scrub(CleanText(raw)).
func TestFailClosed_Property(t *testing.T) {
	rng := rand.New(rand.NewSource(20261219))
	n := 3000
	if testing.Short() {
		n = 300
	}
	for i := 0; i < n; i++ {
		s := crossingSecrets[rng.Intn(len(crossingSecrets))]
		value := s.value
		// Inject only inside the value, never at a position that would
		// split the prefix word.
		var b strings.Builder
		// Bytes BEFORE a complete token (round 6), or inside it, not both:
		// an eater before a token that is also split inside is the
		// documented limit shared with main (neither order sees a token).
		pre := rng.Intn(2) == 0
		if pre {
			b.WriteString(preInjections[rng.Intn(len(preInjections))])
		}
		for _, ch := range value {
			if !pre && rng.Intn(9) == 0 {
				b.WriteString(injections[rng.Intn(len(injections))])
			}
			b.WriteRune(ch)
		}
		sec := s.prefix + b.String() + s.suffix
		lead := rng.Intn(260)
		raw := crossingPrompt(lead, sec)
		label := fmt.Sprintf("%d %s lead=%d", i, s.name, lead)
		main := trace.Scrub(termtext.CleanText(recall.ClipBytes(raw, PreviewChars)))
		for path, got := range allPaths(raw) {
			if len(got) > PreviewChars {
				t.Fatalf("%s via %s: %d bytes", label, path, len(got))
			}
			if p := pieceOf(got, value, 8); p != "" {
				t.Fatalf("%s via %s: %q stores piece %q (main on the clip: %q) RAW %q", label, path, got, p, main, raw)
			}
		}
		if len(raw) <= PreviewChars-4 && raw == strings.TrimSpace(raw) {
			if got, want := exportPreview(raw, recall.ClipBytes(raw, PreviewChars)), trace.Scrub(termtext.CleanText(strings.TrimSpace(raw))); got != want && got != legacyPlaceholder {
				t.Fatalf("%s: export %q != main %q", label, got, want)
			}
		}
	}
}

// preInjections sit directly before a token: CSI eaters and gluing bytes.
var preInjections = []string{"\x1b[", "\x1b[0 ", "\x1b[1;", "\u009b", "\a", "\u200b", "\u2066", "\x1b=", "\x1b[ ", "\x1b"}

var round6Tokens = []struct{ name, tok string }{
	{"AKIA", "AKIAABCDEFGHIJKLMNOP"},
	{"jwt", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV"},
	{"skant", "sk-ant-api03-AbCdEfGhIjKlMnOpQrStUvWxYz0123456789"},
	{"ghp", "ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789ab"},
}

// Round 6: an eater or glue byte directly before a COMPLETE token. Every path
// stores either no 8-byte piece or the placeholder, and never weaker than
// main's sender (Scrub(raw)) or main's importer (Scrub(CleanText(.))).
func TestFailClosed_Round6BeforeToken(t *testing.T) {
	for _, tk := range round6Tokens {
		for _, pre := range preInjections {
			for _, lead := range []string{"use ", "j ", ""} {
				raw := lead + pre + tk.tok + " ok"
				for path, got := range allPaths(raw) {
					if p := pieceOf(got, tk.tok, 8); p != "" {
						t.Errorf("%s pre=%q lead=%q via %s: %q stores %q", tk.name, pre, lead, path, got, p)
					}
				}
				sender := trace.Scrub(raw)
				if exp := exportPreview(raw, recall.ClipBytes(raw, PreviewChars)); pieceOf(exp, tk.tok, 8) != "" || (pieceOf(sender, tk.tok, 8) == "" && pieceOf(exp, tk.tok, 8) != "") {
					t.Errorf("%s pre=%q: export weaker than main sender: %q", tk.name, pre, exp)
				}
			}
		}
	}
}

// Benign text without control bytes keeps its exact scrubbed output.
func TestFailClosed_BenignUnchanged(t *testing.T) {
	for _, raw := range []string{"hello world", "fix the bug in docs/guide.md please", "key AKIAABCDEFGHIJKLMNOP and more", "Authorization: Bearer abcdefghijklmnop end", "password=hunter2SecretValue99 end", "see https://u:pw12345678@example.com/x ok"} {
		a, _, ok := cleanScrub(raw)
		if !ok || a != trace.Scrub(raw) {
			t.Errorf("%q: ok=%v a=%q", raw, ok, a)
		}
		if got := exportPreview(raw, recall.ClipBytes(raw, PreviewChars)); got == legacyPlaceholder {
			t.Errorf("%q fail-closed", raw)
		}
	}
}
