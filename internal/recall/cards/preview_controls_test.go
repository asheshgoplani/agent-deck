package cards

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/recall"
	"github.com/asheshgoplani/agent-deck/internal/recall/store"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
	"github.com/asheshgoplani/agent-deck/internal/trace"
)

// Matrix test: secrets with embedded terminal escapes or invisible bytes crossing the 200-byte clip must leave no cut-induced fragment on any preview path.

const pcFrag = 8

// pcStep strides the start offsets to keep the matrix fast under -race; every secret kind still crosses byte 200 in many positions.
const pcStep = 10

func pcrnd(r *rand.Rand, alpha string, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = alpha[r.Intn(len(alpha))]
	}
	return string(b)
}

type pcsec struct{ kind, prefix, value, suffix string }

func pcSecrets() []pcsec {
	r := rand.New(rand.NewSource(4684))
	const up = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	const lo = "abcdefghijklmnopqrstuvwxyz"
	const dg = "0123456789"
	an := up + lo + dg
	b64 := an + "+/"
	hexl := "0123456789abcdef"
	tok := an + "_-"
	seg := func(n int) string { return pcrnd(r, an+"_-", n) }
	return []pcsec{
		{"akia", "", "AKIA" + pcrnd(r, up+dg, 16), ""},
		{"asia", "", "ASIA" + pcrnd(r, up+dg, 16), ""},
		{"awsSecret40", "", pcrnd(r, b64, 40), ""},
		{"awsSecretNamed", "aws_secret_access_key = ", pcrnd(r, b64, 40), ""},
		{"b64_44pad", "", pcrnd(r, an, 42) + "==", ""},
		{"hex32", "", pcrnd(r, hexl, 32), ""},
		{"hex32U", "", strings.ToUpper(pcrnd(r, hexl, 32)), ""},
		{"hex64", "", pcrnd(r, hexl, 64), ""},
		{"skAnt", "sk-", "ant-api03-" + pcrnd(r, tok, 60), ""},
		{"skShort", "sk-", pcrnd(r, an, 14), ""},
		{"ghp", "ghp_", pcrnd(r, an, 36), ""},
		{"ghPat", "github_pat_", pcrnd(r, an+"_", 60), ""},
		{"xoxb", "xoxb-", pcrnd(r, dg, 10) + "-" + pcrnd(r, an, 24), ""},
		{"aiza", "AIza", pcrnd(r, an+"_-", 35), ""},
		{"glpat", "glpat-", pcrnd(r, tok, 20), ""},
		{"jwt", "", "eyJ" + seg(20) + ".eyJ" + seg(30) + "." + seg(43), ""},
		{"pem", "-----BEGIN RSA PRIVATE KEY-----\n", pcrnd(r, b64, 64) + "\n" + pcrnd(r, b64, 64), "\n-----END RSA PRIVATE KEY-----"},
		{"authBearer", "Authorization: Bearer ", pcrnd(r, an+"._~+/=-", 32), ""},
		{"bareBearer", "Bearer ", pcrnd(r, an+".-", 24), ""},
		{"basic", "Authorization: Basic ", pcrnd(r, b64, 28) + "=", ""},
		{"tokenEq", "token=", pcrnd(r, an, 24), ""},
		{"passwordEq", "PASSWORD=", pcrnd(r, an+"!@#$%^*()", 18), ""},
		{"urlHttps", "https://x-access-token:", pcrnd(r, an+"_", 36), "@github.com/o/r.git"},
		{"urlPg", "postgres://admin:", pcrnd(r, an, 10) + "&" + pcrnd(r, an, 6) + "!" + pcrnd(r, an, 6), "@db.internal:5432/app"},
		{"urlAtPw", "redis://default:", pcrnd(r, an, 8) + "@" + pcrnd(r, an, 10), "@cache:6379"},
		{"qKey", "https://maps.example.com/api?key=", pcrnd(r, an+"_-", 39), "&q=x"},
		{"qSig", "https://b.s3.amazonaws.com/o?X-Amz-Signature=", pcrnd(r, hexl, 64), ""},
	}
}

