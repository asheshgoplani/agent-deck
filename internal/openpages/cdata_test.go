package openpages

import (
	"html"
	"strings"
	"testing"

	xhtml "golang.org/x/net/html"
)

// x/net/html reads "<![CDATA[" as a CDATA section whenever the current node
// is an SVG/MathML element, the HTML integration points (svg desc, title,
// foreignObject; math mi, mo, mn, ms, mtext, annotation-xml) included.
// Chromium does not at an integration point: there "<![CDATA[x>" is a bogus
// comment that ends at the first ">", and what follows is markup. Go's tree
// then holds text (to the next "]]>", or the end) where the browser's holds
// elements, and the hidesLoader backstop is blind to them.
//
// The rewrite already ends each CDATA it reads as a comment at that same
// ">". It cannot when it never reads the CDATA as markup: inside <noscript>,
// raw text to the tokenizer but markup in a sandboxed srcdoc frame (scripting
// off), or inside an SVG <style>. Each page below then holds a loader that,
// in chrome-headless-shell under the production header, is a live element.

const cdLeak = "https://leak.example/"

var cdIntegrationPoints = map[string]string{
	"desc":           `<svg><desc>`,
	"mi":             `<math><mi>`,
	"foreignObject":  `<svg><foreignObject>`,
	"annotation-xml": `<math><annotation-xml encoding="text/html">`,
	"svg title":      `<svg><title>`,
	"mtext":          `<math><mtext>`,
}

var cdLoaders = map[string]string{
	"link":   `<link rel=preconnect href=` + cdLeak + `%s>`,
	"iframe": `<iframe src=` + cdLeak + `%s></iframe>`,
	"meta":   `<meta http-equiv=refresh content="0;url=` + cdLeak + `%s">`,
}

// cdLoaderMarkup lists the loaders of cdLoaders, by their opening bytes, as
// they read once decoded from a srcdoc attribute.
var cdLoaderMarkup = []string{`<link rel=preconnect href=` + cdLeak, `<iframe src=` + cdLeak, `<meta http-equiv=refresh content="0;url=` + cdLeak}

// assertNoLoaderMarkup fails when doc, or a srcdoc document in it (decoded,
// however deep), holds one of the loaders as markup. It does not ask Go's
// tree, which is what reads these pages wrong.
func assertNoLoaderMarkup(t *testing.T, name, doc string) {
	t.Helper()
	for _, m := range cdLoaderMarkup {
		if strings.Contains(doc, m) {
			t.Errorf("%s: a browser can read the live loader %q in\n%s", name, m, doc)
		}
	}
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
		if v, i := attr(tok, "srcdoc"); i >= 0 && (tok.Data == "iframe" || tok.Data == "frame") {
			assertNoLoaderMarkup(t, name+" (srcdoc)", v)
		}
	}
}

func cdPage(ip, loader, id string) string {
	inner := `<noscript>` + ip + `<![CDATA[x><style/><a title='</noscript>'><a title='</style>` +
		strings.Replace(cdLoaders[loader], "%s", id, 1) + `'>`
	return `<iframe sandbox srcdoc="` + html.EscapeString(inner) + `"></iframe>`
}

// The review's family: 6 integration points x 3 loaders, each in a sandboxed
// srcdoc frame (scripting off, so <noscript> holds markup).
func TestCDATAAtIntegrationPointHidesNoLoader(t *testing.T) {
	for ipName, ip := range cdIntegrationPoints {
		for loader := range cdLoaders {
			name := ipName + "/" + loader
			doc := renderPage(t, cdPage(ip, loader, "cd-"+loader))
			assertNoLoaderMarkup(t, name, doc)
			assertNoLeakAnyScripting(t, name, doc)
		}
	}
}

