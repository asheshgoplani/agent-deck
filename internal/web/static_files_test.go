package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"testing"
)

func TestIndexCacheControl(t *testing.T) {
	s := NewServer(Config{Token: "test-token"})
	req := newLocalRequest(http.MethodGet, "/?token=test-token", nil)
	w := httptest.NewRecorder()
	s.handleIndex(w, req)
	if w.Code != 200 {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	cc := w.Header().Get("Cache-Control")
	if !strings.Contains(cc, "no-cache") {
		t.Errorf("Cache-Control missing no-cache: %q", cc)
	}
}

func TestIndexImportMap(t *testing.T) {
	s := NewServer(Config{Token: "test-token"})
	req := newLocalRequest(http.MethodGet, "/?token=test-token", nil)
	w := httptest.NewRecorder()
	s.handleIndex(w, req)
	body := w.Body.String()
	for _, want := range []string{
		`"preact"`,
		`"preact/hooks"`,
		`"htm/preact"`,
		`"@preact/signals"`,
		`"@xterm/xterm"`,
		`"@xterm/addon-fit"`,
		`"@xterm/addon-webgl"`,
		`<script type="importmap">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("index.html missing %q", want)
		}
	}
}

func TestIndexThemeInit(t *testing.T) {
	s := NewServer(Config{Token: "test-token"})
	req := newLocalRequest(http.MethodGet, "/?token=test-token", nil)
	w := httptest.NewRecorder()
	s.handleIndex(w, req)
	body := w.Body.String()
	if !strings.Contains(body, "localStorage.getItem('theme')") {
		t.Error("index.html missing theme init script")
	}
	// theme init must appear before importmap
	themeIdx := strings.Index(body, "localStorage.getItem('theme')")
	importIdx := strings.Index(body, `<script type="importmap">`)
	if themeIdx > importIdx {
		t.Error("theme init script must appear before importmap")
	}
}

func TestIndexNoCDN(t *testing.T) {
	s := NewServer(Config{Token: "test-token"})
	req := newLocalRequest(http.MethodGet, "/?token=test-token", nil)
	w := httptest.NewRecorder()
	s.handleIndex(w, req)
	body := w.Body.String()
	if strings.Contains(body, "cdn.jsdelivr.net") {
		t.Error("index.html must not reference CDN URLs")
	}
}

func TestVendorFilesServed(t *testing.T) {
	s := NewServer(Config{})
	mux := http.NewServeMux()
	mux.Handle("/static/", http.StripPrefix("/static/", s.staticFileServer()))
	for _, path := range []string{
		"/static/vendor/preact.mjs",
		// vendor/tailwind.js was deleted in Phase 1 / Plan 03 (PERF-01).
		// The Tailwind Play CDN runtime is replaced by build-time compiled
		// /static/styles.css (see internal/web/static_files.go //go:generate).
		"/static/vendor/xterm.mjs",
		"/static/vendor/xterm.css",
		"/static/vendor/addon-fit.mjs",
		"/static/vendor/addon-webgl.mjs",
		// vendor/addon-canvas.js was deleted in Phase 8 / Plan 03 (PERF-C).
		// xterm v6 does not reference the canvas renderer anywhere in the
		// first-party code. The TerminalPanel.js fallback path still has a
		// `typeof window.CanvasAddon !== 'undefined'` guard which is now
		// always false, making the canvas fallback inert. See the 404 gate
		// in TestAddonCanvasDeleted below.
	} {
		req := newLocalRequest(http.MethodGet, path, nil)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Errorf("GET %s: expected 200, got %d", path, w.Code)
		}
		if w.Body.Len() == 0 {
			t.Errorf("GET %s: empty body", path)
		}
	}
}

// TestAuthTokenIsNeverPersistedToWebStorage guards the browser half of the
// bearer-token threat boundary. main.js reads the token from the URL, holds it
// in authTokenSignal, and strips it from the address bar; persisting it to Web
// Storage or a cookie would survive that strip and leave the credential
// readable by anything that later runs on the origin (an XSS, a shared kiosk
// browser profile, a synced cookie jar).
//
// The app legitimately persists theme, sidebar and toast state, so this cannot
// ban the storage APIs outright. Instead it scans every served app script for
// a line that mentions both a persistence sink and an auth-token identifier —
// the shape any regression here would take.
func TestAuthTokenIsNeverPersistedToWebStorage(t *testing.T) {
	sinks := []string{"localStorage", "sessionStorage", "indexedDB", "document.cookie"}
	tokenIdents := []string{"authTokenSignal", "webToken", "authToken", "bearer"}

	var scripts []string
	err := fs.WalkDir(embeddedStaticFiles, "static/app", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(path, ".js") {
			scripts = append(scripts, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk app scripts: %v", err)
	}
	if len(scripts) == 0 {
		t.Fatal("no app scripts found; the guard would pass vacuously")
	}

	// main.js is where the token is read, so it must be in the scanned set.
	if !slices.Contains(scripts, "static/app/main.js") {
		t.Fatalf("static/app/main.js missing from scanned scripts: %v", scripts)
	}

	for _, path := range scripts {
		body, err := embeddedStaticFiles.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		for i, line := range strings.Split(string(body), "\n") {
			lower := strings.ToLower(line)
			sink := ""
			for _, s := range sinks {
				if strings.Contains(lower, strings.ToLower(s)) {
					sink = s
					break
				}
			}
			if sink == "" {
				continue
			}
			for _, ident := range tokenIdents {
				if strings.Contains(lower, strings.ToLower(ident)) {
					t.Errorf("%s:%d writes the bearer token to %s (%q); the token must stay in memory only",
						path, i+1, sink, strings.TrimSpace(line))
				}
			}
		}
	}
}

// TestAppScriptsUseTheSharedAuthenticatedFetch is the regression gate for the
// MCP pane breaking against an authenticated server.
//
// The bearer token exists only in authTokenSignal, so a call site that
// hand-rolls fetch() silently omits Authorization and 401s the moment the
// server runs with --token or --token-file. McpPane.js shipped exactly that:
// a private copy of the fetch helper that never grew the header, which made
// the whole MCP pane unusable through the UI while every server-side test
// passed. AppShell.js and SettingsPanel.js carried the same shape.
//
// Rule: inside static/app, only api.js may call fetch() without authHeaders().
// The check reads the whole balanced call expression rather than one line,
// because the call that actually broke was `fetch(path, {` — a variable URL
// spread over several lines, which a line-oriented or URL-matching check walks
// straight past. (sw.js is a service worker outside static/app; it proxies
// requests it did not originate and is correctly out of scope.)
func TestAppScriptsUseTheSharedAuthenticatedFetch(t *testing.T) {
	var scripts []string
	err := fs.WalkDir(embeddedStaticFiles, "static/app", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(path, ".js") {
			scripts = append(scripts, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk app scripts: %v", err)
	}
	if len(scripts) == 0 {
		t.Fatal("no app scripts found; the guard would pass vacuously")
	}

	checked := 0
	for _, path := range scripts {
		// api.js is the shared helper itself: the one place allowed to call
		// fetch() directly, because it is what adds the header.
		if path == "static/app/api.js" {
			continue
		}
		body, err := embeddedStaticFiles.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		src := string(body)
		for _, call := range fetchCallExpressions(src) {
			checked++
			if !strings.Contains(call.args, "authHeaders") {
				t.Errorf("%s:%d calls fetch() without authHeaders(); it will 401 against a "+
					"server started with --token/--token-file:\n\t%s",
					path, 1+strings.Count(src[:call.offset], "\n"), strings.TrimSpace(call.args))
			}
		}
	}
	if checked == 0 {
		t.Fatal("no fetch() call sites found outside api.js; the guard has gone stale")
	}
}

type fetchCall struct {
	offset int
	args   string
}

// fetchCallExpressions returns the balanced argument text of every fetch(...)
// call in src, skipping `apiFetch(`/`jsonFetch(`-style wrappers whose name
// merely ends in "fetch".
func fetchCallExpressions(src string) []fetchCall {
	var out []fetchCall
	for i := 0; i+6 <= len(src); i++ {
		if src[i:i+6] != "fetch(" {
			continue
		}
		// Require a non-identifier character before "fetch" so apiFetch( and
		// jsonFetch( (which do carry the header, or are the helper itself)
		// are not double-counted.
		if i > 0 && isJSIdentByte(src[i-1]) {
			continue
		}
		depth, j := 0, i+5
		for ; j < len(src); j++ {
			switch src[j] {
			case '(':
				depth++
			case ')':
				depth--
			}
			if depth == 0 {
				break
			}
		}
		if j >= len(src) {
			break
		}
		out = append(out, fetchCall{offset: i, args: src[i : j+1]})
		i = j
	}
	return out
}

func isJSIdentByte(b byte) bool {
	return b == '_' || b == '$' ||
		(b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// TestAddonCanvasDeleted is the regression gate for Phase 8 / Plan 03
// (PERF-C). xterm v6 never references the canvas renderer, so the 94 KB
// vendor file was dead weight. This test ensures the file stays deleted:
//  1. /static/vendor/addon-canvas.js returns 404 via the static file server
//  2. index.html does not <script src> the file
func TestAddonCanvasDeleted(t *testing.T) {
	s := NewServer(Config{Token: "test-token"})

	// Index must not reference addon-canvas.js
	req := newLocalRequest(http.MethodGet, "/?token=test-token", nil)
	w := httptest.NewRecorder()
	s.handleIndex(w, req)
	body := w.Body.String()
	if strings.Contains(body, "/static/vendor/addon-canvas.js") {
		t.Error("index.html must NOT reference /static/vendor/addon-canvas.js (deleted in plan 08-03)")
	}

	// Static file server must 404 on the deleted path
	mux := http.NewServeMux()
	mux.Handle("/static/", http.StripPrefix("/static/", s.staticFileServer()))
	req2 := newLocalRequest(http.MethodGet, "/static/vendor/addon-canvas.js", nil)
	w2 := httptest.NewRecorder()
	mux.ServeHTTP(w2, req2)
	if w2.Code != 404 {
		t.Errorf("GET /static/vendor/addon-canvas.js: expected 404, got %d", w2.Code)
	}
}

func TestIndexXtermCSS(t *testing.T) {
	s := NewServer(Config{Token: "test-token"})
	req := newLocalRequest(http.MethodGet, "/?token=test-token", nil)
	w := httptest.NewRecorder()
	s.handleIndex(w, req)
	body := w.Body.String()
	if !strings.Contains(body, `href="/static/vendor/xterm.css"`) {
		t.Error("index.html missing xterm.css stylesheet link")
	}
}

func TestIndexAppRoot(t *testing.T) {
	s := NewServer(Config{Token: "test-token"})
	req := newLocalRequest(http.MethodGet, "/?token=test-token", nil)
	w := httptest.NewRecorder()
	s.handleIndex(w, req)
	body := w.Body.String()
	if !strings.Contains(body, `id="app-root"`) {
		t.Error("index.html missing app-root mount point")
	}
}

// Issue #2372: Claude Code sessions capture the mouse, so a plain drag goes to
// the app. On macOS xterm only forces a native selection for Option-drag when
// macOptionClickForcesSelection is on, and it defaults off, so without it there
// is no way to select text in those sessions from the web UI on a Mac.
// Copy-on-select must skip an empty selection, or a stray click would replace
// the clipboard with nothing.
func TestTerminalPanelSelectsAndCopiesPastMouseCapture(t *testing.T) {
	data, err := embeddedStaticFiles.ReadFile("static/app/TerminalPanel.js")
	if err != nil {
		t.Fatalf("read TerminalPanel.js: %v", err)
	}
	body := string(data)

	for _, want := range []string{
		"macOptionClickForcesSelection: true",
		"terminal.onSelectionChange(",
		"if (text && navigator.clipboard?.writeText)",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("TerminalPanel.js missing %q", want)
		}
	}
}

// A phone that sleeps, switches networks or restores the page from bfcache
// can leave the terminal WebSocket closed or half-open. TerminalPanel must
// wake it on online, pageshow and visibilitychange (wakeTerminalConnection
// in terminalReconnect.js decides how) and clear the pong deadline whenever
// the socket answers, closes or the panel unmounts.
func TestTerminalPanelWakesWebSocketOnResume(t *testing.T) {
	data, err := embeddedStaticFiles.ReadFile("static/app/TerminalPanel.js")
	if err != nil {
		t.Fatalf("read TerminalPanel.js: %v", err)
	}
	body := string(data)
	for _, want := range []string{
		`wakeTerminalConnection(ctx, connectWS, { cancelled, openState: WebSocket.OPEN, connectingState: WebSocket.CONNECTING, remote: !!parseRemoteSessionKey(sessionId) })`,
		`clearTerminalPongTimer(ctx)`,
		`window.addEventListener('online', wakeTerminalWS, { signal: controller.signal })`,
		`window.addEventListener('pageshow', onTerminalPageShow, { signal: controller.signal })`,
		`document.addEventListener('visibilitychange', onTerminalVisibilityChange, { signal: controller.signal })`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("TerminalPanel.js missing %q", want)
		}
	}
	// A pong deadline belongs to one socket, so connectWS must drop the
	// previous socket's pending timer (and its ping count) before opening the
	// replacement.
	if _, after, ok := strings.Cut(body, "function connectWS(reconnecting) {"); !ok ||
		!strings.HasPrefix(strings.TrimSpace(after), "clearTerminalPongTimer(ctx)") {
		t.Errorf("connectWS must start with clearTerminalPongTimer(ctx)")
	}
}

// The menu and command-center EventSource streams must recover the same
// wakes: main.js marks the menu stream connected on open, recycles stalled
// or bfcache-restored streams (sseWake.js decides which), and treats a long
// hidden period as stale.
func TestMainJS_RecoversStalledMobileSSE(t *testing.T) {
	mainBytes, err := embeddedStaticFiles.ReadFile("static/app/main.js")
	if err != nil {
		t.Fatalf("read static/app/main.js: %v", err)
	}
	src := string(mainBytes)
	for _, want := range []string{
		`source.addEventListener('open'`,
		`window.addEventListener('pageshow'`,
		`shouldRecycleSSESource`,
		`isHiddenHideStale`,
	} {
		if !strings.Contains(src, want) {
			t.Errorf("main.js missing mobile SSE recovery piece %q", want)
		}
	}
}

// createSessionDialogSources returns the dialog plus modelCatalog.js, where
// its model and effort tables live since #2388.
func createSessionDialogSources(t *testing.T) string {
	t.Helper()
	var body strings.Builder
	for _, name := range []string{"static/app/CreateSessionDialog.js", "static/app/modelCatalog.js"} {
		data, err := embeddedStaticFiles.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		body.Write(data)
	}
	return body.String()
}

func TestCreateSessionDialogUsesModelIDCatalog(t *testing.T) {
	body := createSessionDialogSources(t)

	for _, want := range []string{
		"MODEL_ID_CATALOG",
		"<label>MODEL ID</label>",
		`<option value="">Tool default</option>`,
		"gpt-6-astra",
		"gpt-6-sol",
		"gpt-6-luna",
		"gpt-5.6-sol",
		"gpt-5.6-terra",
		"gpt-5.6-luna",
		"gpt-5.5",
		"gpt-5.4",
		"gpt-5.4-mini",
		"gpt-5.3-codex",
		"o3-pro",
		"claude-opus-5-5",
		"claude-opus-5",
		"claude-sonnet-5",
		"claude-fable-5",
		"claude-sonnet-4-6",
		"claude-opus-4-8",
		"claude-opus-4-7",
		"claude-haiku-4-5-20251001",
		"gemini-3.1-pro-preview",
		"gemini-3-flash-preview",
		"gemini-2.5-flash-lite",
		"openai/gpt-5.5",
		"anthropic/claude-opus-5-5",
		"anthropic/claude-opus-5",
		"anthropic/claude-sonnet-5",
		"anthropic/claude-fable-5",
		"anthropic/claude-sonnet-4-6",
		"anthropic/claude-opus-4-8",
		"Custom model ID",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("CreateSessionDialog.js + modelCatalog.js missing %q", want)
		}
	}
	if strings.Contains(body, "<label>VERSION</label>") {
		t.Fatal("web session creation should use model IDs directly, not a separate version selector")
	}
}

func TestCreateSessionDialogUsesToolSpecificReasoningEffortCatalog(t *testing.T) {
	source := createSessionDialogSources(t)
	for _, want := range []string{
		"REASONING EFFORT",
		"reasoningEffort",
		"minimal",
		"xhigh",
		"max",
		"ultra",
	} {
		if !strings.Contains(source, want) {
			t.Fatalf("CreateSessionDialog.js + modelCatalog.js missing expected content %q", want)
		}
	}
}

// TestCreateSessionDialogKeepsPathSuggestionsAndDirectoryCreation guards the
// merge of #2659 (working-directory suggestions) with #2660 (opt-in creation of
// missing folders): the WORKING DIR field must use PathInput, still render the
// DirectoryCreationOption, and a path edit (typed or an accepted suggestion)
// must clear any earlier create-folder consent.
func TestCreateSessionDialogKeepsPathSuggestionsAndDirectoryCreation(t *testing.T) {
	data, err := embeddedStaticFiles.ReadFile("static/app/CreateSessionDialog.js")
	if err != nil {
		t.Fatalf("read CreateSessionDialog.js: %v", err)
	}
	body := string(data)
	for _, want := range []string{
		"import { PathInput } from './PathInput.js'",
		"import { DirectoryCreationOption } from './DirectoryCreationOption.js'",
		"<${PathInput} value=${path} onInput=${e => { setPath(e.target.value); setDirectoryCreation(null) }}/>",
		"<${DirectoryCreationOption} key=${ctx.groupPath} path=${path}",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("CreateSessionDialog.js missing %q", want)
		}
	}
}

// TestNoTailwindPlayCDN is the regression gate for Phase 1 / Plan 03 (PERF-01).
// The Tailwind Play CDN runtime (vendor/tailwind.js, 397 KB) was deleted in
// favor of a build-time compiled /static/styles.css file (~8 KB gzipped).
// This test ensures:
//  1. internal/web/static/index.html does NOT load /static/vendor/tailwind.js
//  2. internal/web/static/index.html does NOT carry an inline tailwind.config block
//  3. The static file server does NOT serve /static/vendor/tailwind.js (404 expected)
//  4. The compiled /static/styles.css IS linked from index.html
//
// If any of these fail, someone has either re-introduced the Play CDN or
// regressed the cascade swap. See .planning/research/PITFALLS.md Pitfall #2.
func TestNoTailwindPlayCDN(t *testing.T) {
	s := NewServer(Config{Token: "test-token"})
	req := newLocalRequest(http.MethodGet, "/?token=test-token", nil)
	w := httptest.NewRecorder()
	s.handleIndex(w, req)
	body := w.Body.String()
	if strings.Contains(body, `/static/vendor/tailwind.js`) {
		t.Error("index.html must NOT reference /static/vendor/tailwind.js (Play CDN was deleted in plan 03)")
	}
	if strings.Contains(body, `tailwind.config = {`) {
		t.Error("index.html must NOT contain inline tailwind.config (palette is now in styles.src.css @theme)")
	}
	if !strings.Contains(body, `href="/static/styles.css"`) {
		t.Error("index.html missing compiled /static/styles.css link")
	}

	// The static file server should now 404 on /static/vendor/tailwind.js.
	mux := http.NewServeMux()
	mux.Handle("/static/", http.StripPrefix("/static/", s.staticFileServer()))
	req2 := newLocalRequest(http.MethodGet, "/static/vendor/tailwind.js", nil)
	w2 := httptest.NewRecorder()
	mux.ServeHTTP(w2, req2)
	if w2.Code != 404 {
		t.Errorf("GET /static/vendor/tailwind.js: expected 404, got %d", w2.Code)
	}
}

// TestIndexServesGroupRoute pins that /g/{path} serves the SPA shell rather
// than 404ing, so a selected group is linkable and survives a reload.
func TestIndexServesGroupRoute(t *testing.T) {
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0"})

	for _, path := range []string{"/g/work", "/g/work%2Finnotrade"} {
		req := newLocalRequest(http.MethodGet, path, nil)
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, req)

		if rr.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want %d", path, rr.Code, http.StatusOK)
		}
		if !strings.Contains(rr.Body.String(), "<!doctype html") &&
			!strings.Contains(rr.Body.String(), "<!DOCTYPE html") {
			t.Errorf("GET %s did not serve the SPA shell", path)
		}
	}
}

// TestIndexReportsPhoneView pins that [web] phone_view reaches the page itself,
// so a phone knows the layout at first paint without asking /api/settings.
func TestIndexReportsPhoneView(t *testing.T) {
	for _, on := range []bool{false, true} {
		srv := NewServer(Config{ListenAddr: "127.0.0.1:0", PhoneView: on})
		req := newLocalRequest(http.MethodGet, "/", nil)
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, req)

		want := fmt.Sprintf(`<meta name="agentdeck-phone-view" content="%t" />`, on)
		if !strings.Contains(rr.Body.String(), want) {
			t.Errorf("PhoneView %v: index does not contain %s", on, want)
		}
	}
}

// terminalNerdFontPath returns the one terminal icon webfont (MesloLGS NF cut
// down to the glyphs Nerd Fonts added) in the embedded tree. Its name carries a
// content hash so gzipAndCacheStatic serves it immutable instead of no-cache
// without a validator (800 KB per page view).
func terminalNerdFontPath(t *testing.T) string {
	t.Helper()
	matches, err := fs.Glob(embeddedStaticFiles, "static/fonts/MesloLGS-NF-Icons.*.woff2")
	if err != nil {
		t.Fatalf("glob static/fonts: %v", err)
	}
	if len(matches) != 1 {
		t.Fatalf("want exactly one static/fonts/MesloLGS-NF-Icons.<hash>.woff2, got %v", matches)
	}
	return matches[0]
}

// TestTerminalNerdFontRealHandler fetches the webfont through the production
// handler chain with a browser's Accept-Encoding: woff2 is already Brotli
// compressed, so it must not be gzipped again, and its hashed name must earn
// the immutable cache policy.
func TestTerminalNerdFontRealHandler(t *testing.T) {
	fontPath := terminalNerdFontPath(t)
	data, err := embeddedStaticFiles.ReadFile(fontPath)
	if err != nil {
		t.Fatalf("read %s: %v", fontPath, err)
	}
	sum := sha256.Sum256(data)
	if want := "MesloLGS-NF-Icons." + hex.EncodeToString(sum[:])[:8] + ".woff2"; path.Base(fontPath) != want {
		t.Errorf("font name hash does not match its content: got %s, want %s", path.Base(fontPath), want)
	}

	srv := NewServer(Config{ListenAddr: "127.0.0.1:0"})
	req := newLocalRequest(http.MethodGet, "/"+fontPath, nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("GET /%s: expected 200, got %d", fontPath, rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); ct != "font/woff2" {
		t.Errorf("Content-Type = %q, want font/woff2", ct)
	}
	if ce := rr.Header().Get("Content-Encoding"); ce != "" {
		t.Errorf("Content-Encoding = %q, want none (woff2 is already compressed)", ce)
	}
	if cc := rr.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("Cache-Control = %q, want immutable for a content-hashed font", cc)
	}
	if !bytes.Equal(rr.Body.Bytes(), data) {
		t.Errorf("served body differs from the embedded font (%d vs %d bytes)", rr.Body.Len(), len(data))
	}
}

func TestTerminalNerdFontServedAndWired(t *testing.T) {
	fontURL := "/" + terminalNerdFontPath(t)

	license, err := embeddedStaticFiles.ReadFile("static/fonts/LICENSE.txt")
	if err != nil {
		t.Fatalf("the bundled font ships without its licence: %v", err)
	}
	for _, want := range []string{"Apache License", "Bitstream Vera", "Nerd Fonts", "Version 1.210", "2.3.3", "pyftsubset", "Dave Gandy", "Erik Flowers", "Kim Silkebækken"} {
		if !strings.Contains(string(license), want) {
			t.Errorf("static/fonts/LICENSE.txt missing %q", want)
		}
	}
	// Pomicons (CC BY-NC-ND 3.0) are cut out of the bundled file, so the
	// licence must not list them as a source of shipped glyphs.
	if strings.Contains(string(license), "| Pomicons") {
		t.Errorf("static/fonts/LICENSE.txt lists Pomicons, which the bundled font leaves out")
	}

	tokens, err := embeddedStaticFiles.ReadFile("static/app/design-tokens.css")
	if err != nil {
		t.Fatalf("read design-tokens.css: %v", err)
	}
	for _, want := range []string{
		`font-family: 'MesloLGS NF Icons'`,
		`url('` + fontURL + `')`,
		// Icons only: the face can never supply letters, so text keeps today's fonts.
		`unicode-range: U+23FB-23FE, U+2B58, U+E0A0-F8FF, U+F0001-F1AF0;`,
	} {
		if !strings.Contains(string(tokens), want) {
			t.Errorf("design-tokens.css missing %q", want)
		}
	}
	// --font-mono styles ordinary pages; naming the 800 KB webfont there would
	// download it outside the terminal (Lighthouse budget at "/").
	for _, line := range strings.Split(string(tokens), "\n") {
		if strings.Contains(line, "--font-mono:") && strings.Contains(line, "MesloLGS") {
			t.Errorf("--font-mono must not name the terminal webfont: %s", strings.TrimSpace(line))
		}
	}

	tp, err := embeddedStaticFiles.ReadFile("static/app/TerminalPanel.js")
	if err != nil {
		t.Fatalf("read TerminalPanel.js: %v", err)
	}
	for _, want := range []string{
		// Today's named text fonts first and unchanged; the icon face only
		// covers Nerd Font code points, ahead of the generic family.
		`"IBM Plex Mono, Menlo, Consolas, 'MesloLGS NF Icons', monospace"`,
		// The sample must be an icon: with unicode-range, load() of a face
		// for the default sample (a space) fetches nothing.
		`document.fonts.load('13px "MesloLGS NF Icons"', '\ue0a0')`,
		`Promise.allSettled`,
		`clearTextureAtlas`,
		`terminal.refresh`,
	} {
		if !strings.Contains(string(tp), want) {
			t.Errorf("TerminalPanel.js missing %q", want)
		}
	}
}
