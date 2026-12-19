package openpages

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	xhtml "golang.org/x/net/html"

	"github.com/asheshgoplani/agent-deck/internal/filelinks"
)

// Limits of a rendered page.
const (
	MaxSourceBytes   int64 = 4 << 20  // the page file itself
	MaxAssetBytes    int64 = 8 << 20  // one inlined asset
	MaxDocumentBytes int64 = 12 << 20 // the whole self-contained document
)

// ErrTooLarge is returned when the page file itself is over MaxSourceBytes.
var ErrTooLarge = errors.New("page is larger than the page limit")

// Rendered is one page as a single self-contained HTML document.
type Rendered struct {
	HTML       []byte
	Title      string
	Inlined    int
	Skipped    int
	ModifiedAt time.Time
}

// CheckPage applies the whole phone policy to a page file without reading
// it: under the roots (filelinks), not private, a kind the phone shows, not
// over MaxSourceBytes. It returns the resolved path and the kind.
func CheckPage(roots []string, path string) (string, string, error) {
	f, err := filelinks.Open(roots, path)
	if err != nil {
		return "", "", err
	}
	defer f.Close()
	return checkOpened(roots, f)
}

func checkOpened(roots []string, f *filelinks.File) (string, string, error) {
	if Private(roots, f.Path) {
		return "", "", ErrPrivate
	}
	kind := PageKind(f.Path)
	if kind == "" || kind == KindText && !strings.HasPrefix(f.ContentType, "text/") {
		return "", "", ErrUnsupported
	}
	if f.Size > MaxSourceBytes {
		return "", "", fmt.Errorf("%w (%d bytes, limit %d)", ErrTooLarge, f.Size, MaxSourceBytes)
	}
	return f.Path, kind, nil
}

// RenderLinked is Render with the session's page list: a relative link to a
// file that is on the list becomes "/@page/<page id>", so a viewer opens
// exactly that page (two index.html in different folders stay apart).
func RenderLinked(roots []string, p Page, links map[string]string) (Rendered, error) {
	if p.Kind == KindURL || p.Path == "" {
		return Rendered{Title: p.Title}, nil
	}
	f, err := filelinks.Open(roots, p.Path)
	if err != nil {
		return Rendered{}, err
	}
	defer f.Close()
	real, kind, err := checkOpened(roots, f)
	if err != nil {
		return Rendered{}, err
	}
	info, _ := f.Stat()
	src, err := io.ReadAll(f.Reader())
	if err != nil {
		return Rendered{}, err
	}
	in := &inliner{roots: roots, budget: MaxDocumentBytes - int64(len(src)), links: links}
	r := Rendered{Title: p.Title}
	if info != nil {
		r.ModifiedAt = info.ModTime().UTC()
	}
	switch kind {
	case KindHTML:
		if t := htmlTitle(src); t != "" {
			r.Title = t
		}
		r.HTML = in.page(r.Title, in.inlineHTML(real, src), src)
	case KindMarkdown:
		if t := markdownTitle(src); t != "" {
			r.Title = t
		}
		r.HTML = in.page(r.Title, in.inlineHTML(real, RenderMarkdown(src, r.Title)), src)
	case KindImage:
		t := assetType(real)
		if t == "" || !contentMatches(t, src) {
			return Rendered{}, ErrUnsupported
		}
		r.HTML = []byte(wrapBody(r.Title, `<img alt="`+html.EscapeString(p.Name)+`" src="data:`+t+`;base64,`+base64.StdEncoding.EncodeToString(src)+`" style="max-width:100%;height:auto">`))
	default:
		r.HTML = []byte(wrapBody(r.Title, sourceView(src)))
	}
	r.Inlined, r.Skipped = in.inlined, in.skipped
	return r, nil
}

