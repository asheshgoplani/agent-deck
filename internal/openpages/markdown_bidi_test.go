package openpages

import (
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
