package web

import (
	"net/http"
	"net/http/httptest"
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
