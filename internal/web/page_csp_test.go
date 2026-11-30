package web

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// inlineScriptRe finds every <script> element in a served page. The test
// parses with a regexp on purpose: it must not share the server's parser.
var inlineScriptRe = regexp.MustCompile(`(?is)<script\b([^>]*)>(.*?)</script\s*>`)

// cspDirectives splits a policy into directive name -> source list.
func cspDirectives(policy string) map[string][]string {
	out := map[string][]string{}
	for _, part := range strings.Split(policy, ";") {
		fields := strings.Fields(part)
		if len(fields) == 0 {
			continue
		}
		out[strings.ToLower(fields[0])] = fields[1:]
	}
	return out
}

func hasSource(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// assertPageCSP checks the hardened policy on an HTML page: scripts only
// from the deck itself plus the exact inline scripts the page carries, no
// plugins, no <base> rewriting, forms only to the deck, and no framing.
// Google Fonts must stay loadable.
func assertPageCSP(t *testing.T, path string) string {
	t.Helper()
	return assertPageCSPWith(t, Config{ListenAddr: "127.0.0.1:0"}, path)
}

func assertPageCSPWith(t *testing.T, cfg Config, path string) string {
	t.Helper()
	srv := NewServer(cfg)
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, newLocalRequest(http.MethodGet, path, nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET %s: status %d", path, rr.Code)
	}

	policies := rr.Header().Values("Content-Security-Policy")
	if len(policies) != 1 {
		t.Fatalf("GET %s: want exactly one CSP header, got %q", path, policies)
	}
	d := cspDirectives(policies[0])

	scriptSrc, ok := d["script-src"]
	if !ok {
		t.Fatalf("GET %s: CSP %q has no script-src", path, policies[0])
	}
	if !hasSource(scriptSrc, "'self'") {
		t.Errorf("GET %s: script-src %q lacks 'self'", path, scriptSrc)
	}
	for _, bad := range []string{"'unsafe-inline'", "'unsafe-eval'", "*", "data:", "http:", "https:"} {
		if hasSource(scriptSrc, bad) {
			t.Errorf("GET %s: script-src %q must not allow %s", path, scriptSrc, bad)
		}
	}
	for name, want := range map[string]string{
		"object-src":      "'none'",
		"base-uri":        "'none'",
		"form-action":     "'self'",
		"frame-ancestors": "'none'",
	} {
		if got := d[name]; len(got) != 1 || got[0] != want {
			t.Errorf("GET %s: %s = %q, want [%s]", path, name, got, want)
		}
	}
	if _, ok := d["default-src"]; ok {
		t.Errorf("GET %s: default-src would restrict fonts, styles and connections: %q", path, policies[0])
	}
	if styles, ok := d["style-src"]; ok && !hasSource(styles, "https://fonts.googleapis.com") {
		t.Errorf("GET %s: style-src %q blocks Google Fonts", path, styles)
	}
	if fonts, ok := d["font-src"]; ok && !hasSource(fonts, "https://fonts.gstatic.com") {
		t.Errorf("GET %s: font-src %q blocks Google Fonts", path, fonts)
	}

	// Every inline script in the served body must be allowed by its hash.
	inline := 0
	for _, m := range inlineScriptRe.FindAllStringSubmatch(rr.Body.String(), -1) {
		if regexp.MustCompile(`(?i)\bsrc\s*=`).MatchString(m[1]) {
			continue
		}
		inline++
		sum := sha256.Sum256([]byte(m[2]))
		want := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
		if !hasSource(scriptSrc, want) {
			t.Errorf("GET %s: inline script %d (%.40q) not allowed: want %s in script-src %q", path, inline, strings.TrimSpace(m[2]), want, scriptSrc)
		}
	}
	t.Logf("GET %s: %d inline script(s); CSP %s", path, inline, policies[0])
	return policies[0]
}

func TestPageCSP_IndexRestrictsScripts(t *testing.T) {
	for _, path := range []string{"/", "/s/some-session", "/g/some-group"} {
		assertPageCSP(t, path)
	}
}

func TestPageCSP_IndexAllowsItsInlineScripts(t *testing.T) {
	// The index page has an inline theme script and an import map; both
	// must be listed or the app cannot boot.
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0"})
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, newLocalRequest(http.MethodGet, "/", nil))
	scriptSrc := cspDirectives(rr.Header().Get("Content-Security-Policy"))["script-src"]
	hashes := 0
	for _, s := range scriptSrc {
		if strings.HasPrefix(s, "'sha256-") {
			hashes++
		}
	}
	if hashes < 2 {
		t.Fatalf("index script-src %q: want hashes for the theme script and the import map, got %d", scriptSrc, hashes)
	}
}