// TitleOf reads the page's own title (<title>, or the first "# " heading of
// Markdown) under roots; "" when it has none or cannot be read.
func TitleOf(roots []string, path, kind string) string {
	f, err := filelinks.Open(roots, path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if f.Size > MaxSourceBytes {
		return ""
	}
	src, err := io.ReadAll(f.Reader())
	if err != nil {
		return ""
	}
	switch kind {
	case KindHTML:
		return htmlTitle(src)
	case KindMarkdown:
		return markdownTitle(src)
	}
	return ""
}

var reViewport = regexp.MustCompile(`(?i)<meta[^>]+name\s*=\s*["']?viewport`)
var reDoctype = regexp.MustCompile(`(?is)^\s*(<\?xml[^>]*>\s*)?(<!doctype[^>]*>)?`)

// withHead puts the page policy, and a phone viewport when the page has
// none, at the very top of the document, before anything the page wrote:
// a later <meta http-equiv> can only add restrictions, never lift these.
func withHead(doc []byte) []byte {
	head := `<meta http-equiv="Content-Security-Policy" content="` + DocumentCSP(doc) + `">` +
		`<meta http-equiv="x-dns-prefetch-control" content="off">`
	if !reViewport.Match(doc) {
		head += `<meta name="viewport" content="width=device-width, initial-scale=1">`
	}
	loc := reDoctype.FindIndex(doc)
	at := 0
	if loc != nil {
		at = loc[1]
	}
	out := make([]byte, 0, len(doc)+len(head)+1)
	out = append(out, doc[:at]...)
	out = append(out, head...)
	return append(out, doc[at:]...)
}

// page is the rewritten document doc with the page policy on top, or, when a
// browser would still find a navigating meta in it (the tokenizer and the
// browser read the markup differently), the page source as plain text.
func (in *inliner) page(title string, doc, src []byte) []byte {
	if hasNavigatingMeta(doc) {
		in.skipped++
		return []byte(wrapBody(title, sourceView(src)))
	}
	return withHead(doc)
}

func sourceView(src []byte) string {
	return `<pre style="white-space:pre-wrap;font:14px/1.5 ui-monospace,Menlo,monospace;padding:12px">` + html.EscapeString(string(src)) + `</pre>`
}

func wrapBody(title, body string) string {
	return "<!doctype html>\n<html><head><meta http-equiv=\"Content-Security-Policy\" content=\"" + DocumentCSP(nil) + "\"><meta http-equiv=\"x-dns-prefetch-control\" content=\"off\"><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">" +
		"<meta name=\"color-scheme\" content=\"light dark\"><title>" + html.EscapeString(title) + "</title></head><body style=\"margin:0\">" + body + "</body></html>\n"
}

var reMDTitle = regexp.MustCompile(`(?m)^ {0,3}#[ \t]+(.+?)[ \t#]*$`)

func markdownTitle(src []byte) string {
	if m := reMDTitle.FindSubmatch(src); m != nil {
		return strings.TrimSpace(string(m[1]))
	}
	return ""
}

func htmlTitle(src []byte) string {
	z := xhtml.NewTokenizer(bytes.NewReader(src))
	for {
		switch z.Next() {
		case xhtml.ErrorToken:
			return ""
		case xhtml.StartTagToken:
			name, _ := z.TagName()
			if string(name) == "title" {
				if z.Next() == xhtml.TextToken {
					return strings.Join(strings.Fields(string(z.Text())), " ")
				}
				return ""
			}
			if string(name) == "body" {
				return ""
			}
		}
	}
}

type inliner struct {
	links   map[string]string // resolved path -> page id
	roots   []string
	budget  int64
	inlined int
	skipped int
}

// asset returns raw (relative to the folder of from) as a data: URI when it
// passes the phone policy: under the roots, not private, an allowed asset
// type whose bytes match the type, within the size and document budgets.
func (in *inliner) asset(from, raw string) (string, string, bool) {
	target, ok := localRef(from, raw)
	if !ok {
		return "", "", false
	}
	skip := func() (string, string, bool) { in.skipped++; return "", "", false }
	if lexicallyPrivate(from, target) {
		return skip()
	}
	f, err := filelinks.Open(in.roots, target)
	if err != nil {
		return skip()
	}
	defer f.Close()
	t := assetType(f.Path)
	if t == "" || Private(in.roots, f.Path) {
		return skip()
	}
	encoded := (f.Size + 2) / 3 * 4
	if f.Size > MaxAssetBytes || encoded > in.budget {
		return skip()
	}
	data, err := io.ReadAll(f.Reader())
	if err != nil || !contentMatches(t, data) {
		return skip()
	}
	in.budget -= encoded
	in.inlined++
	return f.Path, "data:" + t + ";base64," + base64.StdEncoding.EncodeToString(data), true
}

// lexicallyPrivate reports whether the written reference names a private
// component on its way (".env", "x/.git/y"), before any symlink resolution.
func lexicallyPrivate(from, target string) bool {
	rel, err := filepath.Rel(filepath.Dir(from), target)
	if err != nil {
		return true
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part != ".." && PrivateName(part) {
			return true
		}
	}
	return false
}

// localRef resolves a reference written in the page at from. Only relative
// references to files are local: a scheme, a host, a root path, a bare
// fragment or a data: URI is left alone.
func localRef(from, raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.HasPrefix(raw, "#") || strings.HasPrefix(raw, "//") {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Path == "" || strings.HasPrefix(u.Path, "/") {
		return "", false
	}
	return filepath.Join(filepath.Dir(from), filepath.FromSlash(path.Clean(u.Path))), true
}

// privateLink reports whether a relative link of the page points at a
// private name, lexically or after symlink resolution.
func (in *inliner) privateLink(from, raw string) bool {
	target, ok := localRef(from, raw)
	if !ok {
		return false
	}
	if lexicallyPrivate(from, target) {
		return true
	}
	if real, err := filepath.EvalSymlinks(target); err == nil {
		return Private(in.roots, real)
	}
	return false
}

// linkedPage is the page id of a relative link's target when that file is on
// the session's page list.
func (in *inliner) linkedPage(from, raw string) (string, bool) {
	if len(in.links) == 0 {
		return "", false
	}
	target, ok := localRef(from, raw)
	if !ok {
		return "", false
	}
	if real, err := filepath.EvalSymlinks(target); err == nil {
		target = real
	}
	id, ok := in.links[target]
	return id, ok
}

// inlineCSS replaces url(), @import and image-set() references of a
// stylesheet at from. CSS keywords are ASCII case-insensitive and may be
// written with escapes (u\72l(…) is url(…)): escaped names are spelled out
// first, then matched without regard to case.
func (in *inliner) inlineCSS(from, css string, depth int) string {
	css = unescapeCSSKeywords(css)
	css = cssImport.ReplaceAllStringFunc(css, func(m string) string {
		g := cssImport.FindStringSubmatch(m)
		ref := g[1] + g[2]
		if depth > 3 {
			return `@import url("about:invalid")`
		}
		real, uri, ok := in.asset(from, ref)
		if !ok || !strings.HasPrefix(uri, "data:text/css;") {
			return `@import url("about:invalid")`
		}
		raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(uri, "data:text/css;base64,"))
		inner := in.inlineCSS(real, string(raw), depth+1)
		return `@import url("data:text/css;base64,` + base64.StdEncoding.EncodeToString([]byte(inner)) + `")`
	})
	css = cssURL.ReplaceAllStringFunc(css, func(m string) string {
		g := cssURL.FindStringSubmatch(m)
		ref := g[1] + g[2] + g[3]
		if keep, uri := in.cssRef(from, ref); !keep {
			return `url("` + uri + `")`
		}
		return m
	})
	return in.inlineImageSets(from, css)
}

// cssRef is what a CSS reference becomes: kept as written (a data: URI or a
// fragment), or the inlined data: URI, or about:invalid when it cannot be
// inlined (so nothing is fetched).
func (in *inliner) cssRef(from, ref string) (bool, string) {
	if strings.HasPrefix(strings.TrimSpace(ref), "data:") || strings.HasPrefix(ref, "#") {
		return true, ""
	}
	if _, uri, ok := in.asset(from, ref); ok {
		return false, uri
	}
	return false, "about:invalid"
}

// inlineImageSets rewrites the strings of image-set() and -webkit-image-set(),
// which are URLs like url() (a string inside a nested function, such as
// type("image/avif"), is not).
func (in *inliner) inlineImageSets(from, css string) string {
	var out strings.Builder
	for {
		loc := cssImageSet.FindStringIndex(css)
		if loc == nil {
			out.WriteString(css)
			return out.String()
		}
		out.WriteString(css[:loc[1]])
		css = css[loc[1]:]
		depth, i := 1, 0
		for i < len(css) && depth > 0 {
			switch ch := css[i]; {
			case ch == '\\':
				i += 2
				continue
			case ch == '(':
				depth++
			case ch == ')':
				depth--
			case ch == '"' || ch == '\'':
				end := i + 1
				for end < len(css) && css[end] != ch && css[end] != '\n' {
					if css[end] == '\\' {
						end++
					}
					end++
				}
				end = min(end, len(css))
				next := end // past the closing quote, when there is one
				if end < len(css) && css[end] == ch {
					next++
				}
				if depth == 1 {
					if keep, uri := in.cssRef(from, css[i+1:end]); !keep {
						out.WriteString(css[:i] + `"` + uri + `"`)
						css, i = css[next:], 0
						continue
					}
				}
				i = next - 1
			}
			i++
		}
		i = min(i, len(css))
		out.WriteString(css[:i])
		css = css[i:]
	}
}

// unescapeCSSKeywords spells out an escaped name that is url, image-set,
// -webkit-image-set or import (as in u\72l( or @\69mport). The escape and its
// letter mean the same in every CSS context (ident, string, comment), so
// only the spelling changes.
func unescapeCSSKeywords(css string) string {
	if !strings.Contains(css, `\`) {
		return css
	}
	return cssEscapedName.ReplaceAllStringFunc(css, func(m string) string {
		if !strings.Contains(m, `\`) {
			return m
		}
		var b strings.Builder
		for i := 0; i < len(m); {
			if m[i] != '\\' {
				b.WriteByte(m[i])
				i++
				continue
			}
			i++
			j := i
			var v rune
			for j < len(m) && j-i < 6 && isHex(m[j]) {
				v = v<<4 | hexValue(m[j])
				j++
			}
			if j == i { // \x: the character itself
				b.WriteByte(m[i])
				i++
				continue
			}
			if v == 0 || v > 0x10FFFF || v >= 0xD800 && v <= 0xDFFF {
				v = 0xFFFD
			}
			b.WriteRune(v)
			i = j
			if i < len(m) && m[i] == '\r' && i+1 < len(m) && m[i+1] == '\n' {
				i += 2
			} else if i < len(m) && strings.IndexByte(" \t\n\r\f", m[i]) >= 0 {
				i++
			}
		}
		switch d := strings.ToLower(b.String()); d {
		case "url", "image-set", "-webkit-image-set", "import":
			return d
		}
		return m
	})
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func hexValue(c byte) rune {
	switch {
	case c >= 'a':
		return rune(c-'a') + 10
	case c >= 'A':
		return rune(c-'A') + 10
	}
	return rune(c - '0')
}

var (
	cssURL    = regexp.MustCompile(`(?i)url\(\s*(?:"([^"]*)"|'([^']*)'|([^'")\s]*))\s*\)`)
	cssImport = regexp.MustCompile(`(?i)@import(?:\s|/\*[\s\S]*?\*/)*(?:"([^"]*)"|'([^']*)')`)
	// image-set( or -webkit-image-set(, any case
	cssImageSet = regexp.MustCompile(`(?i)(?:-webkit-)?image-set\(`)
	// a run of name characters and escapes (\hex+whitespace, \char)
	cssEscapedName = regexp.MustCompile(`(?:[A-Za-z0-9_-]|\\(?:[0-9A-Fa-f]{1,6}(?:\r\n|[ \t\n\r\f])?|[^\n\r\f0-9A-Fa-f]))+`)
)