type pclead struct{ name, unit string }

var pcLeads = []pclead{
	{"ascii", "lorem ipsum dolor sit amet "},
	{"lf", "line one\nline two\n"},
	{"crlf", "row one\r\nrow two\r\n"},
	{"utf8_2", "café résumé naïve "},
	{"cjk", "请检查部署配置文件"},
	{"emoji", "ok 🚀 go 🌍 "},
	{"zwsp", "a\u200bb\u200bc "},
	{"ansi", "\x1b[31mred\x1b[0m "},
	{"earlierAKIA", "AKIA" + "ZZZZYYYYXXXXWWWW" + " then "},
}

func pcfill(unit string, n int) string {
	var b strings.Builder
	for b.Len() < n {
		b.WriteString(unit)
	}
	return recall.ClipBytes(b.String(), n)
}

func pcpiece(s, value string) string {
	hit := false
	for off := 0; off+pcFrag <= len(value); off++ {
		if strings.Contains(s, value[off:off+pcFrag]) {
			hit = true
			break
		}
	}
	if !hit {
		return ""
	}
	for k := len(value); k >= pcFrag; k-- {
		for off := 0; off+k <= len(value); off++ {
			if p := value[off : off+k]; strings.Contains(s, p) {
				return p
			}
		}
	}
	return ""
}

func pctail(s string) string {
	if len(s) > 70 {
		return s[len(s)-70:]
	}
	return s
}

// impNew is the stored preview of an imported card (Import's own step).
func impNew(wire string, safe bool) string { return importPreview(wire, safe) }

// impOld is the merge-base importer: CleanText, then ClipBytes(Scrub()).
func impOld(wire string) string {
	return recall.ClipBytes(trace.Scrub(termtext.CleanText(wire)), PreviewChars)
}

type pctally struct {
	cases, anyPiece, cut, pre int
	ex                        []string
}

func (t *pctally) check(label, out, value, baseline string) {
	t.cases++
	p := pcpiece(out, value)
	if p == "" {
		return
	}
	t.anyPiece++
	if strings.Contains(baseline, p) {
		t.pre++
		return
	}
	t.cut++
	if len(t.ex) < 10 {
		t.ex = append(t.ex, fmt.Sprintf("%s: %d-byte piece %q; out tail=%q", label, len(p), p, pctail(out)))
	}
}

type pcvariant struct{ name, sec string }

// controls CleanText removes, placed inside the secret value.
var pcInSecret = []struct{ name, open, close string }{
	{"grepHL", "\x1b[01;31m\x1b[K", "\x1b[m\x1b[K"},
	{"sgr", "\x1b[1m", ""},
	{"zwsp", "\u200b", ""},
	{"bom", "\ufeff", ""},
	{"lrm", "\u200e", ""},
	{"bel", "\x07", ""},
	{"del", "\x7f", ""},
}

func pcVariants(s pcsec, withControls bool) []pcvariant {
	vs := []pcvariant{{"whole", s.prefix + s.value + s.suffix}}
	v := s.value
	if len(v) >= 16 {
		h := len(v) / 2
		vs = append(vs, pcvariant{"splitSpace", s.prefix + v[:h] + " " + v[h:] + s.suffix})
		vs = append(vs, pcvariant{"splitNL", s.prefix + v[:h] + "\n" + v[h:] + s.suffix})
	}
	if !withControls {
		return vs
	}
	for _, c := range pcInSecret {
		if c.name == "sgr" || c.name == "bom" || c.name == "lrm" || c.name == "bel" {
			continue
		}
		for _, k := range []int{5, len(v) / 2, len(v) - 3} {
			if k <= 0 || k >= len(v) {
				continue
			}
			mid := v[:k] + c.open + v[k:]
			if c.close != "" && k+4 < len(v) {
				mid = v[:k] + c.open + v[k:k+4] + c.close + v[k+4:]
			}
			vs = append(vs, pcvariant{fmt.Sprintf("%s@%d", c.name, k), s.prefix + mid + s.suffix})
		}
	}
	return vs
}

