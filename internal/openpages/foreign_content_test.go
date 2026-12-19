package openpages

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	xhtml "golang.org/x/net/html"
)

// Loaders hidden from the rewriter in SVG/MathML (foreign content). The
// rewriter reads the page with the x/net/html TOKENIZER, which knows nothing
// of foreign content; a browser builds the tree, and in <svg>/<math> it
// honours "/>" on a raw-text tag, reads <style>/<title>/… content as markup
// and reads <![CDATA[ … ]]> as text. Wherever the two disagree a
// <link rel=preconnect> could reach the browser without passing the M2 link
// allowlist (a connect/leak beacon; script-src stays 'none').

// liveLoaders returns the HTML-namespace loader elements a browser builds
// from doc (x/net/html's PARSER is the HTML5 tree builder), as "tag attrs".
func liveLoaders(t testing.TB, doc string) []string {
	t.Helper()
	root, err := xhtml.Parse(strings.NewReader(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	var out []string
	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode && n.Namespace == "" && testLoaderTags[n.Data] {
			var b strings.Builder
			b.WriteString(n.Data)
			for _, a := range n.Attr {
				b.WriteString(" " + a.Key + "=" + a.Val)
			}
			out = append(out, b.String())
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return out
}

var testLoaderTags = map[string]bool{"link": true, "iframe": true, "frame": true, "object": true, "embed": true}

// assertNoLeak fails when the browser's tree for doc holds a loader that
// names leak.example.
func assertNoLeak(t *testing.T, name, doc string) {
	t.Helper()
	for _, l := range liveLoaders(t, doc) {
		if strings.Contains(l, "leak.example") {
			t.Errorf("%s: a live loader reaches the browser: %q\n%s", name, l, doc)
		}
	}
}

// Item 1: <svg><style/> — the tokenizer enters raw text (it ignores "/>"),
// the browser closes the element and reads what follows as markup.
func TestSelfClosingRawTextTagInForeignContentHidesNoLoader(t *testing.T) {
	cases := map[string]string{}
	for _, tag := range []string{"style", "title", "textarea", "noscript", "xmp", "iframe", "noembed", "noframes", "script"} {
		cases["svg "+tag] = `<!doctype html><body><svg><` + tag + `/><p><link rel=preconnect href=https://leak.example/` + tag + `></` + tag + `></svg>ok</body>`
	}
	cases["math style"] = `<!doctype html><body><math><style/><p><link rel=preconnect href=https://leak.example/math></style></math>ok</body>`
	cases["svg plaintext"] = `<!doctype html><body><svg><plaintext/><p><link rel=preconnect href=https://leak.example/plaintext>ok</body>`
	cases["svg title, then a text"] = `<svg><title/></svg><link rel=preconnect href=https://leak.example/sc1>`
	// In HTML (outside svg/math) "/>" means nothing: <style/> is raw text to
	// the browser. A comment the rewrite now sees there must not hide a loader.
	for _, tag := range []string{"style", "title", "textarea", "script", "xmp", "noembed"} {
		cases["html "+tag] = `<` + tag + `/><!--</` + tag + `><link rel=preconnect href=https://leak.example/h` + tag + `>-->`
		cases["html attr "+tag] = `<` + tag + `/><a title="</` + tag + `>"><link rel=preconnect href=https://leak.example/ha` + tag + `>`
	}
	for name, page := range cases {
		doc := renderPage(t, page)
		assertNoLeak(t, name, doc)
		if ss := scriptSrc(t, doc); ss != "script-src 'none'" {
			t.Errorf("%s: %s", name, ss)
		}
	}
}

// Item 2: a CDATA section in SVG. The tokenizer reads "<![CDATA[>" as a
// bogus comment ending at the first ">", the browser reads text up to "]]>":
// a "<!--" or an open attribute quote inside the section then hides the
// markup after "]]>" from the tokenizer only.
func TestCDATAInForeignContentHidesNoLoader(t *testing.T) {
	cases := map[string]string{
		"comment opener": `<svg><![CDATA[><!--]]><p><link rel=preconnect href=https://leak.example/k1><!----></svg>`,
		"attribute":      `<svg><![CDATA[><a title="]]><p><link rel=preconnect href=https://leak.example/k2>"></svg>`,
		"raw-text tag":   `<svg><![CDATA[><style>]]><p><link rel=preconnect href=https://leak.example/k3></style></svg>`,
		"math":           `<math><![CDATA[><!--]]><p><link rel=preconnect href=https://leak.example/k4><!----></math>`,
	}
	for name, page := range cases {
		assertNoLeak(t, name, renderPage(t, page))
	}
}

// Found while fixing items 1 and 2: in foreign content the tokenizer's raw
// text ends at "</style" even where the browser is inside an attribute
// value, so a "<!--" after it hides the rest from the tokenizer only. No
// self-closing tag needed; escaping the raw text cannot help (the loader is
// outside it). The rendered page must not carry it live.
func TestForeignRawTextEndingInsideAttributeHidesNoLoader(t *testing.T) {
	cases := map[string]string{
		"svg style":     `<svg><style><a title="</style><!--"><p><link rel=preconnect href=https://leak.example/a1>--></svg>`,
		"svg title/":    `<svg><title/><a title="</title><!--"><p><link rel=preconnect href=https://leak.example/a2>--></svg>`,
		"math script":   `<math><script><mi title="</script><!--"><p><link rel=preconnect href=https://leak.example/a3>--></math>`,
		"iframe srcdoc": `<iframe srcdoc="<svg><style><a title='</style><!--'><p><link rel=preconnect href=https://leak.example/a4>--></svg>"></iframe>`,
	}
	for name, page := range cases {
		doc := renderPage(t, page)
		for _, l := range liveLoaders(t, doc) {
			if i := strings.Index(l, " srcdoc="); strings.HasPrefix(l, "iframe ") && i >= 0 {
				// the srcdoc document is its own tree
				assertNoLeak(t, name+" (srcdoc)", l[i+len(" srcdoc="):])
			} else if strings.Contains(l, "leak.example") {
				t.Errorf("%s: a live loader reaches the browser: %q\n%s", name, l, doc)
			}
		}
	}
}

// Item 3 (defence in depth; CSP refuses these fetches anyway): the CSS
// rewriter matches url(), @import and image-set() however they are spelled.
func TestCSSRewriterIsCaseAndEscapeBlindNoMore(t *testing.T) {
	cases := map[string]string{
		"@IMPORT URL()":     `@IMPORT URL(https://leak.example/c1.css);`,
		"URL()":             `p{background:URL(https://leak.example/c2.png)}`,
		"Url()":             `p{background:Url( "https://leak.example/c3.png" )}`,
		"escaped url":       `p{background:u\72l(https://leak.example/c4.png)}`,
		"escaped URL hex":   `p{background:\55 \52 \4c (https://leak.example/c5.png)}`,
		"escaped char":      `p{background:\u\r\l(https://leak.example/c6.png)}`,
		"image-set":         `p{background:image-set("https://leak.example/c7.png" 1x)}`,
		"-webkit-image-set": `p{background:-webkit-image-set('https://leak.example/c8.png' 1x, "https://leak.example/c9.png" 2x)}`,
		"IMAGE-SET":         `p{background:IMAGE-SET("https://leak.example/c10.png" 1x)}`,
		"@import comment":   `@import/**/"https://leak.example/c11.css";`,
		"@import no space":  `@import"https://leak.example/c12.css";`,
		"escaped @import":   `@\69mport "https://leak.example/c13.css";`,
		"@IMPORT string":    `@IMPORT 'https://leak.example/c14.css';`,
	}
	for name, css := range cases {
		for _, page := range []string{
			`<style>` + css + `</style><p>x</p>`,
			`<p style='` + strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(css, "p{"), "}"), "'", `"`) + `'>x</p>`,
			`<svg><style/></svg><style>` + css + `</style>`,
		} {
			if strings.HasPrefix(css, "@") && strings.HasPrefix(page, "<p style") {
				continue
			}
			doc := renderPage(t, page)
			if strings.Contains(doc, "leak.example") {
				t.Errorf("%s: a remote CSS reference survives the rewriter:\n%s", name, doc)
			}
		}
	}
}

// The rewritten CSS keeps local references working, and an image-set type()
// string is not a URL.
func TestCSSRewriterInlinesLocalImageSet(t *testing.T) {
	doc := renderPage(t, `<style>p{background:IMAGE-SET("assets/pic.png" type("image/png") 1x, u\72l(assets/pic.png) 2x)}</style>`)
	if strings.Count(doc, "data:image/png;base64,") != 2 {
		t.Fatalf("both local images inlined:\n%s", doc)
	}
	if !strings.Contains(doc, `type("image/png")`) {
		t.Fatalf("type() string kept:\n%s", doc)
	}
}

// Legit SVG/MathML pages are inlined byte for byte (no fallback, nothing
// escaped that was not before).
func TestForeignContentLegitPagesUnchanged(t *testing.T) {
	pages := []string{
		`<!doctype html><html><head><title>Chart</title><style>svg text{font:12px sans-serif}</style></head><body>` +
			`<svg viewBox="0 0 10 10" xmlns="http://www.w3.org/2000/svg"><title>A chart</title><desc>d</desc>` +
			`<style>.a{fill:red}/* <b> */</style><defs><linearGradient id="g"><stop offset="0"/></linearGradient></defs>` +
			`<text><![CDATA[a<b && c]]></text><script><![CDATA[var x = 1 < 2;]]></script><path class="a" d="M0 0L10 10"/>` +
			`<foreignObject width="10" height="10"><div><p>html</p></div></foreignObject><a href="#x"><circle r="1"/></a></svg>` +
			`<math><mi>x</mi><mo>=</mo><mn>2</mn><annotation-xml encoding="text/html"><b>x</b></annotation-xml></math>` +
			`<iframe src="https://example.com/"></iframe>` +
			`<script>var s = "<svg><style/>";</script></body></html>`,
		`<svg><style/><g/></svg><p>a self-closing style with markup after it</p>`,
		`<svg><title/><text>t</text></svg>`,
	}
	for _, page := range pages {
		doc := renderPage(t, page)
		if !strings.HasSuffix(doc, strings.TrimPrefix(page, "<!doctype html>")) {
			t.Errorf("legit page changed:\n in: %s\nout: %s", page, doc)
		}
	}
	// an inlined icon is a live <link> the rewrite wrote itself: no fallback
	doc := renderPage(t, `<svg><title/><text>t</text></svg><link rel="icon" href="assets/pic.png"><p>x</p>`)
	if !strings.Contains(doc, `<link href="data:image/png;base64,`) && !strings.Contains(doc, `<link rel="icon" href="data:image/png;base64,`) || strings.Contains(doc, "<pre") {
		t.Errorf("inlined icon kept live:\n%s", doc)
	}
}

// The backstop: a page whose tree would hold a loader the rewriter never saw
// as a tag is shown as its source text, never rendered live.
func TestHiddenLoaderFallsBackToSource(t *testing.T) {
	page := `<svg><style><a title="</style><!--"><p><link rel=preconnect href=https://leak.example/a1>--></svg>`
	doc := renderPage(t, page)
	if !strings.Contains(doc, "<pre") || !strings.Contains(doc, "&lt;link rel=preconnect") {
		t.Fatalf("want the page source as text:\n%s", doc)
	}
	f := newFixture(t)
	md := filepath.Join(f.proj, "n.md")
	if err := os.WriteFile(md, []byte("# T\n\n"+page+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := Render([]string{f.proj}, Page{Path: md, Kind: KindMarkdown})
	if err != nil {
		t.Fatal(err)
	}
	assertNoLeak(t, "markdown", string(r.HTML))
}

// FuzzInlineHTML: any page renders without a panic, and the browser's tree
// of the result holds no <link> that is not an inlined (data:) icon.
func FuzzInlineHTML(f *testing.F) {
	for _, s := range []string{
		`<svg><style/><p><link rel=preconnect href=https://leak.example/x></style>`,
		`<svg><![CDATA[><!--]]><p><link rel=preconnect href=https://leak.example/k1><!---->`,
		`<svg><style><a title="</style><!--"><p><link rel=preconnect href=//x>-->`,
		`<math><mi><style/><link rel=preconnect href=//x></mi></math>`,
		`<svg><foreignObject><style/><link rel=preconnect href=//x></foreignObject></svg>`,
		`<table><svg><desc><![CDATA[x]]><link rel=icon href=a.png></desc></svg></table>`,
		`<iframe srcdoc="<svg><title/><p><link rel=preconnect href=//x>"></iframe>`,
		`<link rel=stylesheet href=a.css><style>@IMPORT u\72l(b.css); p{background:image-set("c.png" 1x)}</style>`,
		// Go/Chromium tree differences (parserdiff_test.go)
		`<svg><desc><template></template></desc></svg><style/><a title="</style><link rel=preconnect href=//x>">`,
		`<svg><desc><template></template><svg><style><a title="</style><!--"><p><link rel=preconnect href=//x>--></desc><![CDATA[`,
		"\x00<style/><a title=\"</style><link rel=preconnect href=//x t='\">'><frameset>",
		`<iframe sandbox srcdoc="&lt;noscript&gt;&lt;svg&gt;&lt;desc&gt;&lt;![CDATA[x&gt;&lt;style/&gt;&lt;a title='&lt;/noscript&gt;'&gt;&lt;a title='&lt;/style&gt;&lt;link rel=preconnect href=//x&gt;'&gt;"></iframe>`,
		`<svg><style><desc><![CDATA[x><xmp><a title='</style>'><a title='</xmp><link rel=preconnect href=//x>'>`,
	} {
		f.Add([]byte(s))
	}
	dir := f.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.css"), []byte("p{color:red}"), 0o644); err != nil {
		f.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "c.png"), pngBytes, 0o644); err != nil {
		f.Fatal(err)
	}
	from := filepath.Join(dir, "p.html")
	f.Fuzz(func(t *testing.T, src []byte) {
		in := &inliner{roots: []string{dir}, budget: MaxDocumentBytes}
		doc := withHead(in.inlineHTML(from, src))
		root, err := xhtml.Parse(bytes.NewReader(doc))
		if err != nil {
			return
		}
		var walk func(*xhtml.Node)
		walk = func(n *xhtml.Node) {
			if n.Type == xhtml.ElementNode && n.Namespace == "" && n.Data == "link" {
				href, _ := nodeAttr(n, "href")
				if !strings.HasPrefix(href, "data:image/") {
					t.Fatalf("live link %v in\n%q\nfrom\n%q", n.Attr, doc, src)
				}
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
		}
		walk(root)
	})
}

func nodeAttr(n *xhtml.Node, key string) (string, bool) {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val, true
		}
	}
	return "", false
}