// inlineHTML rewrites the page's relative loads to data: URIs and leaves
// everything else byte for byte. A stylesheet <link> becomes a <style>.
//
// The rewrite reads the page with the tokenizer, which knows nothing of
// SVG/MathML (foreign content), where a browser reads some text the
// tokenizer takes as raw text or a comment as markup. The result is
// therefore checked against the tree a browser builds (hidesLoader): a page
// whose tree would hold a loader the rewrite never saw as a tag is shown as
// its source text instead, never live.
//
// NUL bytes are removed first. x/net/html reads a NUL before the body as
// text that starts the body, while Chromium ignores it and stays in the
// head: the trees differ (an element the browser keeps in the head is, in
// Go's tree, in a body a later <frameset> throws away), and the check above
// would read the wrong one. A browser never shows a NUL (it drops it, or
// shows U+FFFD in its place), so pages read the same without them.
func (in *inliner) inlineHTML(from string, src []byte) []byte {
	if bytes.IndexByte(src, 0) >= 0 {
		src = bytes.ReplaceAll(src, []byte{0}, nil)
	}
	doc := in.rewriteHTML(from, src)
	if hidesLoader(doc) {
		in.skipped++
		return []byte(`<pre style="white-space:pre-wrap;font:14px/1.5 ui-monospace,Menlo,monospace;padding:12px">` +
			html.EscapeString(string(src)) + `</pre>`)
	}
	return doc
}

