package web

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

// Any change to a served static file (app JS, CSS, vendor code, the worker
// itself) must change the tree hash, and so the served worker's cache name.
func TestStaticTreeHash_ChangesWhenAnyAssetChanges(t *testing.T) {
	base := fstest.MapFS{
		"static/app/main.js":          {Data: []byte("export const a = 1\n")},
		"static/app/terminalLinks.js": {Data: []byte("export const policy = 'v1'\n")},
		"static/styles.css":           {Data: []byte("body{}\n")},
		"static/sw.js":                {Data: []byte(`const CACHE_VERSION = "agentdeck-shell-{{SW_BUILD_ID}}"` + "\n")},
	}
	h0, err := staticTreeHash(base, "static")
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := staticTreeHash(base, "static"); again != h0 {
		t.Fatalf("hash is not stable: %q then %q", h0, again)
	}

	mutate := func(name string, f func(fstest.MapFS)) {
		t.Helper()
		fsys := fstest.MapFS{}
		for k, v := range base {
			fsys[k] = &fstest.MapFile{Data: append([]byte(nil), v.Data...)}
		}
		f(fsys)
		h, err := staticTreeHash(fsys, "static")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if h == h0 {
			t.Errorf("%s: static tree hash did not change (%s)", name, h)
		}
		if serviceWorkerCacheVersion("1.0.0", h) == serviceWorkerCacheVersion("1.0.0", h0) {
			t.Errorf("%s: service worker cache version did not change", name)
		}
	}
	mutate("edit app module", func(m fstest.MapFS) {
		m["static/app/terminalLinks.js"].Data = []byte("export const policy = 'v2'\n")
	})
	mutate("add file", func(m fstest.MapFS) {
		m["static/app/new.js"] = &fstest.MapFile{Data: []byte("x")}
	})
	mutate("rename file", func(m fstest.MapFS) {
		m["static/app/main2.js"] = m["static/app/main.js"]
		delete(m, "static/app/main.js")
	})
}

func TestServiceWorkerCacheVersion_CarriesVersionAndHash(t *testing.T) {
	v := serviceWorkerCacheVersion("1.2.3", "0123456789abcdef0123")
	if !strings.HasPrefix(v, "agentdeck-shell-") || !strings.Contains(v, "1.2.3") || !strings.Contains(v, "0123456789ab") {
		t.Fatalf("cache version %q lacks prefix, version or hash", v)
	}
	if v == serviceWorkerCacheVersion("1.2.4", "0123456789abcdef0123") {
		t.Fatalf("cache version ignores the build version")
	}
	// The value lands inside a JS string literal.
	if odd := serviceWorkerCacheVersion(`1"2\3`, "ab"); strings.ContainsAny(odd, "\"\\\n") {
		t.Fatalf("cache version %q is not safe inside a JS string", odd)
	}
}

// Through the real /sw.js handler: a server whose static tree differs by one
// app module must serve a different CACHE_VERSION, and the same tree must
// serve the same one.
func TestServiceWorker_ServedVersionTracksStaticTree(t *testing.T) {
	withBuildVersion(t, "9.8.7")
	sw := []byte(`const CACHE_VERSION = "agentdeck-shell-{{SW_BUILD_ID}}"` + "\n")
	tree := func(module string) fstest.MapFS {
		return fstest.MapFS{
			"static/sw.js":       {Data: sw},
			"static/app/main.js": {Data: []byte(module)},
		}
	}
	served := func(fsys fstest.MapFS) string {
		t.Helper()
		srv := NewServer(Config{ListenAddr: "127.0.0.1:0"})
		srv.staticFS = fsys
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, newLocalRequest(http.MethodGet, "/sw.js", nil))
		if rr.Code != http.StatusOK {
			t.Fatalf("GET /sw.js: status %d", rr.Code)
		}
		m := swCacheVersionRe.FindStringSubmatch(rr.Body.String())
		if m == nil || strings.Contains(m[1], "{{") {
			t.Fatalf("GET /sw.js: CACHE_VERSION not filled in: %q", rr.Body.String())
		}
		return m[1]
	}

	a := served(tree("export const v = 1\n"))
	if again := served(tree("export const v = 1\n")); again != a {
		t.Fatalf("same static tree served different versions: %q, %q", a, again)
	}
	if b := served(tree("export const v = 2\n")); b == a {
		t.Fatalf("CACHE_VERSION %q did not change when an app module changed", a)
	}
}

// The worker must never hold long-lived streams: an /events/* EventSource
// proxied through respondWith keeps a fetch event open forever, which pins
// the old worker and leaves the new one in "waiting" after a deploy.
func TestServiceWorker_BypassesStreamingRoutes(t *testing.T) {
	swBytes, err := embeddedStaticFiles.ReadFile("static/sw.js")
	if err != nil {
		t.Fatalf("read sw.js: %v", err)
	}
	sw := string(swBytes)
	if strings.Contains(sw, `"/static/index.html"`) {
		t.Errorf("sw.js APP_SHELL_URLS must not pre-cache redirecting /static/index.html")
	}
	if !strings.Contains(sw, `"/static/app/boot.js"`) {
		t.Errorf("sw.js APP_SHELL_URLS must pre-cache /static/app/boot.js for offline reloads")
	}
	if strings.Contains(sw, `if (pathname.startsWith("/events/"))`) {
		t.Errorf("sw.js handleRuntimeRequest still has unreachable /events/ branch")
	}
	if !strings.Contains(sw, `url.pathname.startsWith("/events/")`) || !strings.Contains(sw, `url.pathname.startsWith("/ws/")`) {
		t.Errorf("sw.js fetch handler must bypass /events/ and /ws/ without calling respondWith")
	}
}

// useDevAssets makes handleIndex resolve {{ASSET:...}} in dev mode for one
// test, even after a local `go generate` embedded static/dist/manifest.json.
// getWebAssets caches its first result process-wide (sync.Once), so setting
// AGENTDECK_WEB_BUNDLE=0 here would be too late.
func useDevAssets(t *testing.T) {
	t.Helper()
	prev := getWebAssets()
	webAssets = newDevAssets()
	t.Cleanup(func() { webAssets = prev })
}

var bootModuleSrcRe = regexp.MustCompile(`src="/static/app/boot\.js\?v=([^"]+)"`)

// Without a bundle manifest (release builds do not run go generate) the page
// must load the app through boot.js?v=<tag>, and <tag> must be the suffix of
// the served worker's cache name: boot.js evicts every agentdeck-shell-*
// cache whose name does not contain it, then reloads once.
func TestIndexUsesVersionedBootModuleInDevMode(t *testing.T) {
	useDevAssets(t)
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0"})
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, newLocalRequest(http.MethodGet, "/", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /: status %d", rr.Code)
	}
	m := bootModuleSrcRe.FindStringSubmatch(rr.Body.String())
	if m == nil {
		t.Fatalf("GET /: no versioned boot.js module script (needed to evict stale service worker caches)")
	}
	if cache := servedServiceWorkerCacheVersion(t); !strings.HasSuffix(cache, "-"+m[1]) {
		t.Fatalf("boot.js tag %q is not the suffix of the served CACHE_VERSION %q", m[1], cache)
	}
}