// Siblings: other ways to put a CDATA at an integration point where the
// rewrite reads raw text, and the same page at the top level.
func TestCDATAAtIntegrationPointSiblings(t *testing.T) {
	cases := map[string]string{
		// an SVG <style> is markup in a browser, raw text to the tokenizer
		"svg style": `<svg><style><desc><![CDATA[x><xmp><a title='</style>'><a title='</xmp>` +
			`<link rel=preconnect href=` + cdLeak + `s1>'>`,
		"svg script": `<svg><script><desc><![CDATA[x><xmp><a title='</script>'><a title='</xmp>` +
			`<link rel=preconnect href=` + cdLeak + `s2>'>`,
		"math style mi": `<math><style><mi><![CDATA[x><xmp><a title='</style>'><a title='</xmp>` +
			`<link rel=preconnect href=` + cdLeak + `s3>'>`,
		"in srcdoc, svg style": `<iframe srcdoc="` + html.EscapeString(`<svg><style><desc><![CDATA[x><xmp><a title='</style>'><a title='</xmp>`+
			`<link rel=preconnect href=`+cdLeak+`s4>'>`) + `"></iframe>`,
		"noscript after text": `<iframe sandbox srcdoc="` + html.EscapeString(`<p>hi</p><noscript><svg><desc><![CDATA[x><style/><a title='</noscript>'><a title='</style>`+
			`<link rel=preconnect href=`+cdLeak+`s5>'>`) + `"></iframe>`,
		"mo":                   `<iframe sandbox srcdoc="` + html.EscapeString(`<noscript><math><mo><![CDATA[x><style/><a title='</noscript>'><a title='</style><link rel=preconnect href=`+cdLeak+`s6>'>`) + `"></iframe>`,
		"annotation-xml xhtml": `<iframe sandbox srcdoc="` + html.EscapeString(`<noscript><math><annotation-xml encoding="application/xhtml+xml"><![CDATA[x><style/><a title='</noscript>'><a title='</style><link rel=preconnect href=`+cdLeak+`s7>'>`) + `"></iframe>`,
		"nested srcdoc":        `<iframe srcdoc="` + html.EscapeString(cdPage(`<svg><desc>`, "link", "s8")) + `"></iframe>`,
		"top, noscript":        `<noscript><svg><desc><![CDATA[x><style/><a title='</noscript>'><a title='</style><link rel=preconnect href=` + cdLeak + `s9>'>`,
		"cdata closed":         `<iframe sandbox srcdoc="` + html.EscapeString(`<noscript><svg><desc><![CDATA[x><style/><a title='</noscript>'><a title='</style><link rel=preconnect href=`+cdLeak+`s10>'>]]>`) + `"></iframe>`,
	}
	for name, page := range cases {
		doc := renderPage(t, page)
		assertNoLoaderMarkup(t, name, doc)
		assertNoLeakAnyScripting(t, name, doc)
	}
}

// CDATA where both parsers read a CDATA section (inside SVG/MathML, away from
// an integration point), and where both read text (HTML raw text), is kept.
func TestCDATALegitPagesUnchanged(t *testing.T) {
	pages := []string{
		`<svg viewBox="0 0 1 1"><style><![CDATA[ rect { fill: red } a > b { x: y } ]]></style><rect width=1 height=1/></svg><p>ok`,
		`<svg><text><![CDATA[a < b && c]]></text></svg><p>ok`,
		`<math><mrow><![CDATA[x]]></mrow></math><p>ok`,
		`<p>ok</p><script>//<![CDATA[
var a = 1 > 0;
//]]></script>`,
		`<style>/*<![CDATA[*/ p { color: red } /*]]>*/</style><p>ok`,
		`<textarea><![CDATA[ shown as text ]]></textarea><p>ok`,
	}
	for _, page := range pages {
		doc := renderPage(t, page)
		if strings.Contains(doc, `<pre style="white-space:pre-wrap`) {
			t.Errorf("legit page fell back to source: %q", page)
		}
		if !strings.Contains(doc, page) {
			t.Errorf("legit page changed:\n in: %q\nout: %q", page, doc)
		}
	}
}