func (in *inliner) rewriteHTML(from string, src []byte) []byte {
	var out bytes.Buffer
	z := xhtml.NewTokenizer(bytes.NewReader(src))
	raw := "" // the raw-text element the tokenizer is in, if any
	for {
		kind := z.Next()
		if kind == xhtml.ErrorToken {
			return out.Bytes()
		}
		rawBytes := z.Raw()
		switch kind {
		case xhtml.StartTagToken, xhtml.SelfClosingTagToken:
			t := z.Token()
			raw = ""
			if kind == xhtml.StartTagToken && rawTextTags[t.Data] {
				raw = t.Data
			}
			skipRawText(z, kind, t.Data)
			if rewritten, ok := in.rewriteTag(from, t); ok {
				if rewritten == "" {
					// A dropped tag leaves nothing between the text on
					// either side: "<" + "<link rel=x>" + "link …>" would
					// join into a new tag the allowlist never saw. The only
					// such "<" is a bare one ending the text before (a "<"
					// followed by "<" is text; "</<" and "<!<" are bogus
					// comments that end at the dropped tag's ">"), so make
					// it the inert "&lt;" it already reads as.
					if b := out.Bytes(); len(b) > 0 && b[len(b)-1] == '<' {
						out.Truncate(len(b) - 1)
						out.WriteString("&lt;")
					}
				}
				out.WriteString(rewritten)
				continue
			}
		case xhtml.EndTagToken:
			raw = ""
		case xhtml.CommentToken:
			// "<![CDATA[x>" is a bogus comment to the tokenizer (and to a
			// browser in HTML), ending at the first ">"; in SVG/MathML a
			// browser reads a CDATA section up to "]]>". Ending it in "]]>"
			// at that same ">" makes all three agree on where it stops.
			if bytes.HasPrefix(rawBytes, []byte("<![CDATA[")) && !bytes.HasSuffix(rawBytes, []byte("]]>")) {
				out.Write(bytes.TrimSuffix(rawBytes, []byte(">")))
				out.WriteString("]]>")
				continue
			}
		case xhtml.TextToken:
			if raw != "" {
				text := string(rawBytes)
				if raw == "style" {
					text = in.inlineCSS(from, text, 0)
				}
				out.WriteString(escapeLoaders(raw, text))
				continue
			}
		}
		out.Write(rawBytes)
	}
}

