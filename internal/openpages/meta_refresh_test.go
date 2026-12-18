package openpages

import (
	"html"
	"path/filepath"
	"strings"
	"testing"
	"time"

	xhtml "golang.org/x/net/html"
)

// <meta http-equiv=refresh> navigates the page with no script and no CSP
// check: under the production header (sandbox allow-scripts; the page CSP)
// Chromium follows it and the GET reaches the target. A rendered page must
// hold no meta whose http-equiv a browser could act on beyond the few
// harmless ones, however the tokenizer and the browser disagree.

const metaHit = "http://127.0.0.1:9/hit"

// liveNavMetas parses doc the way a browser does, with scripting on (the
// page itself) and off (a sandboxed srcdoc frame, or a reader with scripting
// off), and descends into every iframe srcdoc. It returns the http-equiv
// values of the meta elements outside the allowlist.
func liveNavMetas(t *testing.T, doc string) []string {
	t.Helper()
	var found []string
	for _, scripting := range []bool{true, false} {
		root, err := xhtml.ParseWithOptions(strings.NewReader(doc), xhtml.ParseOptionEnableScripting(scripting))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		var walk func(n *xhtml.Node)
		walk = func(n *xhtml.Node) {
			if n.Type == xhtml.ElementNode {
				for _, a := range n.Attr {
					if a.Namespace == "" && a.Key == "http-equiv" && n.Data == "meta" && !testSafeHTTPEquiv(a.Val) {
						found = append(found, a.Val)
					}
					if a.Namespace == "" && a.Key == "srcdoc" && (n.Data == "iframe" || n.Data == "frame") {
						found = append(found, liveNavMetas(t, a.Val)...)
					}
				}
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				walk(c)
			}
		}
		walk(root)
	}
	return found
}

// testSafeHTTPEquiv is the test's own copy of the allowlist, so the test does not
// pass by calling the code under test.
func testSafeHTTPEquiv(v string) bool {
	switch strings.ToLower(strings.Trim(v, " \t\n\f\r")) {
	case "content-type", "content-security-policy", "x-dns-prefetch-control", "default-style", "content-language", "x-ua-compatible":
		return true
	}
	return false
}

func renderBody(t *testing.T, name, body string) (string, Rendered) {
	t.Helper()
	root := t.TempDir()
	p := filepath.Join(root, name)
	writeFile(t, p, body)
	r, err := Render([]string{root}, Page{Path: p, Kind: KindOf(p)})
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	return string(r.HTML), r
}

func TestMetaRefreshNeverReachesThePage(t *testing.T) {
	m := `content="0;url=` + metaHit + `"`
	cases := map[string]string{
		"plain":        `<meta http-equiv=refresh ` + m + `>`,
		"Refresh":      `<META HTTP-EQUIV="Refresh" CONTENT="0; URL='` + metaHit + `'">`,
		"REFRESH-sq":   `<meta http-equiv='REFRESH' ` + m + `>`,
		"spaces":       `<meta http-equiv="  refresh " ` + m + `>`,
		"tab-nl":       "<meta http-equiv=\"\trefresh\n\" " + m + ">",
		"entity":       `<meta http-equiv="&#82;efresh" ` + m + `>`,
		"self-closing": `<meta http-equiv=refresh ` + m + `/>`,
		"content-1st":  `<meta ` + m + ` http-equiv=refresh>`,
		"in-body":      `<p>x</p><meta http-equiv=refresh ` + m + `>`,
		"set-cookie":   `<meta http-equiv=set-cookie content="a=b">`,
		"link":         `<meta http-equiv=Link content="<` + metaHit + `>; rel=preload; as=style">`,
		"svg":          `<svg><meta http-equiv=refresh ` + m + `></svg>`,
		"math":         `<math><meta http-equiv=refresh ` + m + `></math>`,
		"svg-style":    `<svg><style><meta http-equiv=refresh ` + m + `></style></svg>`,
		"math-style":   `<math><style><meta http-equiv=refresh ` + m + `></style></math>`,
		"svg-title/":   `<svg><title/><meta http-equiv=refresh ` + m + `></svg>`,
		"template":     `<template><meta http-equiv=refresh ` + m + `></template>`,
		"noscript":     `<noscript><meta http-equiv=refresh ` + m + `></noscript>`,
		"head-noscr":   `<noscript><meta http-equiv=refresh ` + m + `></noscript></head><body>`,
		"title":        `<title><meta http-equiv=refresh ` + m + `></title>`,
		"srcdoc":       `<iframe srcdoc="<meta http-equiv=refresh content='0;url=` + metaHit + `'>"></iframe>`,
		"srcdoc-svg":   `<iframe srcdoc="<svg><meta http-equiv=Refresh content='0;url=` + metaHit + `'></svg>"></iframe>`,
		"srcdoc-ns":    `<iframe sandbox srcdoc="<noscript><meta http-equiv=refresh content='0;url=` + metaHit + `'></noscript>"></iframe>`,
		"srcdoc-nsat":  `<iframe sandbox srcdoc='<noscript><a title="</noscript><!--"><meta http-equiv=refresh content="0;url=` + metaHit + `">--></noscript>'></iframe>`,
		"srcdoc-svgt":  `<iframe srcdoc="<svg><title/><meta http-equiv=refresh content='0;url=` + metaHit + `'></svg>"></iframe>`,
		"srcdoc-hide":  `<svg><title/><p><iframe srcdoc="&lt;meta http-equiv=refresh content=0>"></iframe></svg>`,
		"srcdoc-deep":  `<iframe srcdoc="<iframe srcdoc=&quot;<meta http-equiv=refresh content='0;url=` + metaHit + `'>&quot;></iframe>"></iframe>`,
	}
	for name, body := range cases {
		doc, _ := renderBody(t, "p.html", "<!doctype html><html><head><title>t</title></head><body>"+body+"</body></html>")
		if live := liveNavMetas(t, doc); len(live) > 0 {
			t.Errorf("%s: live meta http-equiv %q in the rendered page:\n%s", name, live, doc)
		}
	}
}