var pcPaths = []string{
	"wire: export (exportPreview)",
	"wire: fallback (syncPreview, marked safe)",
	"import new: export->import",
	"import new: fallback->import",
	"import old (base) of new export",
	"import new: legacy raw clip",
	"import new: legacy Scrub(clip) clip",
}

func pcrun(t *testing.T, withControls bool, leads []pclead, seps []string, trails []string) {
	res := map[string]*pctally{}
	for _, p := range pcPaths {
		res[p] = &pctally{}
	}
	for _, s := range pcSecrets() {
		for _, v := range pcVariants(s, withControls) {
			for _, ld := range leads {
				for _, sep := range seps {
					for _, trail := range trails {
						lo := PreviewChars - len(v.sec) - 3
						if lo < 0 {
							lo = 0
						}
						for start := lo; start <= PreviewChars+1; start += pcStep {
							leadLen := start - len(sep)
							if leadLen < 0 {
								continue
							}
							full := strings.TrimSpace(pcfill(ld.unit, leadLen) + sep + v.sec + trail)
							stored := recall.ClipBytes(full, PreviewChars)
							label := fmt.Sprintf("%s/%s/%s/sep%q/start%d", s.kind, v.name, ld.name, sep, start)
							wireBase, _, _ := cleanScrub(full)
							impBase := wireBase
							exp := exportPreview(full, stored)
							if len(exp) > PreviewChars || !utf8.ValidString(exp) {
								t.Fatalf("%s: bad export %q", label, exp)
							}
							fb := syncPreview(stored)
							res["wire: export (exportPreview)"].check(label, exp, s.value, wireBase)
							res["wire: fallback (syncPreview, marked safe)"].check(label, fb, s.value, wireBase)
							res["import new: export->import"].check(label, impNew(exp, true), s.value, impBase)
							res["import new: fallback->import"].check(label, impNew(fb, true), s.value, impBase)
							res["import old (base) of new export"].check(label, impOld(exp), s.value, impBase)
							res["import new: legacy raw clip"].check(label, impNew(stored, false), s.value, impBase)
							res["import new: legacy Scrub(clip) clip"].check(label, impNew(recall.ClipBytes(trace.Scrub(stored), PreviewChars), false), s.value, impBase)
						}
					}
				}
			}
		}
	}
	bad := false
	for _, p := range pcPaths {
		r := res[p]
		t.Logf("PATH %-42s cases=%d anyPiece>=8=%d cutInduced>=8=%d preExistingGap=%d", p, r.cases, r.anyPiece, r.cut, r.pre)
		for _, e := range r.ex {
			t.Logf("   LEAK %s", e)
		}
		if r.cut > 0 {
			bad = true
		}
	}
	if bad {
		t.Errorf("cut-induced fragments survive")
	}
}

func TestControlsMatrixMain(t *testing.T) {
	pcrun(t, false, []pclead{pcLeads[0]}, []string{" "}, []string{" and then more words follow here"})
}

func TestControlsMatrixInSecretControls(t *testing.T) {
	pcrun(t, true, []pclead{pcLeads[7]}, []string{" "}, []string{" tail words"})
}

