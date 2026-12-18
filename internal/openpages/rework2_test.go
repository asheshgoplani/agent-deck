package openpages

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	xhtml "golang.org/x/net/html"
)

// PR 3672 review rework: two ways a live <link> still reached the page.
//
//  1. A dropped tag wrote nothing, so the text on either side joined into a
//     new tag: "<" + "<link rel=x>" (dropped) + "link rel=preconnect …>".
//  2. <noscript> in a sandboxed srcdoc frame: scripting is off there, so a
//     browser reads noscript content as markup, while the tokenizer (and a
//     scripting-on parse) reads raw text that ends inside an attribute.

// liveLoadersIn lists the HTML loader elements of doc's tree built with
// scripting on or off, recursing into srcdoc documents (scripting off in a
// sandboxed frame without allow-scripts, as a browser does).
func liveLoadersIn(t testing.TB, doc string, scripting bool) []string {
	t.Helper()
	root, err := xhtml.ParseWithOptions(strings.NewReader(doc), xhtml.ParseOptionEnableScripting(scripting))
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
				if a.Key != "srcdoc" {
					b.WriteString(" " + a.Key + "=" + a.Val)
				}
			}
			out = append(out, b.String())
			if src, ok := nodeAttr(n, "srcdoc"); ok {
				sandbox, sandboxed := nodeAttr(n, "sandbox")
				inner := scripting && !(sandboxed && !strings.Contains(sandbox, "allow-scripts"))
				out = append(out, liveLoadersIn(t, src, inner)...)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return out
}

func assertNoLeakAnyScripting(t *testing.T, name, doc string) {
	t.Helper()
	for _, scripting := range []bool{true, false} {
		for _, l := range liveLoadersIn(t, doc, scripting) {
			if strings.Contains(l, "leak.example") {
				t.Errorf("%s (scripting %v): a live loader reaches the browser: %q\n%s", name, scripting, l, doc)
			}
		}
	}
}

// Item 1: the rewrite itself must not build a tag out of the text around a
// dropped one; the output, not only the fallback, carries no live link.
func TestDroppedTagDoesNotJoinTextIntoNewTag(t *testing.T) {
	cases := map[string]string{
		"fable PoC":       `<<link rel=x>link rel=preconnect href=https://leak.example/reasm>`,
		"in a paragraph":  `<p><<link rel=x>link rel=preconnect href=https://leak.example/p></p>`,
		"two drops":       `<<link rel=x><link rel=y>link rel=preconnect href=https://leak.example/two>`,
		"upper case":      `<<LINK REL=x>LINK rel=preconnect href=https://leak.example/up>`,
		"comment opener":  `<<link rel=x>!-- <a title="--><link rel=preconnect href=https://leak.example/cm>">`,
		"in svg":          `<svg><desc><<link rel=x>link rel=preconnect href=https://leak.example/svg></desc></svg>`,
		"self-closing":    `<<link rel=x/>link rel=preconnect href=https://leak.example/sc>`,
		"after text <":    `a <<link rel=x>link rel=preconnect href=https://leak.example/t>`,
		"iframe in drop":  `<<link rel=x>iframe src=https://leak.example/if>`,
		"in srcdoc":       `<iframe srcdoc="&lt;&lt;link rel=x&gt;link rel=preconnect href=https://leak.example/sd&gt;"></iframe>`,
		"sandbox srcdoc":  `<iframe sandbox srcdoc="&lt;&lt;link rel=x&gt;link rel=preconnect href=https://leak.example/ssd&gt;"></iframe>`,
		"before an icon":  `<<link rel=x><link rel=icon href=a.png>`,
		"bogus </ before": `</<link rel=x>link rel=preconnect href=https://leak.example/bc>`,
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.png"), pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	for name, page := range cases {
		in := &inliner{roots: []string{dir}, budget: MaxDocumentBytes}
		out := string(in.rewriteHTML(filepath.Join(dir, "p.html"), []byte(page)))
		assertNoLeakAnyScripting(t, name+" (rewrite)", out)
		if bad := refusedTags(out); len(bad) > 0 {
			t.Errorf("%s: re-tokenising the rewrite gives tags the allowlist refuses: %v\n%s", name, bad, out)
		}
		if in.skipped != 0 {
			t.Errorf("%s: fell back to source; the rewrite itself must be inert\n%s", name, out)
		}
		assertNoLeakAnyScripting(t, name, renderPage(t, page))
	}
	// what was text stays text: the "<" still reads as "<"
	in := &inliner{roots: []string{dir}, budget: MaxDocumentBytes}
	if got := string(in.rewriteHTML(filepath.Join(dir, "p.html"), []byte(`a <<link rel=x>b`))); got != `a &lt;b` {
		t.Errorf("got %q, want %q", got, `a &lt;b`)
	}
}

