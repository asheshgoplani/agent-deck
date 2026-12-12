package openpages

import (
	"bytes"
	"go/format"
	"os"
	"strings"
	"testing"
)

func TestRenderMarkdownRefusesBidiC1C0LinkTargets(t *testing.T) {
	cases := []struct {
		name    string
		ch      string
		escaped string
	}{
		{"RLO U+202E", "\u202e", `\u202e`},
		{"LRE U+202A", "\u202a", `\u202a`},
		{"LRI U+2066", "\u2066", `\u2066`},
		{"PDI U+2069", "\u2069", `\u2069`},
		{"LRM U+200E", "\u200e", `\u200e`},
		{"RLM U+200F", "\u200f", `\u200f`},
		{"ALM U+061C", "\u061c", `\u061c`},
		{"C1 U+0080", "\u0080", `\u0080`},
		{"C1 NEL U+0085", "\u0085", `\u0085`},
		{"C1 CSI U+009B", "\u009b", `\u009b`},
		{"C1 U+009F", "\u009f", `\u009f`},
		{"C0 BEL U+0007", "\u0007", `\u0007`},
		{"C0 ESC U+001B", "\u001b", `\u001b`},
		{"DEL U+007F", "\u007f", `\u007f`},
		{"LS U+2028", "\u2028", `\u2028`},
		{"PS U+2029", "\u2029", `\u2029`},
	}

	for _, tc := range cases {
		t.Run("bare/"+tc.name, func(t *testing.T) {
			md := "Check https://evil.example/p/" + tc.ch + "moc.detsurt now.\n"
			out := string(RenderMarkdown([]byte(md), "t"))
			if strings.Contains(out, "<a ") {
				t.Fatalf("bare URL with %s must not render as <a>:\n%s", tc.name, out)
			}
			if !strings.Contains(out, tc.escaped) {
				t.Fatalf("bare URL with %s must show escaped %q:\n%s", tc.name, tc.escaped, out)
			}
			if strings.Contains(out, tc.ch) {
				t.Fatalf("bare URL with %s leaked raw control char:\n%s", tc.name, out)
			}
		})

		t.Run("autolink/"+tc.name, func(t *testing.T) {
			md := "Check <https://evil.example/p/" + tc.ch + "moc.detsurt> now.\n"
			out := string(RenderMarkdown([]byte(md), "t"))
			if strings.Contains(out, "<a ") {
				t.Fatalf("autolink with %s must not render as <a>:\n%s", tc.name, out)
			}
			if !strings.Contains(out, tc.escaped) {
				t.Fatalf("autolink with %s must show escaped %q:\n%s", tc.name, tc.escaped, out)
			}
			if strings.Contains(out, tc.ch) {
				t.Fatalf("autolink with %s leaked raw control char:\n%s", tc.name, out)
			}
		})

		t.Run("mdlink/"+tc.name, func(t *testing.T) {
			md := "[docs](https://evil.example/p/" + tc.ch + "moc.detsurt)\n"
			out := string(RenderMarkdown([]byte(md), "t"))
			if strings.Contains(out, "<a ") {
				t.Fatalf("markdown link with %s target must not render as <a>:\n%s", tc.name, out)
			}
			if !strings.Contains(out, tc.escaped) {
				t.Fatalf("markdown link with %s target must show escaped %q:\n%s", tc.name, tc.escaped, out)
			}
			if strings.Contains(out, tc.ch) {
				t.Fatalf("markdown link with %s target leaked raw control char:\n%s", tc.name, out)
			}
		})
	}
}

func TestRenderMarkdownRefusesEntityEncodedBidiInLinkTarget(t *testing.T) {
	md := "[docs](https://evil.example/p/&#x202e;moc.detsurt)\n"
	out := string(RenderMarkdown([]byte(md), "t"))
	if strings.Contains(out, "<a ") {
		t.Fatalf("entity-encoded bidi link target must not render as <a>:\n%s", out)
	}
	if !strings.Contains(out, `\u202e`) {
		t.Fatalf("expected escaped \\u202e in output:\n%s", out)
	}
}

