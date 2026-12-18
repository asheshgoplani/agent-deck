package openpages

import (
	"strings"
	"testing"

	xhtml "golang.org/x/net/html"
)

// Go's parser (x/net/html) and Chromium build different trees for some
// pages. The hidesLoader backstop reads Go's tree, so where the two differ a
// loader that only the browser's tree holds is checked by nobody. Each page
// below hides a loader from the rewrite (raw text the browser ends early) in
// a spot where Go's tree misses it; in chrome-headless-shell, under the
// production header, the loader is a live element in the page.
//
// The check here does not use Go's tree (it is the thing that is wrong):
// the rendered page must not hold the loader as markup at all. It falls
// back to source, where the loader is escaped text.

const pdLink = `<link rel=preconnect href=https://leak.example/`

func assertLoaderNotMarkup(t *testing.T, name, doc string) {
	t.Helper()
	for _, m := range []string{pdLink, `<iframe src=https://leak.example/`, `<meta http-equiv=refresh content='1;url=https://leak.example/`} {
		if strings.Contains(doc, m) {
			t.Errorf("%s: the browser reads a live loader %q in\n%s", name, m, doc)
		}
	}
	// a srcdoc frame reads its (decoded) attribute as a page
	z := xhtml.NewTokenizer(strings.NewReader(doc))
	for {
		tt := z.Next()
		if tt == xhtml.ErrorToken {
			return
		}
		if tt != xhtml.StartTagToken && tt != xhtml.SelfClosingTagToken {
			continue
		}
		tok := z.Token()
		skipRawText(z, tt, tok.Data)
		if v, i := attr(tok, "srcdoc"); i >= 0 && (tok.Data == "iframe" || tok.Data == "frame") {
			assertLoaderNotMarkup(t, name+" (srcdoc)", v)
		}
	}
}

func TestTemplateInForeignContentHidesNoLoader(t *testing.T) {
	// x/net/html ignores every token after a <template> opened while an
	// SVG/MathML element is open; Chromium keeps reading.
	cases := map[string]string{
		"svg desc":          `<svg><desc><template></template></desc></svg><style/><a title="</style>` + pdLink + `t1>">`,
		"svg desc, content": `<svg><desc><template><p>x</p></template></desc></svg><style/><a title="</style>` + pdLink + `t2>">`,
		"math mi":           `<math><mi><template></template></mi></math><style/><a title="</style>` + pdLink + `t3>">`,
		"svg foreignObject": `<svg><foreignObject><template></template></foreignObject></svg><style/><a title="</style>` + pdLink + `t4>">`,
		"svg style":         `<svg><desc><template></template></desc><style><a title="</style><!--"><p>` + pdLink + `t5>-->`,
		"iframe":            `<svg><desc><template></template></desc></svg><style/><a title="</style><iframe src=https://leak.example/t6></iframe>">`,
		"in srcdoc":         `<iframe srcdoc="<svg><desc><template></template></desc></svg><style/><a title='</style>` + pdLink + `t7>'>"></iframe>`,
		"in sandbox srcdoc": `<iframe sandbox srcdoc="<math><mi><template></template></mi></math><noscript><a title='</noscript>` + pdLink + `t8>'>"></iframe>`,
		"title":             `<math><mi><template></template></mi></math><title/><a title="</title>` + pdLink + `t9>">`,
		"upper case":        `<SVG><DESC><TEMPLATE></TEMPLATE></DESC></SVG><STYLE/><a title="</STYLE>` + pdLink + `t10>">`,
		"annotation-xml":    `<math><annotation-xml encoding="text/html"><template></template></annotation-xml></math><style/><a title="</style>` + pdLink + `t11>">`,
		// the stopped parser still reads end tags and comments in foreign
		// content: a page that ends there must not pass for complete
		"ends in a comment":    `<svg><desc><template></template></desc></svg><style/><a title="</style>` + pdLink + `t13>"><svg><desc><!--`,
		"ends in CDATA":        `<svg><desc><template></template><svg><style><a title="</style><!--"><p>` + pdLink + `t14>--></desc><![CDATA[`,
		"ends in svg text":     `<svg><desc><template></template><svg><style><a title="</style><!--"><p>` + pdLink + `t15>--></desc>x`,
		"ends in an attribute": `<svg><desc><template></template></desc></svg><style/><a title="</style>` + pdLink + `t16>"><svg><rect title="`,
		"end tags after":       `</head><svg><desc><template></form></template><body><style/><a title="</style>` + pdLink + `t17>"><col></select>`,
		"after a long page":    strings.Repeat("<p>text</p>", 50) + `<svg><desc><template></template></desc></svg><style/><a title="</style>` + pdLink + `t12>">`,
	}
	for name, page := range cases {
		doc := renderPage(t, page)
		assertLoaderNotMarkup(t, name, doc)
		assertNoLeakAnyScripting(t, name, doc)
	}
}

func TestNULHidesNoLoader(t *testing.T) {
	// x/net/html reads a NUL in the head as text that starts the body;
	// Chromium ignores it. The loader then sits in the browser's head but in
	// Go's body, which the <frameset> replaces.
	cases := map[string]string{
		"style":     "\x00<style/><a title=\"</style>" + pdLink + "n1 t='\">'><frameset>",
		"title":     "\x00<title/><a title=\"</title>" + pdLink + "n2 t='\">'><frameset></frameset>",
		"in srcdoc": "<iframe srcdoc=\"\x00<style/><a title=&quot;</style>" + pdLink + "n4 t='&quot;>'><frameset>\"></iframe>",
		"two NULs":  "\x00 \x00<style/><a title=\"</style>" + pdLink + "n5 t='\">'><frameset>",
	}
	for name, page := range cases {
		doc := renderPage(t, page)
		assertLoaderNotMarkup(t, name, doc)
		assertNoLeakAnyScripting(t, name, doc)
		if strings.Contains(doc, "\x00") {
			t.Errorf("%s: NUL left in the rendered page", name)
		}
	}
}

func TestParserDiffLegitPagesUnchanged(t *testing.T) {
	pages := []string{
		`<!doctype html><template id=row><tr><td>x</td></tr></template><table></table><p>ok`,
		`<svg viewBox="0 0 1 1"><desc>a chart</desc><rect width=1 height=1/></svg><template><p>x</p></template><p>ok`,
		`<math><mi>x</mi></math><p>ok</p><!-- trailing comment -->`,
		`<p>ok</p><script>var s = "</p>";</script>`,
		`<p>ok</p><textarea>unclosed`,
		`<p>ok</p><!-- unclosed comment`,
		`<frameset><frame src=a.html></frameset>`,
	}
	for _, page := range pages {
		doc := renderPage(t, page)
		if strings.Contains(doc, `<pre style="white-space:pre-wrap`) {
			t.Errorf("legit page fell back to source: %q", page)
		}
		if !strings.Contains(doc, strings.TrimPrefix(page, "<!doctype html>")) {
			t.Errorf("legit page changed:\n in: %q\nout: %q", page, doc)
		}
	}
}
