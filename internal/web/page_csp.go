package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// pageCSP builds the Content-Security-Policy for an HTML page the deck
// serves. Scripts may come only from the deck itself plus the page's own
// inline scripts, allowed by hash. The hashes are computed from the embedded
// page, so editing an inline script can never leave a stale hash behind.
//
// Styles, fonts, images and connections are left unrestricted (no
// default-src): the UI loads Google Fonts and xterm injects styles at run
// time.
func pageCSP(page []byte) string {
	sources := []string{"'self'"}
	for _, script := range inlineScripts(page) {
		sum := sha256.Sum256([]byte(script))
		sources = append(sources, "'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"'")
	}
	return strings.Join([]string{
		"script-src " + strings.Join(sources, " "),
		"object-src 'none'",
		"base-uri 'none'",
		"form-action 'self'",
		frameAncestorsNone,
	}, "; ")
}

// inlineScripts returns the text of every <script> element without a src
// attribute (classic scripts and import maps alike), exactly as the browser
// hashes it.
func inlineScripts(page []byte) []string {
	var out []string
	z := html.NewTokenizer(bytes.NewReader(page))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return out
		case html.StartTagToken:
			tok := z.Token()
			if tok.DataAtom != atom.Script {
				continue
			}
			external := false
			for _, a := range tok.Attr {
				if a.Key == "src" {
					external = true
				}
			}
			var text strings.Builder
			for z.Next() == html.TextToken {
				text.Write(z.Raw())
			}
			if !external {
				// Browsers normalise newlines before hashing.
				s := strings.ReplaceAll(text.String(), "\r\n", "\n")
				out = append(out, strings.ReplaceAll(s, "\r", "\n"))
			}
		}
	}
}

// embeddedPageCSPs caches each embedded page's policy, keyed by its path in
// embeddedStaticFiles. Pages never change while the process runs.
var embeddedPageCSPs sync.Map

// embeddedPageCSP computes a page's policy once from the embedded file. A
// missing page yields the policy with no hashes: no inline script may run.
func embeddedPageCSP(name string) string {
	if policy, ok := embeddedPageCSPs.Load(name); ok {
		return policy.(string)
	}
	page, _ := embeddedStaticFiles.ReadFile(name)
	policy, _ := embeddedPageCSPs.LoadOrStore(name, pageCSP(page))
	return policy.(string)
}

func indexPageCSP() string {
	return embeddedPageCSP("static/index.html")
}

func connectPageCSP() string {
	return embeddedPageCSP("static/connect.html")
}

// staticPageCSP protects HTML the static file server sends. The pages it can
// return (static/index.html via /static/, static/connect.html, directory
// listings) must get the same script policy as their own routes, or the
// policy could be bypassed by requesting the file directly. The policy is
// fixed before the file server runs, from the embedded page the path
// resolves to, and applied to any text/html response.
func staticPageCSP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(&htmlCSPWriter{ResponseWriter: w, policy: staticPathCSP(r.URL.Path)}, r)
	})
}

// staticPathCSP is the policy for an HTML response to a static path (the
// path is relative to static/, as http.StripPrefix leaves it).
func staticPathCSP(urlPath string) string {
	name := strings.TrimPrefix(path.Clean("/"+urlPath), "/")
	if name == "" || name == "." || strings.HasSuffix(urlPath, "/") {
		name = path.Join(name, "index.html")
	}
	if strings.HasSuffix(name, ".html") {
		if _, err := fs.Stat(embeddedStaticFiles, "static/"+name); err == nil {
			return embeddedPageCSP("static/" + name)
		}
	}
	return pageCSP(nil)
}

// htmlCSPWriter sets policy as the Content-Security-Policy of a text/html
// response just before its header is written.
type htmlCSPWriter struct {
	http.ResponseWriter
	policy      string
	wroteHeader bool
}

func (w *htmlCSPWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.wroteHeader = true
		h := w.Header()
		if strings.HasPrefix(strings.ToLower(h.Get("Content-Type")), "text/html") {
			h.Set("Content-Security-Policy", w.policy)
		}
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *htmlCSPWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", http.DetectContentType(b))
		}
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

func (w *htmlCSPWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
