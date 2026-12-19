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
	"github.com/asheshgoplani/agent-deck/internal/trace"
)

// awsKeyID and awsKeyID2 are AWS key id shaped test values, built so the
// source holds no key id literal.
var (
	awsKeyID  = "AKIA" + "IOSFODNN7EXAMPLE"
	awsKeyID2 = "AKIA" + "J7Q2ZK4M5N6P8R0T"
)

// crossingSecrets are secrets of every length-gated scrub rule, plus the
// name=value, Bearer and URL password forms. prefix and suffix are shown
// as context; value is the part that must not leak.
var crossingSecrets = []struct{ name, prefix, value, suffix string }{
	{"aws40", "", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", ""},
	{"pathed", "src/", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", ""},
	{"hex64", "", strings.Repeat("0123456789abcdef", 4), ""},
	{"sk", "sk-", "ant-api03-" + strings.Repeat("Zq9", 12), ""},
	{"ghp", "ghp_", strings.Repeat("Gh7k", 9), ""},
	{"akia", "", awsKeyID, ""},
	{"glpat", "glpat-", strings.Repeat("Gl4b", 5), ""},
	{"jwt", "", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.c2lnbmF0dXJlc2lnbmF0dXJl", ""},
	{"named", "token=", strings.Repeat("Pw7x", 6), ""},
	{"bearer", "Bearer ", strings.Repeat("Ab1.", 8), ""},
	{"urlPassword", "postgres://admin:", "Tr0ub4dor&3horse!battery", "@db.internal:5432/app"},
}

// crossingPrompt places sec so that it starts at byte lead+1.
func crossingPrompt(lead int, sec string) string {
	return strings.Repeat("a ", lead/2) + strings.Repeat("b", lead%2) + " " + sec + " and some trailing words"
}

// secretPiece returns a piece of value of 6 bytes or more found in s.
func secretPiece(s, value string) string {
	for k := len(value); k >= 6; k-- {
		for off := 0; off+k <= len(value); off++ {
			if frag := value[off : off+k]; strings.Contains(s, frag) {
				return frag
			}
		}
	}
	return ""
}

// TestSyncPreview_SecretCrossingLimitNeverLeaks: the ingest preview is the
// first prompt clipped to 200 bytes before any scrub, so a secret that
// starts before byte 200 is stored cut short, below the length the scrub
// rules need. When only that clip is known (an import from an older
// sender), no piece of the secret may land.
func TestSyncPreview_SecretCrossingLimitNeverLeaks(t *testing.T) {
	for _, s := range crossingSecrets {
		for lead := 140; lead < PreviewChars; lead++ {
			got := syncPreview(recall.ClipBytes(crossingPrompt(lead, s.prefix+s.value+s.suffix), PreviewChars))
			if len(got) > PreviewChars || !utf8.ValidString(got) {
				t.Fatalf("%s/%d: bad preview (%d bytes): %q", s.name, lead, len(got), got)
			}
			if frag := secretPiece(got, s.value); frag != "" {
				t.Fatalf("%s/%d: preview carries a %d-byte piece %q of the secret:\n%q", s.name, lead, len(frag), frag, got)
			}
		}
	}
}

// TestSyncPreview_ShortTextUnchanged: a preview under the limit is only
// scrubbed.
func TestSyncPreview_ShortTextUnchanged(t *testing.T) {
	for _, in := range []string{"fix the flaky test in internal/auth", "deploy v1.2.3 to staging", ""} {
		if got := syncPreview(in); got != in {
			t.Errorf("syncPreview(%q) = %q", in, got)
		}
	}
}

const (
	read38 = "read read read read read read read read read read read read read read read read read read read read read read read read read read read read read read read read read read read read read read " // 190 bytes
	// docPath is a complete 197-byte documentation path.
	docPath = "docs/getting-started/preparing-your-workspace/configuring-the-editor/using-multiple-projects/working-with-branches/reviewing-pull-requests/resolving-merge-conflicts/checking-build/before-release.md"
)

// benignPreviews are complete first prompts of 196 to 200 bytes. clipped
// is what an import of one makes of it: without the full prompt only a
// trailing word-like piece of 6 bytes or more is dropped, never a whole
// path or dotted name.
var benignPreviews = []struct{ name, in, clipped string }{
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
	{"dottedName200", read38[:180] + "recall.cards.preview", read38[:180] + "recall.cards."},
	{"cjk198", strings.Repeat("文", 66), strings.Repeat("文", 66)},
	{"emojiLast198", read38 + "see 🚀", read38 + "see 🚀"},
	{"emojiThenWord200", read38 + "go 🌍 ok", read38 + "go 🌍 ok"},
}

// TestSyncPreview_CompleteBenignPreviewsExact: the import-side fallback
// keeps paths, dotted names and short last words of a complete preview.
func TestSyncPreview_CompleteBenignPreviewsExact(t *testing.T) {
	if len(read38) != 190 || len(docPath) != 197 {
		t.Fatalf("fixture sizes: %d, %d", len(read38), len(docPath))
	}
	for _, c := range benignPreviews {
		if n := len(c.in); n < 196 || n > PreviewChars {
			t.Fatalf("%s: fixture is %d bytes", c.name, n)
		}
		if got := syncPreview(c.in); got != c.clipped {
			t.Errorf("%s: syncPreview = %q, want %q", c.name, got, c.clipped)
		}
	}
}

// indexedPrompts builds a store holding one Claude session per prompt,
// each with that first prompt, and returns the store and the sessions'
// native ids.
func indexedPrompts(t *testing.T, prompts []string) (*store.Store, []string) {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "claude")
	proj := filepath.Join(root, "projects", "-Users-x-app")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(prompts))
	for i, prompt := range prompts {
		id := fmt.Sprintf("eeeeeeee-0000-4000-8000-%012d", i)
		ids[i] = id
		content, err := json.Marshal(prompt)
		if err != nil {
			t.Fatal(err)
		}
		lines := fmt.Sprintf(`{"type":"user","message":{"role":"user","content":%s},"uuid":"e-%d-1","timestamp":"2026-09-19T10:00:00Z","sessionId":%q,"cwd":"/Users/x/app"}`+"\n"+
			`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Noted."}],"usage":{"input_tokens":1,"output_tokens":1}},"uuid":"e-%d-2","timestamp":"2026-09-19T10:00:01Z","sessionId":%q,"cwd":"/Users/x/app"}`+"\n",
			content, i, id, i, id)
		if err := os.WriteFile(filepath.Join(proj, id+".jsonl"), []byte(lines), 0o644); err != nil {
			t.Fatal(err)
		}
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
	return st, ids
}

// exportPreviews exports st and returns the stream and the card previews
// by native id.
func exportPreviews(t *testing.T, st *store.Store) (string, map[string]string) {
	t.Helper()
	var stream bytes.Buffer
	if _, err := Export(&stream, st, time.Time{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	previews := map[string]string{}
	for _, line := range bytes.Split(bytes.TrimSpace(stream.Bytes()), []byte("\n")) {
		var c Card
		if err := json.Unmarshal(line, &c); err != nil {
			t.Fatal(err)
		}
		if c.Kind == KindCard {
			previews[c.NativeID] = c.Preview
		}
	}
	return stream.String(), previews
}

// legacyStream rewrites every card line of stream as an older sender
// exported it: the preview is raw[native id] and no preview_safe marker.
func legacyStream(t *testing.T, stream string, raw map[string]string) string {
	t.Helper()
	var out strings.Builder
	for _, line := range strings.Split(strings.TrimSpace(stream), "\n") {
		var c map[string]any
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			t.Fatal(err)
		}
		if c["kind"] == KindCard {
			c["preview"] = raw[c["native_id"].(string)]
			delete(c, "preview_safe")
			b, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			line = string(b)
		}
		out.WriteString(line + "\n")
	}
	return out.String()
}

// importPreviews imports stream into a new store and returns the card
// previews by native id.
func importPreviews(t *testing.T, stream string) map[string]string {
	t.Helper()
	dst, err := store.Open(filepath.Join(t.TempDir(), "dst.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	if _, err := Import(strings.NewReader(stream), dst, "lab", time.Now()); err != nil {
		t.Fatal(err)
	}
	rows, err := dst.R.Query("SELECT s.native_id, c.preview FROM card c JOIN session s ON s.sess_id=c.sess_id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	previews := map[string]string{}
	for rows.Next() {
		var id, p string
		if err := rows.Scan(&id, &p); err != nil {
			t.Fatal(err)
		}
		previews[id] = p
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return previews
}

// TestCards_SecretCrossingLimitExportAndImport: a secret that crosses the
// ingest clip leaves no piece in an export, which builds the preview from
// the full first prompt, nor lands from an older sender's raw clip.
func TestCards_SecretCrossingLimitExportAndImport(t *testing.T) {
	type sample struct{ name, value, prompt string }
	var samples []sample
	var prompts []string
	for _, s := range crossingSecrets {
		for lead := 140; lead < PreviewChars; lead += 3 {
			p := crossingPrompt(lead, s.prefix+s.value+s.suffix)
			samples = append(samples, sample{fmt.Sprintf("%s/%d", s.name, lead), s.value, p})
			prompts = append(prompts, p)
		}
	}
	st, ids := indexedPrompts(t, prompts)
	stream, exported := exportPreviews(t, st)
	raw := map[string]string{}
	for i, id := range ids {
		raw[id] = recall.ClipBytes(samples[i].prompt, PreviewChars)
	}
	imported := importPreviews(t, legacyStream(t, stream, raw))
	for i, id := range ids {
		s := samples[i]
		for side, got := range map[string]string{"export": exported[id], "import": imported[id]} {
			if len(got) > PreviewChars || !utf8.ValidString(got) {
				t.Fatalf("%s %s: bad preview (%d bytes): %q", s.name, side, len(got), got)
			}
			if frag := secretPiece(got, s.value); frag != "" {
				t.Fatalf("%s %s: preview carries a %d-byte piece %q of the secret:\n%q", s.name, side, len(frag), frag, got)
			}
		}
	}
}

// TestCards_ExportPreviewFromFullPrompt: export scrubs the whole first
// prompt, then clips it. A complete prompt of up to 200 bytes leaves
// exactly as it is; a longer one loses a token-like run only when the
// clip cut inside it, plus a cut "[redacted]" marker. The stored preview is
// the same derivation (scrubbed at ingest).
func TestCards_ExportPreviewFromFullPrompt(t *testing.T) {
	read37 := read38[:185]
	// The msg body is clipped at recall.TextClipBytes; a scrub that shrinks
	// it under the limit leaves its end a cut, handled like the clip.
	longBody := strings.Repeat("Qx7v", 2043) + "z " + awsKeyID + " and more"
	cases := []struct{ name, prompt, want string }{
		{"cutBetweenWords", read38 + "notes more words", read38 + "notes more"},
		{"cutInsideWord", read38 + "documentation here", read38},
		{"cutInsidePath", read37 + "docs/user-guide/recall-sync.md", read37 + "docs/"},
		{"secretEndsAtLimit", read38 + awsKeyID + " rest of the prompt", read38 + "[redacted]"},
		{"markerCut", read37 + "token=" + strings.Repeat("Pw7x", 10), read37 + "token="},
		{"secretCrossing", read38[:180] + "use " + crossingSecrets[0].value + " for the upload", read38[:180] + "use [redacted] for "},
		{"bodyClipCutsSecret", longBody, "[redacted]"},
	}
	for _, c := range benignPreviews {
		cases = append(cases, struct{ name, prompt, want string }{c.name, c.in, c.in})
	}
	prompts := make([]string, len(cases))
	for i, c := range cases {
		prompts[i] = c.prompt
	}
	st, ids := indexedPrompts(t, prompts)
	stream, exported := exportPreviews(t, st)
	for i, c := range cases {
		if got := exported[ids[i]]; got != c.want {
			t.Errorf("%s: exported preview = %q, want %q", c.name, got, c.want)
		}
	}
	for i, c := range cases {
		var stored string
		if err := st.R.QueryRow("SELECT c.preview FROM card c JOIN session s ON s.sess_id=c.sess_id WHERE s.native_id=?", ids[i]).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		// Ingest now scrubs at store time (previewtext.IngestPreview), so the
		// stored preview is the safe derivation, not the raw clip.
		if stored != c.want {
			t.Errorf("%s: local preview is %q, want %q", c.name, stored, c.want)
		}
	}
	// The sender marks its previews safe, so every one imports exactly as
	// exported, a complete benign preview included.
	imported := importPreviews(t, stream)
	for i, c := range cases {
		if got := imported[ids[i]]; got != c.want {
			t.Errorf("%s: imported preview = %q, want %q", c.name, got, c.want)
		}
	}
	// An older sender's stream carries no marker: its preview cannot be
	// told from a clip, so it fails closed to the placeholder.
	raw := map[string]string{}
	for i, c := range cases {
		raw[ids[i]] = recall.ClipBytes(c.prompt, PreviewChars)
	}
	legacy := importPreviews(t, legacyStream(t, stream, raw))
	for i, c := range benignPreviews {
		want := legacyPlaceholder
		if got := legacy[ids[len(cases)-len(benignPreviews)+i]]; got != want {
			t.Errorf("%s: legacy imported preview = %q, want %q", c.name, got, want)
		}
	}
}

// legacyLeads are the openings of a prompt that make an older sender's
// preview arrive shorter than its 200-byte clip: an earlier key the
// sender scrubbed to "[redacted]", and CRLF line ends, ANSI colour and
// zero-width spaces that import's terminal cleaning removes.
var legacyLeads = []struct{ name, head, unit string }{
	{"earlierKey", "key " + awsKeyID2 + " and ", "a "},
	{"crlf", "", "ab\r\n"},
	{"ansi", "", "\x1b[31mred\x1b[0m "},
	{"zwsp", "", "a\u200b "},
}

// legacyPrompt fills head with unit to lead bytes, then places sec after
// a space so that it starts at byte lead+1.
func legacyPrompt(head, unit string, lead int, sec string) string {
	p := head
	for len(p)+len(unit) <= lead {
		p += unit
	}
	return p + strings.Repeat("a", lead-len(p)) + " " + sec + " and some trailing words"
}

// TestCards_LegacyImportOfShrunkClipNeverLeaks: an older sender exported
// the raw ingest clip, or its scrub (ClipBytes(Scrub(clip), 200)). An
// earlier key the scrub shortened, or controls the importer's cleaning
// removes, bring that clip under 197 bytes, yet it may still end in the
// start of a secret cut at byte 200. No piece of it may land.
func TestCards_LegacyImportOfShrunkClipNeverLeaks(t *testing.T) {
	type sample struct{ name, value, prompt string }
	var samples []sample
	var prompts []string
	for _, l := range legacyLeads {
		for _, s := range crossingSecrets {
			for lead := 150; lead < PreviewChars; lead += 3 {
				p := legacyPrompt(l.head, l.unit, lead, s.prefix+s.value+s.suffix)
				samples = append(samples, sample{fmt.Sprintf("%s/%s/%d", l.name, s.name, lead), s.value, p})
				prompts = append(prompts, p)
			}
		}
	}
	// An incomplete escape sequence can consume the first letter of a
	// secret during terminal cleaning. Cut the JWT at and just past its
	// first dot, and also send complete credentials followed by prose.
	const header = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9."
	const jwt = header + "eyJzdWIiOiIxMjM0In0.c2lnbmF0dXJlc2lnbmF0dXJl"
	const atDot = PreviewChars - len(" \x1b["+header)
	for _, s := range []sample{
		{"jwtCutAtDot", jwt, crossingPrompt(atDot, "\x1b["+jwt)},
		{"jwtCutPastDot", jwt, crossingPrompt(atDot-1, "\x1b["+jwt)},
		{"jwtComplete", jwt, crossingPrompt(0, "\x1b["+jwt)},
		{"akiaComplete", awsKeyID, crossingPrompt(0, "\x1b[0 "+awsKeyID)},
	} {
		samples = append(samples, s)
		prompts = append(prompts, s.prompt)
	}
	st, ids := indexedPrompts(t, prompts)
	stream, _ := exportPreviews(t, st)
	rawClip, scrubbedClip := map[string]string{}, map[string]string{}
	for i, id := range ids {
		clip := recall.ClipBytes(samples[i].prompt, PreviewChars)
		rawClip[id] = clip
		scrubbedClip[id] = recall.ClipBytes(trace.Scrub(clip), PreviewChars)
	}
	for wire, raw := range map[string]map[string]string{"raw clip": rawClip, "scrubbed clip": scrubbedClip} {
		imported := importPreviews(t, legacyStream(t, stream, raw))
		for i, id := range ids {
			s := samples[i]
			got, ok := imported[id]
			if !ok {
				t.Fatalf("%s %s: missing imported preview", s.name, wire)
			}
			if len(got) > PreviewChars || !utf8.ValidString(got) {
				t.Fatalf("%s %s: bad preview (%d bytes): %q", s.name, wire, len(got), got)
			}
			if frag := secretPiece(got, s.value); frag != "" {
				t.Errorf("%s %s: imported preview carries a %d-byte piece of the secret", s.name, wire, len(frag))
			}
		}
	}
}