// rawTextTags are the elements whose content the tokenizer reads as raw
// text, where a browser may still read markup (scripting off for noscript,
// foreign content for svg/math style and script).
var rawTextTags = map[string]bool{"script": true, "style": true, "noscript": true, "iframe": true, "noembed": true,
	"noframes": true, "xmp": true, "textarea": true, "title": true, "plaintext": true}

// skipRawText keeps the tokenizer reading markup after a self-closing
// raw-text tag (<style/>, <title/>, …). The tokenizer would read raw text,
// ignoring "/>"; a browser honours "/>" in SVG/MathML, the one place it
// means anything, and reads what follows as markup, so the rewrite sees
// those tags. (In HTML a browser ignores "/>" and reads raw text; there the
// rewrite sees more tags than the browser, and hidesLoader catches any
// comment or attribute that would then hide a loader.)
func skipRawText(z *xhtml.Tokenizer, kind xhtml.TokenType, name string) {
	if kind == xhtml.SelfClosingTagToken && rawTextTags[name] {
		z.NextIsNotRawText()
	}
}

// loaderTags are the elements whose mere presence makes the engine load
// (the set escapeLoaders makes plain text inside raw text).
var loaderTags = map[string]bool{"link": true, "iframe": true, "frame": true, "object": true, "embed": true}

// hidesLoader reports whether the tree a browser builds from doc (x/net/html's
// parser, the HTML5 tree builder: foreign content, CDATA, "/>" in SVG)
// holds an HTML loader element that the tokenizer does not see as that same
// tag (name and attributes): one the rewrite never checked. A document the
// parser refuses counts as hiding one.
func hidesLoader(doc []byte) bool {
	sig := func(name string, attrs []xhtml.Attribute) string {
		var b strings.Builder
		b.WriteString(name)
		for _, a := range attrs {
			b.WriteString("\x00" + a.Namespace + ":" + a.Key + "=" + a.Val)
		}
		return b.String()
	}
	seen := map[string]int{}
	z := xhtml.NewTokenizer(bytes.NewReader(doc))
	for {
		tt := z.Next()
		if tt == xhtml.ErrorToken {
			break
		}
		if tt != xhtml.StartTagToken && tt != xhtml.SelfClosingTagToken {
			continue
		}
		t := z.Token()
		skipRawText(z, tt, t.Data) // read exactly as the rewrite did
		if t.Data == "link" {
			// the rewrite keeps a <link> only as an inlined icon; any other
			// was put together from the pieces around a dropped tag
			if href, _ := attr(t, "href"); !strings.HasPrefix(href, "data:image/") {
				return true
			}
		}
		if loaderTags[t.Data] {
			seen[sig(t.Data, t.Attr)]++
		}
	}
	// x/net/html stops building the tree at a <template> opened while an
	// SVG/MathML element is open (in <desc>, <mi>, <foreignObject>, …): from
	// there it drops every start tag and text that is not foreign content,
	// where a browser keeps reading. The tree would then miss whatever
	// follows, so the parse must reach a marker put at the very end, as
	// text: the document's own hash, which the document cannot contain.
	// Before it, "]]>" ends a CDATA section, "-->" a comment and "<p>" leaves
	// SVG/MathML, so in a parser that did not stop the marker is a text node
	// wherever the document ends, and in one that stopped it is never added
	// (text outside foreign content is dropped). A document that ends inside
	// a tag swallows the marker and falls back to source. A frameset page
	// drops all text after its frameset; it cannot have stopped before it
	// (the stopped parser drops <frameset>), so its frameset stands for the
	// marker.
	sum := sha256.Sum256(doc)
	end := fmt.Sprintf("openpages-end-%x", sum)
	marked := append(append(bytes.Clone(doc), "]]>--><p>"...), end...)
	// Scripting on (the page) and off: a sandboxed srcdoc frame (the page
	// sets "sandbox" itself) runs with scripting off, where a browser reads
	// <noscript> content as markup, not raw text.
	for _, scripting := range []bool{true, false} {
		root, err := xhtml.ParseWithOptions(bytes.NewReader(marked), xhtml.ParseOptionEnableScripting(scripting))
		if err != nil {
			return true
		}
		if !treeHolds(root, end) || treeHides(root, maps.Clone(seen), sig) {
			return true
		}
	}
	return readsCDATAAtIntegrationPoint(doc, sum)
}