// Real Import vs impNew, on a sample, to validate the model.
func pcrealImport(t *testing.T, preview string, safe bool) string {
	t.Helper()
	dst, err := store.Open(filepath.Join(t.TempDir(), "dst.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	sess, _ := json.Marshal(map[string]any{"kind": "session", "harness": "claude", "profile": "p", "native_id": "n1", "turns": 1})
	cm := map[string]any{"kind": "card", "harness": "claude", "profile": "p", "native_id": "n1", "preview": preview}
	if safe {
		cm["preview_safe"] = true
	}
	card, _ := json.Marshal(cm)
	stream := `{"kind":"header","version":1,"host_uid":"00112233445566778899aabbccddeeff"}` + "\n" + string(sess) + "\n" + string(card) + "\n"
	if _, err := Import(strings.NewReader(stream), dst, "lab", time.Now()); err != nil {
		t.Fatal(err)
	}
	var p string
	if err := dst.R.QueryRow("SELECT preview FROM card").Scan(&p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestControlsImportModelMatchesReal(t *testing.T) {
	n, diff := 0, 0
	for i, s := range pcSecrets() {
		for j, v := range pcVariants(s, true) {
			if (i+j)%24 != 0 {
				continue
			}
			for _, start := range []int{185, 199} {
				full := strings.TrimSpace(pcfill("lorem \x1b[31mipsum\x1b[0m ", start) + " " + v.sec + " tail")
				stored := recall.ClipBytes(full, PreviewChars)
				for _, c := range []struct {
					w    string
					safe bool
				}{{exportPreview(full, stored), true}, {stored, false}, {stored, true}} {
					n++
					if a, b := pcrealImport(t, c.w, c.safe), impNew(c.w, c.safe); a != b {
						diff++
						if diff < 5 {
							t.Errorf("model mismatch %s/%s: real %q model %q", s.kind, v.name, pctail(a), pctail(b))
						}
					}
				}
			}
		}
	}
	t.Logf("import model checked=%d mismatches=%d", n, diff)
}

// Targeted: grep-highlighted AWS key / JWT cut at 200, new sender -> new importer.
func TestControlsTargeted(t *testing.T) {
	akia := "AKIA" + "Q7W2E9R4T6Y1U3I5"
	jwt := "eyJ" + "hbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9" + ".eyJ" + "zdWIiOiIxMjM0NTY3ODkwIn0" + ".c2lnbmF0dXJlLXZhbHVlLWhlcmUtYWJj"
	gh := "ghp_" + "a1B2c3D4e5F6g7H8i9J0k1L2m3N4o5P6q7R8"
	cases := []struct{ name, sec, value string }{
		{"akia grep-highlight 'Q7W2'", akia[:4] + "\x1b[01;31m\x1b[K" + akia[4:8] + "\x1b[m\x1b[K" + akia[8:], akia},
		{"akia zwsp inside", akia[:12] + "\u200b" + akia[12:], akia},
		{"ghp grep-highlight", gh[:10] + "\x1b[01;31m\x1b[K" + gh[10:14] + "\x1b[m\x1b[K" + gh[14:], gh},
		{"jwt sgr inside sig", jwt[:60] + "\x1b[1m" + jwt[60:], jwt},
	}
	for _, c := range cases {
		for _, cutAt := range []int{3, 6, 10, 16} {
			// place so that the clean value is cut after cutAt+ bytes of its tail part
			pre := strings.Repeat("w ", 100)
			// recompute lead so the raw secret ends cutAt bytes past 200
			leadLen := PreviewChars - (len(c.sec) - cutAt) - 1
			full := strings.TrimSpace(recall.ClipBytes(pre, leadLen) + " " + c.sec + " tail")
			stored := recall.ClipBytes(full, PreviewChars)
			exp := exportPreview(full, stored)
			uncut := pcrealImport(t, trace.Scrub("x "+c.sec+" y"), true)
			got := pcrealImport(t, exp, true)
			leg := pcrealImport(t, stored, false)
			t.Logf("%-28s rawCut=%2d | wire tail=%q | import(new sender)=%q piece=%q | legacy import piece=%q | uncut import=%q",
				c.name, cutAt, pctail(exp)[max(0, len(pctail(exp))-40):], pctail(got)[max(0, len(pctail(got))-30):], pcpiece(got, c.value), pcpiece(leg, c.value), uncut)
		}
	}
}

// Over-redaction: complete benign prompts 190-200 bytes export exactly as Scrub(full)
// and the new importer stores them exactly (real Import).
func TestControlsBenign(t *testing.T) {
	bases := []string{
		strings.Repeat("read ", 40),
		"docs/" + strings.Repeat("guide-", 40),
		strings.Repeat("pkg.sub.", 30),
		strings.Repeat("internal/recall/cards/cards.go ", 10),
		strings.Repeat("/usr/local/share/agent-deck/", 10),
		strings.Repeat("文档", 40),
		strings.Repeat("配置文件", 20),
		strings.Repeat("ok 🚀 ", 40),
		strings.Repeat("👍🏽", 30),
		strings.Repeat("see https://example.com/a/b?q=1 ", 10),
		strings.Repeat("version 1.2.3-rc.4 ", 15),
		strings.Repeat("abcdefghijklmnopqrstuvwxyz", 10),
		strings.Repeat("ssh://git@github.com:22/o/r ", 10),
		strings.Repeat("github.com/asheshgoplani/agent-deck/internal/recall.", 5),
		strings.Repeat("CamelCaseIdentifierName", 10),
		strings.Repeat("snake_case_identifier_name ", 10),
		strings.Repeat("e3b0c442 ", 25),
		strings.Repeat("Read the README.md then RUN make test ", 6),
	}
	bad, n := 0, 0
	for _, b := range bases {
		for L := 190; L <= 200; L += 2 {
			full := strings.TrimSpace(recall.ClipBytes(b, L))
			if len(full) < 188 {
				continue
			}
			n++
			want := trace.Scrub(full)
			exp := exportPreview(full, recall.ClipBytes(full, PreviewChars))
			imp := pcrealImport(t, exp, true)
			if exp != want || imp != termtext.CleanText(want) {
				bad++
				t.Errorf("benign %dB %q: export %q import %q want %q", len(full), pctail(full), pctail(exp), pctail(imp), pctail(want))
			}
		}
	}
	t.Logf("benign complete previews checked=%d mismatched=%d", n, bad)
}

// Legacy (unmarked) trade-off: how much a complete benign preview loses.
func TestControlsLegacyTradeoff(t *testing.T) {
	for _, full := range []string{
		strings.TrimSpace(recall.ClipBytes(strings.Repeat("read ", 40), 199)) + "references",
		"short prompt about recall.cards.preview",
		strings.Repeat("x ", 95) + "docs/guide.md",
		strings.Repeat("x ", 95) + "请检查部署配置",
	} {
		got := pcrealImport(t, full, false)
		t.Logf("legacy %3dB tail=%q -> %3dB tail=%q", len(full), pctail(full)[max(0, len(pctail(full))-30):], len(got), pctail(got)[max(0, len(pctail(got))-30):])
	}
}

func TestControlsPlainURLs(t *testing.T) {
	plain := []string{
		"https://example.com/path?q=1&page=2",
		"http://localhost:8080/api/v1",
		"https://[::1]:8443/x",
		"ssh://git@github.com:22/org/repo.git",
		"git@github.com:org/repo.git",
		"https://github.com/@scope/pkg",
		"https://example.com/?keyboard=us&mykey=1&monkey=2",
		"mailto:dev@example.com",
		"https://user@example.com/repo",
		"file:///tmp/a:b@c",
		"https://example.com/a:b@c/d",
		"see http://host:80 and mail me@x.org",
		"https://docs.example.com/v2/guide#section:intro@top",
		"postgres://db.internal:5432/app",
		"http://user@host:8080/path",
		"https://example.com/search?q=a:b@c",
		"https://example.com/x?keys=1&signal=2&sigma=3",
		"time 12:30 at http://h/",
		"C:\\Users\\me\\file.txt",
		"http://[2001:db8::1]:80/",
	}
	changed := 0
	for _, u := range plain {
		if got := trace.Scrub(u); got != u {
			changed++
			t.Logf("PLAIN URL CHANGED %q -> %q", u, got)
		}
	}
	t.Logf("plain URLs=%d changed=%d", len(plain), changed)
}

// Hostile remote: oversized, marked-safe, weird previews must not crash or store > limit.
func TestControlsHostile(t *testing.T) {
	big := strings.Repeat("A", 1<<16)
	for _, p := range []string{
		big, "\x1b[" + big, strings.Repeat("://u:", 4000), strings.Repeat("eyJ.", 8000),
		strings.Repeat("\xff", 500), strings.Repeat("[redac", 100), "",
	} {
		for _, safe := range []bool{true, false} {
			got := pcrealImport(t, p, safe)
			if len(got) > PreviewChars || !utf8.ValidString(got) {
				t.Errorf("hostile %d bytes safe=%v -> %d bytes valid=%v", len(p), safe, len(got), utf8.ValidString(got))
			}
		}
	}
}