func TestRenderMarkdownSanitizesLinkLabelAndPreservesValidLinks(t *testing.T) {
	md := "[report\u202egnp.exe\u009b31m\u061c](https://example.com/a)\n\n" +
		"[`code`](https://example.com/b)\n\n" +
		"[`code\u202ebad`](https://example.com/c)\n\n" +
		"https://m\u00fcnchen.example/caf\u00e9\n\n" +
		"[\u062a\u0642\u0631\u064a\u0631](https://example.com/ar) [\u05e9\u05dc\u05d5\u05dd](https://example.com/he)\n"
	out := string(RenderMarkdown([]byte(md), "t"))

	if !strings.Contains(out, `<a href="https://example.com/a">report\u202egnp.exe\u009b31m\u061c</a>`) {
		t.Fatalf("expected sanitized link label:\n%s", out)
	}
	if !strings.Contains(out, `<a href="https://example.com/c"><code>code\u202ebad</code></a>`) {
		t.Fatalf("expected sanitized code span inside link label:\n%s", out)
	}
	for _, raw := range []string{"\u202e", "\u009b", "\u061c"} {
		if strings.Contains(out, raw) {
			t.Fatalf("leaked raw unsafe char %q:\n%s", raw, out)
		}
	}
	for _, want := range []string{
		`<a href="https://example.com/b"><code>code</code></a>`,
		`<a href="https://münchen.example/café">https://münchen.example/café</a>`,
		`<a href="https://example.com/ar">تقرير</a>`,
		`<a href="https://example.com/he">שלום</a>`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("legitimate link broken, missing %q in:\n%s", want, out)
		}
	}
}

// Rework F1 (both reviewers): linked images such as README badges must keep
// their <img> tag inside <a> rather than leaking the internal \x01 placeholder.
func TestRenderMarkdownPreservesLinkedImagesAndSanitizesImageAlt(t *testing.T) {
	md := "[![build](https://img.example/b.svg)](https://ci.example/run)\n\n" +
		"![al\u202et](https://img.example/a.png)\n\n" +
		"[![badge\u202e](https://img.example/b.svg)](https://ci.example/run)\n"
	out := string(RenderMarkdown([]byte(md), "t"))

	wantBadge := `<a href="https://ci.example/run"><img src="https://img.example/b.svg" alt="build" loading="lazy"></a>`
	if !strings.Contains(out, wantBadge) {
		t.Fatalf("linked image broken, want %q in:\n%s", wantBadge, out)
	}
	if strings.Contains(out, `\u0001`) {
		t.Fatalf("internal hold placeholder leaked into output:\n%s", out)
	}
	if strings.Contains(out, "\u202e") {
		t.Fatalf("raw bidi override leaked in image alt:\n%s", out)
	}
	if !strings.Contains(out, `alt="al\u202et"`) {
		t.Fatalf("expected escaped image alt in:\n%s", out)
	}
	if !strings.Contains(out, `<a href="https://ci.example/run"><img src="https://img.example/b.svg" alt="badge\u202e" loading="lazy"></a>`) {
		t.Fatalf("expected sanitized alt inside linked image:\n%s", out)
	}
}