var cdataOpen = []byte("<![CDATA[")

// readsCDATAAtIntegrationPoint reports whether x/net/html reads a CDATA
// section where Chromium does not. Go reads "<![CDATA[" as CDATA whenever the
// current node is an SVG/MathML element; Chromium not at an HTML or MathML
// text integration point (svg desc, title, foreignObject; math mi, mo, mn,
// ms, mtext, annotation-xml), where it is a bogus comment that ends at the
// first ">" and what follows is markup. There Go's tree holds text where the
// browser's holds elements, so the check above cannot be trusted. The rewrite
// ends each CDATA it reads as a comment at that same ">", but not one inside
// what it reads as raw text (<noscript>, markup in a sandboxed srcdoc frame;
// an SVG <style>).
//
// A copy of doc is parsed with a mark after each "<![CDATA[": the mark is in
// a text node only where Go read a CDATA section (or raw text). Any such
// text node at an integration point, or in an HTML element that is not raw
// text (an element the parser reopened there), counts as one. The mark is
// letters and digits only: it moves no token boundary in either reading.
func readsCDATAAtIntegrationPoint(doc []byte, sum [sha256.Size]byte) bool {
	if !bytes.Contains(doc, cdataOpen) {
		return false
	}
	mark := fmt.Sprintf("openpagescdata%x", sum)
	marked := bytes.ReplaceAll(doc, cdataOpen, append(bytes.Clone(cdataOpen), mark...))
	for _, scripting := range []bool{true, false} {
		root, err := xhtml.ParseWithOptions(bytes.NewReader(marked), xhtml.ParseOptionEnableScripting(scripting))
		if err != nil || cdataTextAtIntegrationPoint(root, mark) {
			return true
		}
	}
	return false
}

func cdataTextAtIntegrationPoint(n *xhtml.Node, mark string) bool {
	if n.Type == xhtml.TextNode && strings.Contains(n.Data, mark) {
		p := n.Parent
		if p == nil || p.Type != xhtml.ElementNode {
			return true
		}
		if p.Namespace == "" {
			return !rawTextTags[p.Data]
		}
		switch p.Data {
		case "desc", "title", "foreignObject", "mi", "mo", "mn", "ms", "mtext", "annotation-xml":
			return true
		}
		return false
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if cdataTextAtIntegrationPoint(c, mark) {
			return true
		}
	}
	return false
}

