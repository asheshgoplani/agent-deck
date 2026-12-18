package cards

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/recall"
	"github.com/asheshgoplani/agent-deck/internal/recall/ingest"
	"github.com/asheshgoplani/agent-deck/internal/recall/reader"
	"github.com/asheshgoplani/agent-deck/internal/recall/store"
)

// crossingSecrets are secrets of every length-gated scrub rule, plus the
// name=value and Bearer forms. prefix is shown as context; value is the
// part that must not leak.
var crossingSecrets = map[string]struct{ prefix, value string }{
	"aws40":  {"", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"},
	"pathed": {"src/", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"},
	"hex64":  {"", strings.Repeat("0123456789abcdef", 4)},
	"sk":     {"sk-", "ant-api03-" + strings.Repeat("Zq9", 12)},
	"ghp":    {"ghp_", strings.Repeat("Gh7k", 9)},
	"akia":   {"", "AKIAIOSFODNN7EXAMPLE"},
	"glpat":  {"glpat-", strings.Repeat("Gl4b", 5)},
	"jwt":    {"", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.c2lnbmF0dXJlc2lnbmF0dXJl"},
	"named":  {"token=", strings.Repeat("Pw7x", 6)},
	"bearer": {"Bearer ", strings.Repeat("Ab1.", 8)},
}

// TestSyncPreview_SecretCrossingLimitNeverLeaks: the ingest preview is the
// first prompt clipped to 200 bytes before any scrub, so a secret that
// starts before byte 200 is stored cut short, below the length the scrub
// rules need. No piece of it may leave in an export, whether the export
// still has the full prompt or only the stored clip, or land in an import.
func TestSyncPreview_SecretCrossingLimitNeverLeaks(t *testing.T) {
	for name, s := range crossingSecrets {
		sec, value := s.prefix+s.value, s.value
		for lead := 140; lead < PreviewChars; lead++ {
			prompt := strings.Repeat("a ", lead/2) + strings.Repeat("b", lead%2) + " " + sec + " and some trailing words"
			stored := recall.ClipBytes(prompt, PreviewChars) // what ingest stores
			for path, got := range map[string]string{
				"export": exportPreview(prompt, stored),
				"clip":   clippedPreview(stored),
			} {
				if len(got) > PreviewChars || !utf8.ValidString(got) {
					t.Fatalf("%s/%d/%s: bad preview (%d bytes): %q", name, lead, path, len(got), got)
				}
				for k := 6; k <= len(value); k++ {
					for off := 0; off+k <= len(value); off++ {
						if frag := value[off : off+k]; strings.Contains(got, frag) {
							t.Fatalf("%s/%d/%s: preview carries a %d-byte piece %q of the secret:\n%q", name, lead, path, k, frag, got)
						}
					}
				}
			}
		}
	}
}

// TestSyncPreview_ShortTextUnchanged: a preview under the limit is only
// scrubbed.
func TestSyncPreview_ShortTextUnchanged(t *testing.T) {
	for _, in := range []string{"fix the flaky test in internal/auth", "deploy v1.2.3 to staging", ""} {
		if got := exportPreview(in, in); got != in {
			t.Errorf("exportPreview(%q) = %q", in, got)
		}
		if got := clippedPreview(in); got != in {
			t.Errorf("clippedPreview(%q) = %q", in, got)
		}
	}
}

const (
	read38 = "read read read read read read read read read read read read read read read read read read read read read read read read read read read read read read read read read read read read read read " // 190 bytes
	// docPath is a complete 197-byte documentation path.
	docPath = "docs/getting-started/preparing-your-workspace/configuring-the-editor/using-multiple-projects/working-with-branches/reviewing-pull-requests/resolving-merge-conflicts/checking-build/before-release.md"
)

// TestSyncPreview_CompleteBenignPreviewsExact: a complete first prompt of
// 196 to 200 bytes is exported exactly. Without the full prompt (an import,
// or a stored preview with no matching prompt) only a trailing word-like
// piece of 6 bytes or more is dropped, never a whole path or dotted name.
func TestSyncPreview_CompleteBenignPreviewsExact(t *testing.T) {
	if len(read38) != 190 || len(docPath) != 197 {
		t.Fatalf("fixture sizes: %d, %d", len(read38), len(docPath))
	}
	read36 := read38[:180]
	cases := []struct {
		name, in, clipped string
	}{
		{"prose196", read38 + "guides", read38 + "guides"},
		{"prose197", read38 + "reports", read38},
		{"prose198", read38 + "chapters", read38},
		{"prose199", read38 + "summaries", read38},
		{"prose200", read38 + "references", read38},
		{"shortLastWord198", read38 + "notes ok", read38 + "notes ok"},
		{"sentence200", read38 + "all notes!", read38 + "all notes!"},
		{"docPath197", docPath, docPath},
		{"readDocPath197", "Read " + docPath[5:], "Read " + docPath[5:]},
		{"dottedModule198", strings.Repeat("application.", 16) + "reader", strings.Repeat("application.", 16)},
		{"dottedOutline197", strings.Repeat("chapter-one.", 16) + "index", strings.Repeat("chapter-one.", 16) + "index"},
		{"dottedName200", read36 + "recall.cards.preview", read36 + "recall.cards."},
		{"cjk198", strings.Repeat("文", 66), strings.Repeat("文", 66)},
		{"emojiLast198", read38 + "see 🚀", read38 + "see 🚀"},
		{"emojiThenWord200", read38 + "go 🌍 ok", read38 + "go 🌍 ok"},
	}
	for _, c := range cases {
		if n := len(c.in); n < 196 || n > PreviewChars {
			t.Fatalf("%s: fixture is %d bytes", c.name, n)
		}
		if got := exportPreview(c.in, recall.ClipBytes(c.in, PreviewChars)); got != c.in {
			t.Errorf("%s: exportPreview = %q, want the prompt unchanged", c.name, got)
		}
		if got := clippedPreview(c.in); got != c.clipped {
			t.Errorf("%s: clippedPreview = %q, want %q", c.name, got, c.clipped)
		}
	}
}

// TestExportPreview_ClipFromFullPrompt: a first prompt over the limit is
// scrubbed whole, then clipped; a token-like run is dropped only when the
// clip cut inside it, and a cut marker is dropped too.
func TestExportPreview_ClipFromFullPrompt(t *testing.T) {
	read37 := read38[:185]
	cases := []struct{ name, full, want string }{
		{"cutBetweenWords", read38 + "notes more words", read38 + "notes more"},
		{"cutInsideWord", read38 + "documentation here", read38},
		{"cutInsidePath", read37 + "docs/user-guide/recall-sync.md", read37 + "docs/"},
		{"secretEndsAtLimit", read38 + "AKIAIOSFODNN7EXAMPLE rest of the prompt", read38 + "[redacted]"},
		{"markerCut", read37 + "token=" + strings.Repeat("Pw7x", 10), read37 + "token="},
	}
	for _, c := range cases {
		if got := exportPreview(c.full, recall.ClipBytes(c.full, PreviewChars)); got != c.want {
			t.Errorf("%s: exportPreview = %q, want %q", c.name, got, c.want)
		}
	}
	// A stored preview that is not the clip of the prompt is not trusted
	// to match it: the stored text goes through the fallback.
	if got := exportPreview(read38+"documentation here", read38+"secretpart"); got != read38 {
		t.Errorf("mismatched stored preview: %q", got)
	}
	// The msg body is clipped at recall.TextClipBytes: when the scrub
	// shrinks it under the limit, a secret cut at the body's end is
	// dropped like one cut at the preview limit.
	body := strings.Repeat("Qx7v", 2043) + "z " + "AKIAIOSFODNN7EXA"
	if len(body) != recall.TextClipBytes-2 {
		t.Fatalf("body fixture is %d bytes", len(body))
	}
	if got := exportPreview(body, recall.ClipBytes(body, PreviewChars)); got != "[redacted] " {
		t.Errorf("clipped body: exportPreview = %q", got)
	}
}

// indexedPrompt builds a store holding one Claude session whose first
// prompt is prompt and returns the store and the session's native id.
func indexedPrompt(t *testing.T, prompt string) (*store.Store, string) {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "claude")
	proj := filepath.Join(root, "projects", "-Users-x-app")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	id := "eeeeeeee-0000-4000-8000-00000000000e"
	content, err := json.Marshal(prompt)
	if err != nil {
		t.Fatal(err)
	}
	lines := fmt.Sprintf(`{"type":"user","message":{"role":"user","content":%s},"uuid":"e-1","timestamp":"2026-09-19T10:00:00Z","sessionId":%q,"cwd":"/Users/x/app"}`+"\n"+
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Noted."}],"usage":{"input_tokens":1,"output_tokens":1}},"uuid":"e-2","timestamp":"2026-09-19T10:00:01Z","sessionId":%q,"cwd":"/Users/x/app"}`+"\n",
		content, id, id)
	if err := os.WriteFile(filepath.Join(proj, id+".jsonl"), []byte(lines), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(base, "data", "recall.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	roots := []reader.Root{{Harness: reader.HarnessClaude, Profile: "personal", Dir: root}}
	if _, err := ingest.New(st, ingest.Options{Roots: roots}).Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	return st, id
}

// exportedPreview exports st and returns the stream and the preview of the
// card for native id.
func exportedPreview(t *testing.T, st *store.Store, native string) (string, string) {
	t.Helper()
	var stream bytes.Buffer
	if _, err := Export(&stream, st, time.Time{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, line := range bytes.Split(bytes.TrimSpace(stream.Bytes()), []byte("\n")) {
		var c Card
		if err := json.Unmarshal(line, &c); err != nil {
			t.Fatal(err)
		}
		if c.Kind == KindCard && c.NativeID == native {
			return stream.String(), c.Preview
		}
	}
	t.Fatalf("no card for %s in the export", native)
	return "", ""
}

func importedPreview(t *testing.T, stream string) string {
	t.Helper()
	dst, err := store.Open(filepath.Join(t.TempDir(), "dst.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	if _, err := Import(strings.NewReader(stream), dst, "lab", time.Now()); err != nil {
		t.Fatal(err)
	}
	var p string
	if err := dst.R.QueryRow("SELECT preview FROM card").Scan(&p); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestCards_CompleteDocPathRoundTrips: a complete 197-byte documentation
// path as the first prompt is exported and imported unchanged, and an older
// sender's raw stream of it imports unchanged too.
func TestCards_CompleteDocPathRoundTrips(t *testing.T) {
	st, native := indexedPrompt(t, docPath)
	stream, got := exportedPreview(t, st, native)
	if got != docPath {
		t.Fatalf("exported preview = %q, want the path", got)
	}
	var stored string
	if err := st.R.QueryRow("SELECT preview FROM card").Scan(&stored); err != nil || stored != docPath {
		t.Fatalf("local preview changed: %q, %v", stored, err)
	}
	if p := importedPreview(t, stream); p != docPath {
		t.Errorf("imported preview = %q, want the path", p)
	}
}

// TestCards_SecretCrossingLimitExportAndImport: a secret that crosses the
// ingest clip leaves no piece in the export (built from the full prompt)
// nor in an import of an older sender's raw clip.
func TestCards_SecretCrossingLimitExportAndImport(t *testing.T) {
	value := crossingSecrets["aws40"].value
	prompt := read38[:180] + "use " + value + " for the upload"
	st, native := indexedPrompt(t, prompt)
	stream, got := exportedPreview(t, st, native)
	if want := read38[:180] + "use [redacted] for "; got != want {
		t.Errorf("exported preview = %q, want %q", got, want)
	}
	legacy := strings.Replace(stream, `"preview":"`+got, `"preview":"`+recall.ClipBytes(prompt, PreviewChars), 1)
	if !strings.Contains(legacy, value[:10]) {
		t.Fatal("legacy stream fixture did not take the raw clip")
	}
	imported := importedPreview(t, legacy)
	if imported != read38[:180]+"use " {
		t.Errorf("imported preview = %q", imported)
	}
	for _, s := range []string{stream, imported} {
		for off := 0; off+6 <= len(value); off++ {
			if strings.Contains(s, value[off:off+6]) {
				t.Fatalf("secret piece %q leaked: %q", value[off:off+6], s)
			}
		}
	}
}