// Item 2: <noscript> inside a sandboxed srcdoc frame (both reviewers'
// PoCs), and the same at top level for an engine with scripting off.
func TestNoscriptWithScriptingOffHidesNoLoader(t *testing.T) {
	cases := map[string]string{
		"claude sandboxed srcdoc": `<iframe sandbox srcdoc='<noscript><a title="</noscript><!--"><link rel=preconnect href=https://leak.example/ns>--></noscript>'></iframe>`,
		"fable sandboxed srcdoc":  `<iframe sandbox srcdoc="<noscript><a title='</noscript><!--'><link rel=preconnect href=https://leak.example/ns2>--></noscript>"></iframe>`,
		"top level":               `<noscript><a title="</noscript><!--"><link rel=preconnect href=https://leak.example/ns3>--></noscript>`,
		"iframe in noscript":      `<noscript><a title="</noscript><!--"><iframe src=https://leak.example/ns4></iframe>--></noscript>`,
		"nested srcdoc":           `<iframe srcdoc="<iframe sandbox srcdoc='&lt;noscript&gt;&lt;a title=&quot;&lt;/noscript&gt;&lt;!--&quot;&gt;&lt;link rel=preconnect href=https://leak.example/ns5&gt;--&gt;&lt;/noscript&gt;'></iframe>"></iframe>`,
	}
	for name, page := range cases {
		doc := renderPage(t, page)
		assertNoLeakAnyScripting(t, name, doc)
		if ss := scriptSrc(t, doc); ss != "script-src 'none'" {
			t.Errorf("%s: %s", name, ss)
		}
	}
}

// Legit noscript keeps rendering: a loader inside it is already text, so the
// scripting-off parse sees no element there and does not fall back.
func TestNoscriptLegitPagesUnchanged(t *testing.T) {
	for _, page := range []string{
		`<noscript><iframe src="https://www.googletagmanager.com/ns.html?id=GTM-X" height="0" width="0"></iframe></noscript><p>ok</p>`,
		`<noscript><img src="x.png" alt=""><p>enable JS</p></noscript><p>ok</p>`,
		`<iframe sandbox srcdoc="<noscript><p>hi</p></noscript>"></iframe><p>ok</p>`,
		`<p>a &lt; b and a < b</p>`,
	} {
		if doc := renderPage(t, page); strings.Contains(doc, "<pre style=") {
			t.Errorf("legit page fell back to source:\n%s", doc)
		}
	}
}

// refusedTags re-tokenises a rewritten document the way the rewrite reads
// one and returns every tag the allowlist would refuse: a <link> other than
// an inlined icon. Recurses into an iframe/frame srcdoc.
func refusedTags(doc string) []string {
	var bad []string
	z := xhtml.NewTokenizer(strings.NewReader(doc))
	for {
		tt := z.Next()
		if tt == xhtml.ErrorToken {
			return bad
		}
		if tt != xhtml.StartTagToken && tt != xhtml.SelfClosingTagToken {
			continue
		}
		tok := z.Token()
		skipRawText(z, tt, tok.Data)
		if tok.Data == "link" {
			if href, _ := attr(tok, "href"); !strings.HasPrefix(href, "data:image/") {
				bad = append(bad, tok.String())
			}
		}
		if src, i := attr(tok, "srcdoc"); i >= 0 && (tok.Data == "iframe" || tok.Data == "frame") {
			bad = append(bad, refusedTags(src)...)
		}
	}
}

// Invariant: re-tokenising the rewrite's own output yields no tag the
// allowlist would refuse, and the browser's tree (scripting on or off, in
// srcdoc too) holds no link but an inlined icon. Checked on the rewrite,
// before the hidesLoader fallback, so the fallback cannot mask a regression
// of the rewrite itself, and again on the final page.
func FuzzRewriteRetokenisesClean(f *testing.F) {
	for _, s := range []string{
		`<<link rel=x>link rel=preconnect href=https://leak.example/reasm>`,
		`<<link rel=x>!-- <a title="--><link rel=preconnect href=//x>">`,
		`</<link rel=x>link href=//x>`,
		`<<link rel=icon href=c.png>link href=//x>`,
		`<<link rel=stylesheet href=a.css>link href=//x>`,
		`<iframe sandbox srcdoc='<noscript><a title="</noscript><!--"><link rel=preconnect href=//x>--></noscript>'></iframe>`,
		`<svg><style/><<link rel=x>link href=//x></style>`,
		`<p>a < b <<a href=x>c</a></p>`,
		`<A srCdoC='<link >'>`,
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
		out := in.rewriteHTML(from, src)
		if bad := refusedTags(string(out)); len(bad) > 0 {
			t.Fatalf("refused tags %v after rewrite\n%q\nfrom\n%q", bad, out, src)
		}
		in = &inliner{roots: []string{dir}, budget: MaxDocumentBytes}
		doc := withHead(in.inlineHTML(from, src))
		if bad := refusedTags(string(doc)); len(bad) > 0 {
			t.Fatalf("refused tags %v in page\n%q\nfrom\n%q", bad, doc, src)
		}
		for _, scripting := range []bool{true, false} {
			root, err := xhtml.ParseWithOptions(bytes.NewReader(doc), xhtml.ParseOptionEnableScripting(scripting))
			if err != nil {
				return
			}
			checkTree(t, root, scripting, doc, src, 0)
		}
	})
}

func checkTree(t *testing.T, n *xhtml.Node, scripting bool, doc, src []byte, depth int) {
	if n.Type == xhtml.ElementNode && n.Namespace == "" {
		if n.Data == "link" {
			if href, _ := nodeAttr(n, "href"); !strings.HasPrefix(href, "data:image/") {
				t.Fatalf("live link %v (scripting %v) in\n%q\nfrom\n%q", n.Attr, scripting, doc, src)
			}
		}
		if sd, ok := nodeAttr(n, "srcdoc"); ok && (n.Data == "iframe" || n.Data == "frame") && depth < 4 {
			for _, s := range []bool{true, false} {
				if root, err := xhtml.ParseWithOptions(strings.NewReader(sd), xhtml.ParseOptionEnableScripting(s)); err == nil {
					checkTree(t, root, s, doc, src, depth+1)
				}
			}
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		checkTree(t, c, scripting, doc, src, depth)
	}
}