func TestPageCSP_ConnectRestrictsScripts(t *testing.T) {
	assertPageCSP(t, "/connect")
}

// swCacheVersionRe pulls the cache name out of the served service worker.
var swCacheVersionRe = regexp.MustCompile(`const CACHE_VERSION = "([^"]*)"`)

func servedServiceWorkerCacheVersion(t *testing.T) string {
	t.Helper()
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0"})
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, newLocalRequest(http.MethodGet, "/sw.js", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /sw.js: status %d", rr.Code)
	}
	m := swCacheVersionRe.FindStringSubmatch(rr.Body.String())
	if m == nil {
		t.Fatalf("GET /sw.js: no CACHE_VERSION constant in body")
	}
	return m[1]
}

func withBuildVersion(t *testing.T, version string) {
	t.Helper()
	buildInfo.RLock()
	prevVersion, prevDate := buildInfo.version, buildInfo.date
	buildInfo.RUnlock()
	t.Cleanup(func() { SetBuildInfo(prevVersion, prevDate) })
	SetBuildInfo(version, prevDate)
}

// The served service worker must change whenever the build changes, so a
// browser installs the new worker and drops the old shell cache instead of
// serving old app code from it.
func TestServiceWorker_CacheVersionTracksBuildVersion(t *testing.T) {
	withBuildVersion(t, "9.8.7")
	first := servedServiceWorkerCacheVersion(t)
	if strings.Contains(first, "{{") {
		t.Fatalf("CACHE_VERSION placeholder not substituted: %q", first)
	}
	if !strings.Contains(first, "9.8.7") {
		t.Fatalf("CACHE_VERSION %q does not carry the build version 9.8.7", first)
	}
	if !regexp.MustCompile(`[0-9a-f]{12}`).MatchString(first) {
		t.Fatalf("CACHE_VERSION %q carries no static-tree hash", first)
	}

	SetBuildInfo("9.8.8", "")
	second := servedServiceWorkerCacheVersion(t)
	if first == second {
		t.Fatalf("CACHE_VERSION did not change with the build version: %q", first)
	}
}

// The static file server can return the same pages (/static/ is index.html,
// /static/connect.html is the connect page) and directory listings. They must
// carry the same script policy as the pages' own routes.
func TestPageCSP_StaticFileServerHTML(t *testing.T) {
	if got, want := assertPageCSP(t, "/static/connect.html"), assertPageCSP(t, "/connect"); got != want {
		t.Errorf("/static/connect.html CSP %q differs from /connect CSP %q", got, want)
	}
	if got, want := assertPageCSP(t, "/static/"), assertPageCSP(t, "/"); got != want {
		t.Errorf("/static/ CSP %q differs from / CSP %q", got, want)
	}
	assertPageCSP(t, "/static/app/") // directory listing

	srv := NewServer(Config{ListenAddr: "127.0.0.1:0"})
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, newLocalRequest(http.MethodGet, "/static/index.html", nil))
	if rr.Code == http.StatusOK {
		assertPageCSP(t, "/static/index.html")
	} else if d := cspDirectives(rr.Header().Get("Content-Security-Policy")); d["script-src"] == nil && strings.Contains(rr.Header().Get("Content-Type"), "text/html") {
		t.Errorf("GET /static/index.html (%d, %s): HTML response without script-src: %q", rr.Code, rr.Header().Get("Content-Type"), rr.Header().Get("Content-Security-Policy"))
	}

	// Non-HTML assets keep the framing policy and nothing else changes.
	rr = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, newLocalRequest(http.MethodGet, "/static/connect.js", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /static/connect.js: status %d", rr.Code)
	}
	if got := rr.Header().Get("Content-Security-Policy"); got != frameAncestorsNone {
		t.Errorf("GET /static/connect.js: CSP %q, want %q", got, frameAncestorsNone)
	}
}

// The index policy is computed from the embedded page, while the served page
// has its placeholders filled in. That is only sound while no placeholder sits
// inside an inline script; the served-body check in assertPageCSP covers both
// PhoneView values, and this check names the cause if that ever changes.
func TestPageCSP_PlaceholdersStayOutsideInlineScripts(t *testing.T) {
	for _, name := range []string{"static/index.html", "static/connect.html"} {
		page, err := embeddedStaticFiles.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range inlineScriptRe.FindAllStringSubmatch(string(page), -1) {
			if strings.Contains(m[2], "{{") {
				t.Errorf("%s: inline script holds a serve-time placeholder, so its startup hash would not match the served page: %.80q", name, strings.TrimSpace(m[2]))
			}
		}
	}
	for _, phone := range []bool{false, true} {
		assertPageCSPWith(t, Config{ListenAddr: "127.0.0.1:0", PhoneView: phone}, "/")
	}
}