// treeHolds reports whether a text node of the tree holds s, or the tree
// has an HTML frameset (see hidesLoader).
func treeHolds(root *xhtml.Node, s string) bool {
	found := false
	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		if found {
			return
		}
		if n.Type == xhtml.ElementNode && n.Namespace == "" && n.Data == "frameset" ||
			n.Type == xhtml.TextNode && strings.Contains(n.Data, s) {
			found = true
			return
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return found
}

// treeHides reports whether the tree holds an HTML loader element not in
// seen (the tokenizer's loader tags, by signature; consumed as matched).
func treeHides(root *xhtml.Node, seen map[string]int, sig func(string, []xhtml.Attribute) string) bool {
	hidden := false
	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		if hidden {
			return
		}
		if n.Type == xhtml.ElementNode && n.Namespace == "" && loaderTags[n.Data] {
			k := sig(n.Data, n.Attr)
			if seen[k] == 0 {
				hidden = true
				return
			}
			seen[k]--
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	return hidden
}

var (
	reLoader     = regexp.MustCompile(`(?i)<(\s*(?:link|iframe|frame|object|embed|meta)(?:[\s/>]|$))`)
	reStyleClose = regexp.MustCompile(`(?i)<(/style)`)
)

// escapeLoaders makes every tag that loads inside raw text plain text however
// a parser reads it: \x3c in a script (a JS string keeps its value), \3c in a
// stylesheet, &lt; elsewhere (shown the same where entities are decoded).
func escapeLoaders(raw, text string) string {
	esc := "&lt;"
	switch raw {
	case "script":
		esc = `\x3c`
	case "style":
		esc = `\3c `
	}
	return reLoader.ReplaceAllString(text, strings.ReplaceAll(esc, "$", "$$")+"$1")
}

func attr(t xhtml.Token, key string) (string, int) {
	for i, a := range t.Attr {
		if a.Key == key {
			return a.Val, i
		}
	}
	return "", -1
}

// rewriteTag inlines what a tag loads. Only images (src, srcset, poster,
// icons), stylesheets and CSS url() are inlined; a script, frame, object or
// media src is never filled in (the page CSP blocks loading them anyway).
// A relative link to a private name becomes "#".
func (in *inliner) rewriteTag(from string, t xhtml.Token) (string, bool) {
	changed := false
	switch t.Data {
	case "link":
		// Allowlist (review rework 1, M2): a <link> survives only as an
		// inlined stylesheet (a <style>) or an inlined icon (data:). Every
		// other one is dropped: preconnect, dns-prefetch, prefetch, preload,
		// modulepreload, prerender, next, manifest … make the engine connect
		// with no script and no CSP check.
		rel, _ := attr(t, "rel")
		href, i := attr(t, "href")
		kind := linkKind(rel)
		if i >= 0 && kind == "stylesheet" {
			if real, uri, ok := in.asset(from, href); ok && strings.HasPrefix(uri, "data:text/css;") {
				raw, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(uri, "data:text/css;base64,"))
				css := in.inlineCSS(real, string(raw), 0)
				css = reStyleClose.ReplaceAllString(css, `\3c $1`)
				return "<style>" + escapeLoaders("style", css) + "</style>", true
			}
		}
		if i >= 0 && kind == "icon" {
			if _, uri, ok := in.asset(from, href); ok && strings.HasPrefix(uri, "data:image/") {
				t.Attr[i].Val = uri
				return t.String(), true
			}
		}
		return "", true
	case "meta":
		// <meta http-equiv=refresh> navigates with no script and no CSP
		// check (CSP has no navigation directive); Link, set-cookie and
		// unknown ones are no better. Only the harmless ones are kept.
		for _, a := range t.Attr {
			if a.Key == "http-equiv" && !safeHTTPEquiv(a.Val) {
				return "", true
			}
		}
		return "", false
	case "a", "area":
		href, i := attr(t, "href")
		if i < 0 {
			return "", false
		}
		if in.privateLink(from, href) {
			t.Attr[i].Val = "#"
			return t.String(), true
		}
		if id, ok := in.linkedPage(from, href); ok {
			t.Attr[i].Val = "/@page/" + id
			return t.String(), true
		}
		return "", false
	case "iframe", "frame", "object", "embed":
		// A javascript: source runs in the frame's own realm, where no
		// guard may reach (a frame in a closed shadow root): never kept.
		for i, a := range t.Attr {
			if (a.Key == "src" || a.Key == "data") && isJavascriptURL(a.Val) {
				t.Attr[i].Val = "about:blank"
				changed = true
			}
			// a srcdoc document is parsed like a page (its links would
			// connect even with scripts off): the same rewrite, nested too
			if a.Key == "srcdoc" && (t.Data == "iframe" || t.Data == "frame") {
				if v := string(in.inlineHTML(from, []byte(a.Val))); v != a.Val {
					t.Attr[i].Val = v
					changed = true
				}
			}
		}
		if changed {
			return t.String(), true
		}
		return "", false
	case "script", "audio", "source", "track":
		return "", false
	}
	for i, a := range t.Attr {
		switch a.Key {
		case "src", "poster":
			if _, uri, ok := in.asset(from, a.Val); ok && strings.HasPrefix(uri, "data:image/") {
				t.Attr[i].Val = uri
				changed = true
			}
		case "srcset":
			parts := strings.Split(a.Val, ",")
			for k, candidate := range parts {
				fields := strings.Fields(candidate)
				if len(fields) == 0 {
					continue
				}
				if _, uri, ok := in.asset(from, fields[0]); ok && strings.HasPrefix(uri, "data:image/") {
					fields[0] = uri
					parts[k] = strings.Join(fields, " ")
					changed = true
				}
			}
			t.Attr[i].Val = strings.Join(parts, ", ")
		case "style":
			if css := in.inlineCSS(from, a.Val, 0); css != a.Val {
				t.Attr[i].Val = css
				changed = true
			}
		}
	}
	if !changed {
		return "", false
	}
	return t.String(), true
}

// safeHTTPEquiv reports whether a <meta http-equiv> value is one a page may
// keep: it only sets the encoding, the style set or the language, or adds a
// restriction. Anything else (refresh, Link, set-cookie, unknown) is dropped,
// whatever its case or surrounding whitespace.
func safeHTTPEquiv(v string) bool {
	switch strings.ToLower(strings.Trim(v, " \t\n\f\r")) {
	case "content-type", "content-security-policy", "x-dns-prefetch-control", "default-style", "content-language", "x-ua-compatible":
		return true
	}
	return false
}

// hasNavigatingMeta parses doc as a browser does, with scripting on (the page)
// and off (a sandboxed srcdoc frame, or a reader with scripting off), and
// reports whether it holds a meta with an http-equiv outside safeHTTPEquiv,
// in the document or in any iframe srcdoc, however deep. It catches what the
// tokenizer-based rewrite cannot see: markup a browser reads where the
// tokenizer reads raw text (<svg><title/>, a </noscript> inside an
// attribute). A parse error, or srcdoc nested deeper than maxSrcdocDepth,
// counts as a hit.
func hasNavigatingMeta(doc []byte) bool { return navigatingMeta(doc, 0) }

const maxSrcdocDepth = 8

// reMetaOrSrcdoc: a document with neither word holds no meta element and no
// frame document (tag and attribute names are never entity-encoded).
var reMetaOrSrcdoc = regexp.MustCompile(`(?i)meta|srcdoc`)

func navigatingMeta(doc []byte, depth int) bool {
	if !reMetaOrSrcdoc.Match(doc) {
		return false
	}
	if depth > maxSrcdocDepth {
		return true
	}
	srcdocs := map[string]bool{} // each frame document once, whichever parse found it
	for _, scripting := range []bool{true, false} {
		root, err := xhtml.ParseWithOptions(bytes.NewReader(doc), xhtml.ParseOptionEnableScripting(scripting))
		if err != nil || navigatingMetaIn(root, srcdocs) {
			return true
		}
	}
	for v := range srcdocs {
		if navigatingMeta([]byte(v), depth+1) {
			return true
		}
	}
	return false
}

func navigatingMetaIn(n *xhtml.Node, srcdocs map[string]bool) bool {
	if n.Type == xhtml.ElementNode {
		for _, a := range n.Attr {
			if a.Namespace != "" {
				continue
			}
			if n.Data == "meta" && a.Key == "http-equiv" && !safeHTTPEquiv(a.Val) {
				return true
			}
			if a.Key == "srcdoc" && n.Namespace == "" && (n.Data == "iframe" || n.Data == "frame") {
				srcdocs[a.Val] = true
			}
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if navigatingMetaIn(c, srcdocs) {
			return true
		}
	}
	return false
}

// linkKind is "stylesheet" or "icon" when every rel token is one of those
// kinds, else "" (the link is dropped).
func linkKind(rel string) string {
	kind := ""
	for _, tok := range strings.Fields(strings.ToLower(rel)) {
		k := ""
		switch tok {
		case "stylesheet":
			k = "stylesheet"
		case "icon", "shortcut", "apple-touch-icon", "apple-touch-icon-precomposed", "mask-icon":
			k = "icon"
		default:
			return ""
		}
		if kind != "" && kind != k {
			return ""
		}
		kind = k
	}
	return kind
}

// isJavascriptURL reports whether v is a javascript: URL the way a browser
// reads it (leading/trailing C0 controls and spaces stripped, tabs and
// newlines removed anywhere, scheme case-insensitive).
func isJavascriptURL(v string) bool {
	v = strings.TrimFunc(v, func(r rune) bool { return r <= ' ' })
	v = strings.NewReplacer("\t", "", "\n", "", "\r", "").Replace(v)
	return len(v) >= 11 && strings.EqualFold(v[:11], "javascript:")
}

// DocumentCSP is PageCSP for one document: script-src allows exactly the
// inline scripts the document holds, by SHA-256 hash ('none' when it has
// none), never 'unsafe-inline' (review rework 1, M1). A javascript: URL, an
// inline event handler or a script injected later is refused by the engine,
// in every frame that inherits the policy.
func DocumentCSP(doc []byte) string {
	var hashes []string
	seen := map[string]bool{}
	z := xhtml.NewTokenizer(bytes.NewReader(doc))
	for {
		tt := z.Next()
		if tt == xhtml.ErrorToken {
			break
		}
		if tt != xhtml.StartTagToken {
			continue
		}
		t := z.Token()
		if t.Data != "script" {
			continue
		}
		if _, i := attr(t, "src"); i >= 0 {
			continue
		}
		if typ, _ := attr(t, "type"); strings.EqualFold(strings.TrimSpace(typ), "speculationrules") {
			continue // not code, but it could make the engine prefetch: never allowed
		}
		if z.Next() != xhtml.TextToken {
			continue
		}
		text := strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(string(z.Raw()))
		sum := sha256.Sum256([]byte(text))
		h := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
		if !seen[h] {
			seen[h] = true
			hashes = append(hashes, h)
		}
	}
	src := "'none'"
	if len(hashes) > 0 {
		src = strings.Join(hashes, " ")
	}
	return strings.Replace(PageCSP, "script-src 'unsafe-inline'", "script-src "+src, 1)
}
