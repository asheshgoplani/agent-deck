package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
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

var (
	indexCSPOnce, connectCSPOnce sync.Once
	indexCSP, connectCSP         string
)

// embeddedPageCSP computes a page's policy once from the embedded file.
func embeddedPageCSP(once *sync.Once, policy *string, name string) string {
	once.Do(func() {
		// A missing page yields the policy with no hashes: still safe.
		page, _ := embeddedStaticFiles.ReadFile(name)
		*policy = pageCSP(page)
	})
	return *policy
}

func indexPageCSP() string {
	return embeddedPageCSP(&indexCSPOnce, &indexCSP, "static/index.html")
}

func connectPageCSP() string {
	return embeddedPageCSP(&connectCSPOnce, &connectCSP, "static/connect.html")
}
