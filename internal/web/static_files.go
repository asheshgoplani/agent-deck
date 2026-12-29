package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

//go:generate tailwindcss -i ./static/styles.src.css -o ./static/styles.css --minify

//go:embed static/*
var embeddedStaticFiles embed.FS

// webAssets is the process-wide Assets instance used by handleIndex to
// substitute {{ASSET:...}} placeholders in index.html. Loaded lazily on
// first use; LoadAssetsFromFS tolerates a missing manifest and returns a
// dev-mode instance so the serving path never errors just because
// bundle.go has not been run. PERF-H rollback: set AGENTDECK_WEB_BUNDLE=0
// in the environment to force dev mode regardless of manifest presence.
var (
	webAssetsOnce sync.Once
	webAssets     *Assets
)

func getWebAssets() *Assets {
	webAssetsOnce.Do(func() {
		a, err := LoadAssetsFromFS(embeddedStaticFiles, "static/dist/manifest.json")
		if err != nil {
			// Manifest is malformed. Degrade to dev mode rather than
			// returning an error at serve time — the startup log is a
			// better place to flag this than a 500 on every page load.
			a = newDevAssets()
		}
		webAssets = a
	})
	return webAssets
}

func (s *Server) staticFileServer() http.Handler {
	sub, err := fs.Sub(embeddedStaticFiles, "static")
	if err != nil {
		// This should never happen with embedded files present at build time.
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "static assets unavailable", http.StatusInternalServerError)
		})
	}
	return staticPageCSP(http.FileServer(http.FS(sub)))
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeAPIError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}

	path := r.URL.Path
	if path != "/" && !strings.HasPrefix(path, "/s/") && !strings.HasPrefix(path, "/g/") {
		http.NotFound(w, r)
		return
	}

	index, err := embeddedStaticFiles.ReadFile("static/index.html")
	if err != nil {
		http.Error(w, "index unavailable", http.StatusInternalServerError)
		return
	}

	// PERF-H: substitute {{ASSET:logical}} placeholders with the resolved
	// URLs from the bundler manifest. In dev mode (no manifest) this is
	// a no-op string pass that rewrites placeholders to /static/<logical>
	// unchanged. In prod mode, each placeholder resolves to the hashed
	// output path emitted by bundle.go.
	substituted := getWebAssets().SubstitutePlaceholders(string(index))
	// In dev/embedded-source mode (unbundled /static/app/main.js), route
	// through a build-versioned boot.js URL so browsers trapped on an older
	// cache-first Service Worker miss the stale cache and upgrade cleanly
	// before opening long-lived SSE streams.
	if strings.Contains(substituted, `src="/static/app/main.js"`) {
		if treeHash, err := s.staticTreeHash(); err == nil && treeHash != "" {
			tag := staticTreeTag(treeHash)
			substituted = strings.Replace(substituted, `src="/static/app/main.js"`, `src="/static/app/boot.js?v=`+tag+`"`, 1)
		}
	}
	substituted = strings.Replace(substituted, "{{PHONE_VIEW}}", strconv.FormatBool(s.cfg.PhoneView), 1)

	// Defense-in-depth: prevent the auth token from leaking via the Referer
	// header to any external resources loaded by the page. The JavaScript
	// token-stripping (history.replaceState) is the primary mitigation;
	// this header ensures no Referer is sent even if the script runs late.
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", indexPageCSP())
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(substituted))
}

func (s *Server) handleManifest(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/manifest.webmanifest" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	if err := serveEmbeddedFile(
		w,
		"static/manifest.webmanifest",
		"application/manifest+json; charset=utf-8",
		map[string]string{
			"Cache-Control": "no-cache",
		},
	); err != nil {
		http.Error(w, "manifest unavailable", http.StatusInternalServerError)
	}
}

func (s *Server) handleServiceWorker(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/sw.js" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	fsys := s.staticTree()
	body, err := fs.ReadFile(fsys, "static/sw.js")
	if err != nil {
		http.Error(w, "service worker unavailable", http.StatusInternalServerError)
		return
	}
	// The worker's cache name follows the build and every embedded asset, so
	// any change makes the browser install a new worker, which drops the old
	// shell cache instead of serving old app code from it.
	treeHash, err := s.staticTreeHash()
	if err != nil {
		http.Error(w, "service worker unavailable", http.StatusInternalServerError)
		return
	}
	body = bytes.Replace(body, []byte(swCachePrefix+swBuildIDPlaceholder), []byte(serviceWorkerCacheVersion(buildVersion(), treeHash)), 1)

	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Service-Worker-Allowed", "/")
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

const (
	// swCachePrefix starts every shell cache name; sw.js holds
	// "agentdeck-shell-{{SW_BUILD_ID}}" and handleServiceWorker fills it in.
	swCachePrefix        = "agentdeck-shell-"
	swBuildIDPlaceholder = "{{SW_BUILD_ID}}"
	staticTreeTagLen     = 16
)

// staticTreeTag returns the shared short hash suffix embedded in both the
// Service Worker cache name and the dev-mode boot.js query parameter so
// boot.js and sw.js always agree on the current build tag.
func staticTreeTag(treeHash string) string {
	if len(treeHash) > staticTreeTagLen {
		return treeHash[:staticTreeTagLen]
	}
	return treeHash
}

// staticTreeState is the static tree the service worker is versioned from.
// It is the embedded tree in production; tests swap in another tree.
type staticTreeState struct {
	staticFS       fs.FS
	staticHashOnce sync.Once
	staticHashVal  string
	staticHashErr  error
}

// staticTree returns the tree holding static/sw.js and the assets it caches.
func (s *Server) staticTree() fs.FS {
	if s.staticFS != nil {
		return s.staticFS
	}
	return embeddedStaticFiles
}

// staticTreeHash hashes the server's static tree once.
func (s *Server) staticTreeHash() (string, error) {
	s.staticHashOnce.Do(func() {
		s.staticHashVal, s.staticHashErr = staticTreeHash(s.staticTree(), "static")
	})
	return s.staticHashVal, s.staticHashErr
}

// staticTreeHash is a hex SHA-256 over every file under root: each path and
// its content, length-prefixed, in lexical order (fs.WalkDir order), so an
// edit, an added file or a rename all change it.
func staticTreeHash(fsys fs.FS, root string) (string, error) {
	h := sha256.New()
	err := fs.WalkDir(fsys, root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := fs.ReadFile(fsys, path)
		if err != nil {
			return fmt.Errorf("read static file %q: %w", path, err)
		}
		_, _ = fmt.Fprintf(h, "%d:%s\n%d:", len(path), path, len(data))
		_, _ = h.Write(data)
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("hash static tree %q: %w", root, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// serviceWorkerCacheVersion is the shell cache name for a build version and
// static tree hash. Only [A-Za-z0-9.+_-] survive from the version, so the
// value is always safe inside the worker's JS string literal.
func serviceWorkerCacheVersion(version, treeHash string) string {
	clean := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '+', r == '_', r == '-':
			return r
		}
		return '_'
	}, version)
	return swCachePrefix + clean + "-" + staticTreeTag(treeHash)
}

func serveEmbeddedFile(w http.ResponseWriter, path, contentType string, headers map[string]string) error {
	body, err := embeddedStaticFiles.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read embedded file %q: %w", path, err)
	}

	for key, value := range headers {
		if value == "" {
			continue
		}
		w.Header().Set(key, value)
	}
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
	return nil
}
