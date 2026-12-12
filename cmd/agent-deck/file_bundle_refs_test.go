package main

import "testing"

func TestPageReferences(t *testing.T) {
	html := `<link href="a.css"><script src="./js/x.js?v=2#frag"></script><img src="/abs.png"><img src="data:image/png;base64,AA">` +
		`<a href="mailto:x@y">m</a><a href="//cdn.example.com/y.js">c</a><video poster="p.jpg"><source src="v.mp4"></video>` +
		`<div style="background:url(bg.png)"></div><img src="sp%20ace.png">`
	got := pageReferences("sub/page.html", []byte(html))
	want := []string{"sub/a.css", "sub/js/x.js", "sub/p.jpg", "sub/v.mp4", "sub/bg.png", "sub/sp ace.png"}
	for _, w := range want {
		if !bundleRefsContain(got, w) {
			t.Errorf("references miss %s: %v", w, got)
		}
	}
	for _, bad := range []string{"abs.png", "/abs.png", "y.js"} {
		if bundleRefsContain(got, bad) {
			t.Errorf("references include %s: %v", bad, got)
		}
	}
	if refs := pageReferences("page.html", []byte(`<img src="../outside.png">`)); len(refs) != 0 {
		t.Errorf("reference escaping the folder kept: %v", refs)
	}
}

func bundleRefsContain(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// PR 2987 follow-up: CSS reference scan must match url() and @import
// case-insensitively and ignore references inside /* ... */ comments.
func TestCSSReferencesCaseInsensitiveAndIgnoresComments(t *testing.T) {
	css := `/* background: url("commented.png"); @import 'commented.css'; */
body { background: URL("Upper.png"); }
@IMPORT 'Sub.css';`
	got := cssReferences("styles/app.css", css)
	for _, want := range []string{"styles/Upper.png", "styles/Sub.css"} {
		if !bundleRefsContain(got, want) {
			t.Errorf("cssReferences misses %s: %v", want, got)
		}
	}
	for _, bad := range []string{"styles/commented.png", "styles/commented.css"} {
		if bundleRefsContain(got, bad) {
			t.Errorf("cssReferences included commented ref %s: %v", bad, got)
		}
	}
}

// PR 2987 follow-up: pageReferences must resolve relative HTML attributes
// against the first relative in-folder <base href>, ignoring subsequent bases
// and out-of-folder/absolute bases.
func TestPageReferencesHonorsRelativeBaseHref(t *testing.T) {
	html := `<head><base href="assets/"><base href="ignored/"></head><img src="logo.png"><link rel="stylesheet" href="app.css">`
	got := pageReferences("index.html", []byte(html))
	for _, want := range []string{"assets/logo.png", "assets/app.css"} {
		if !bundleRefsContain(got, want) {
			t.Errorf("pageReferences misses %s with <base href>: %v", want, got)
		}
	}
	// External or escaping <base href> must be ignored.
	extHTML := `<head><base href="https://example.com/x/"></head><img src="local.png">`
	gotExt := pageReferences("sub/page.html", []byte(extHTML))
	if !bundleRefsContain(gotExt, "sub/local.png") {
		t.Errorf("external <base href> broke local resolution: %v", gotExt)
	}
}