// A page whose meta a browser would read but the rewrite could not see is
// never live: it is either shown as its source, or the meta is removed with
// the foreign content that hid it (#3672 strips loaders inside SVG/MathML).
func TestHiddenMetaRefreshFallsBackToSource(t *testing.T) {
	src := `<!doctype html><p>hi</p><svg><title/><meta http-equiv=refresh content="0;url=` + metaHit + `"></svg>`
	doc, r := renderBody(t, "p.html", src)
	if live := liveNavMetas(t, doc); len(live) > 0 {
		t.Fatalf("live meta %q:\n%s", live, doc)
	}
	asSource := strings.Contains(doc, "&lt;meta http-equiv=refresh") && r.Skipped > 0
	removed := !strings.Contains(strings.ToLower(doc), "refresh") && !strings.Contains(doc, metaHit)
	if !asSource && !removed {
		t.Errorf("hidden meta refresh: want the escaped source (Skipped>0) or the meta removed, got skipped=%d:\n%s", r.Skipped, doc)
	}
}

// Deeply nested frame documents are checked without blowing up (each level
// is parsed twice); past the depth limit the page is shown as source.
func TestDeepSrcdocNestingIsBounded(t *testing.T) {
	inner := `<p>x</p>`
	for i := 0; i < 40; i++ {
		inner = `<iframe srcdoc="` + html.EscapeString(inner) + `"></iframe>`
	}
	done := make(chan string, 1)
	go func() { doc, _ := renderBody(t, "p.html", "<!doctype html>"+inner); done <- doc }()
	select {
	case doc := <-done:
		if strings.Contains(doc, "<iframe srcdoc") {
			t.Errorf("40 nested srcdoc documents rendered live; want the source view")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("render of nested srcdoc documents did not finish")
	}
}

func TestHarmlessMetasAreKept(t *testing.T) {
	keep := []string{
		`<meta charset="utf-8">`,
		`<meta http-equiv="Content-Type" content="text/html; charset=utf-8">`,
		`<meta http-equiv="content-security-policy" content="img-src data:">`,
		`<meta http-equiv="X-UA-Compatible" content="IE=edge">`,
		`<meta name="viewport" content="width=device-width">`,
		`<meta name="description" content="refresh the page">`,
		`<meta property="og:title" content="x">`,
	}
	src := "<!doctype html><html><head>" + strings.Join(keep, "") + "<title>t</title></head><body><p>x</p></body></html>"
	doc, r := renderBody(t, "p.html", src)
	for _, k := range keep {
		if !strings.Contains(doc, k) {
			t.Errorf("lost %s:\n%s", k, doc)
		}
	}
	if r.Skipped != 0 {
		t.Errorf("skipped=%d on a page with only harmless metas", r.Skipped)
	}
	// Text that only mentions a meta stays readable.
	doc, _ = renderBody(t, "q.html", `<!doctype html><textarea><meta http-equiv=refresh></textarea><script>var s = "<meta http-equiv=refresh>";</script>`)
	if !strings.Contains(doc, "<textarea>&lt;meta http-equiv=refresh></textarea>") || !strings.Contains(doc, `var s = "\x3cmeta http-equiv=refresh>";`) {
		t.Errorf("raw text not escaped in place:\n%s", doc)
	}
}

func FuzzNoNavigatingMeta(f *testing.F) {
	for _, s := range []string{
		`<meta http-equiv=refresh content="0;url=` + metaHit + `">`,
		`<svg><title/><meta http-equiv=refresh content=0></svg>`,
		`<svg><style><meta http-equiv=refresh></style></svg>`,
		`<iframe sandbox srcdoc='<noscript><a title="</noscript><!--"><meta http-equiv=refresh>--></noscript>'></iframe>`,
		`<noscript><meta http-equiv=Refresh content=0></noscript>`,
		`<math><mi><style/><meta http-equiv=refresh></math>`,
		`<template><meta http-equiv=link></template>`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, body string) {
		root := t.TempDir()
		p := filepath.Join(root, "p.html")
		writeFile(t, p, body)
		r, err := Render([]string{root}, Page{Path: p, Kind: KindOf(p)})
		if err != nil {
			return
		}
		if live := liveNavMetas(t, string(r.HTML)); len(live) > 0 {
			t.Fatalf("live meta http-equiv %q for %q:\n%s", live, body, r.HTML)
		}
	})
}