// Rework F2 (Verdict 1): bare URLs, autolinks, and Markdown links with
// &region= / &copy= / &section= / &param= / &notify= / &lt= query parameters
// must not be rewritten via HTML entity prefix matching.
func TestRenderMarkdownPreservesQueryParametersWithAmpersand(t *testing.T) {
	const rawURL = "https://example.com/s?q=1&region=us&copy=2&section=3&param=4&notify=5&lt=6"
	const escapedURL = "https://example.com/s?q=1&amp;region=us&amp;copy=2&amp;section=3&amp;param=4&amp;notify=5&amp;lt=6"

	md := "see " + rawURL + " ok\n\n" +
		"<" + rawURL + ">\n\n" +
		"[search](" + rawURL + ")\n"
	out := string(RenderMarkdown([]byte(md), "t"))

	for _, bad := range []string{"®", "©", "§", "¶", "¬", "&lt;="} {
		if strings.Contains(out, bad) {
			t.Fatalf("query parameter was mangled into %q:\n%s", bad, out)
		}
	}
	wantBare := `<a href="` + escapedURL + `">` + escapedURL + `</a>`
	if strings.Count(out, wantBare) != 2 {
		t.Fatalf("expected bare URL and autolink to preserve query params (%q x2):\n%s", wantBare, out)
	}
	wantMD := `<a href="` + escapedURL + `">search</a>`
	if !strings.Contains(out, wantMD) {
		t.Fatalf("expected markdown link to preserve query params (%q):\n%s", wantMD, out)
	}
}

// Rework F3 (Verdict 1): bidi overrides placed just outside a link token must
// be escaped in prose and anchors must be CSS bidi-isolated.
func TestRenderMarkdownEscapesBidiOutsideLinksAndIsolatesAnchors(t *testing.T) {
	md := "\u202e https://evil.example/moc.elgoog//:sptth\n\n" +
		"\u202ehttps://evil.example/moc.elgoog//:sptth\n\n" +
		"\u202e [docs](https://evil.example/x)\n"
	out := string(RenderMarkdown([]byte(md), "t"))

	if strings.Contains(out, "\u202e") {
		t.Fatalf("raw bidi override outside link leaked into HTML:\n%s", out)
	}
	if strings.Count(out, `\u202e`) < 3 {
		t.Fatalf("expected escaped \\u202e outside links:\n%s", out)
	}
	if !strings.Contains(out, "unicode-bidi:isolate") {
		t.Fatalf("expected anchor CSS bidi isolation in:\n%s", out)
	}
}

// Rework F5 (Verdict 1) / F2 (Review 2): bare URLs and autolinks that
// net/url.Parse rejects (unescaped %) stay linkified as before.
func TestRenderMarkdownKeepsBareAndAutolinkWithUnescapedPercent(t *testing.T) {
	md := "see https://example.com/100%/x and https://example.com/50%off and <https://example.com/100%> and <https://example.com/a%zz>\n"
	out := string(RenderMarkdown([]byte(md), "t"))

	for _, want := range []string{
		`<a href="https://example.com/100%/x">https://example.com/100%/x</a>`,
		`<a href="https://example.com/50%off">https://example.com/50%off</a>`,
		`<a href="https://example.com/100%">https://example.com/100%</a>`,
		`<a href="https://example.com/a%zz">https://example.com/a%zz</a>`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing link %q in:\n%s", want, out)
		}
	}
}

// Rework F6 (Verdict 1) / F3 (Review 2): inline code touching a bare URL or
// inside link parens must not leak internal \u0000 placeholder text.
func TestRenderMarkdownDoesNotLeakCodePlaceholderNearURL(t *testing.T) {
	md := "see https://example.com/a`code` here\n\n[a](https://example.com/`p`)\n"
	out := string(RenderMarkdown([]byte(md), "t"))

	if strings.Contains(out, `\u0000`) {
		t.Fatalf("internal code placeholder leaked into output:\n%s", out)
	}
	for _, want := range []string{"<code>code</code>", "<code>p</code>"} {
		if !strings.Contains(out, want) {
			t.Fatalf("code span lost, missing %q in:\n%s", want, out)
		}
	}
}

// Rework F4 (Verdict 1): keep markdown.go and its tests gofmt-clean.
func TestOpenpagesMarkdownGoFmtClean(t *testing.T) {
	for _, file := range []string{"markdown.go", "markdown_bidi_test.go"} {
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		formatted, err := format.Source(src)
		if err != nil {
			t.Fatalf("format %s: %v", file, err)
		}
		if !bytes.Equal(src, formatted) {
			t.Errorf("%s is not gofmt-clean", file)
		}
	}
}
