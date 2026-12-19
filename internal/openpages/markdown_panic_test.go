package openpages

import (
	"regexp"
	"strings"
	"testing"
)

var reAnyTag = regexp.MustCompile(`(?i)<\s*/?\s*([a-z][a-z0-9]*)`)

// Tags RenderMarkdown itself emits; anything else in the output is raw input.
var emittedTags = map[string]bool{
	"!doctype": true, "html": true, "head": true, "meta": true, "title": true, "style": true,
	"body": true, "main": true, "p": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"ul": true, "ol": true, "li": true, "input": true, "blockquote": true, "pre": true, "code": true,
	"a": true, "img": true, "em": true, "strong": true, "del": true, "hr": true, "br": true,
	"div": true, "table": true, "thead": true, "tbody": true, "tr": true, "th": true, "td": true, "span": true,
}

func assertSafeMarkdownOutput(t *testing.T, src string, out []byte) {
	t.Helper()
	body := string(out)
	if i := strings.Index(body, "<body>"); i >= 0 {
		body = body[i:]
	}
	for _, m := range reAnyTag.FindAllStringSubmatch(body, -1) {
		if !emittedTags[strings.ToLower(m[1])] {
			t.Fatalf("raw tag <%s> in output for %q", m[1], src)
		}
	}
	for _, m := range regexp.MustCompile(`(?i)href="([^"]*)"`).FindAllStringSubmatch(body, -1) {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(m[1])), "javascript:") {
			t.Fatalf("javascript: link in output for %q", src)
		}
	}
}

func TestRenderMarkdownEmptyListItemsDoNotPanic(t *testing.T) {
	for _, src := range []string{
		"- ", "-", "* \n", "- \n- a", "1. ", "1.\n", "- [ ] ", "- [x] \n", "- \n\n", "- \n\n- \n", "> - ", "- \n  - ",
		"- a\n- \n- b", "1. a\n2. \n", "- \n\n  x", "-\t",
	} {
		out := RenderMarkdown([]byte(src), "t")
		assertSafeMarkdownOutput(t, src, out)
	}
}

func FuzzRenderMarkdown(f *testing.F) {
	for _, s := range []string{
		"- ", "1. ", "- [ ] ", "> - ", "- a\n\n  b", "|a|b|\n|-|-|\n|1", "<script>alert(1)</script>",
		"[x](javascript:alert(1))", "- <b>x</b>", "```\n- \n```", "> > \n> - ", "|a|\n|-|\n|\\|",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, src string) {
		assertSafeMarkdownOutput(t, src, RenderMarkdown([]byte(src), "t"))
	})
}
