package main

import (
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// OLD-W-1: a loopback `agent-deck web` with no --token/--token-file must not
// run without owner auth. These tests use only buildWebServer, the token
// file and HTTP, so they fail on the unfixed code by behaviour.

func webTokenFileForTest(t *testing.T) string {
	t.Helper()
	dir, err := session.GetAgentDeckDir()
	if err != nil {
		t.Fatalf("GetAgentDeckDir: %v", err)
	}
	return filepath.Join(dir, "web-default-token")
}

func readWebTokenFileForTest(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("token file %s: %v", path, err)
	}
	return strings.TrimSpace(string(data))
}

func serveForTest(t *testing.T, h http.Handler, path string, mutate func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = "127.0.0.1:8420"
	if mutate != nil {
		mutate(req)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestWebDefaultToken_GeneratedAndPersisted0600(t *testing.T) {
	withTempHomeAndConfig(t, "")
	path := webTokenFileForTest(t)
	if _, err := buildWebServer("test-profile", []string{"--listen", "127.0.0.1:0"}, emptyMenuData{}, noopMutator{}); err != nil {
		t.Fatalf("buildWebServer: %v", err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("default loopback start wrote no token file at %s: %v", path, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		t.Fatalf("token file mode = %v, want a regular 0600 file", info.Mode())
	}
	dirInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm()&0o077 != 0 {
		t.Fatalf("token dir mode = %v, want no group/other access", dirInfo.Mode().Perm())
	}
	token := readWebTokenFileForTest(t, path)
	if len(token) < 64 {
		t.Fatalf("token has %d characters, want >= 64 hex (32 random bytes)", len(token))
	}
	if _, err := hex.DecodeString(token); err != nil {
		t.Fatalf("token is not hex: %v", err)
	}
}

func TestWebDefaultToken_ReusedOnRestart(t *testing.T) {
	withTempHomeAndConfig(t, "")
	path := webTokenFileForTest(t)
	if _, err := buildWebServer("test-profile", []string{"--listen", "127.0.0.1:0"}, emptyMenuData{}, noopMutator{}); err != nil {
		t.Fatalf("first start: %v", err)
	}
	first := readWebTokenFileForTest(t, path)
	srv, err := buildWebServer("test-profile", []string{"--listen", "127.0.0.1:0"}, emptyMenuData{}, noopMutator{})
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	if second := readWebTokenFileForTest(t, path); second != first {
		t.Fatal("restart replaced a valid token file; bookmarks and the auth cookie would stop working")
	}
	// The restarted server accepts the first token.
	w := serveForTest(t, srv.Handler(), "/api/menu", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+first) })
	if w.Code != http.StatusOK {
		t.Fatalf("restarted server refused the persisted token: %d", w.Code)
	}
}

func TestWebDefaultToken_RegeneratedWhenMissingOrInvalid(t *testing.T) {
	withTempHomeAndConfig(t, "")
	path := webTokenFileForTest(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "short\n", "two words that are long enough to pass the length rule\n", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"} {
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := buildWebServer("test-profile", []string{"--listen", "127.0.0.1:0"}, emptyMenuData{}, noopMutator{}); err != nil {
			t.Fatalf("invalid token file %q: %v", bad, err)
		}
		token := readWebTokenFileForTest(t, path)
		if token == strings.TrimSpace(bad) || len(token) < 64 {
			t.Fatalf("invalid token %q was not replaced (file now %d chars)", bad, len(token))
		}
		if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
			t.Fatalf("regenerated file mode = %v, want 0600", info.Mode().Perm())
		}
	}
}

func TestWebDefaultToken_RefusesGroupOrWorldReadableFile(t *testing.T) {
	withTempHomeAndConfig(t, "")
	path := webTokenFileForTest(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	const good = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for _, mode := range []os.FileMode{0o640, 0o604, 0o660} {
		if err := os.WriteFile(path, []byte(good+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		_, err := buildWebServer("test-profile", []string{"--listen", "127.0.0.1:0"}, emptyMenuData{}, noopMutator{})
		if err == nil || !strings.Contains(err.Error(), "group- or world-accessible") || !strings.Contains(err.Error(), path) {
			t.Fatalf("mode %#o: err = %v, want a refusal naming %s", mode, err, path)
		}
		if strings.Contains(err.Error(), good) {
			t.Fatal("refusal echoed the token")
		}
	}
}

func TestWebDefaultToken_RefusesSymlink(t *testing.T) {
	withTempHomeAndConfig(t, "")
	path := webTokenFileForTest(t)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(target, []byte("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	_, err := buildWebServer("test-profile", []string{"--listen", "127.0.0.1:0"}, emptyMenuData{}, noopMutator{})
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("err = %v, want a symlink refusal", err)
	}
	if info, lerr := os.Lstat(path); lerr != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the symlink was replaced; it must be refused and left alone")
	}
}

// An unauthenticated request to a default loopback server is refused, and
// the /?token= link signs the browser in (cookie), after which the API works.
func TestWebDefaultToken_UnauthenticatedRefusedLinkWorks(t *testing.T) {
	withTempHomeAndConfig(t, "")
	srv, err := buildWebServer("test-profile", []string{"--listen", "127.0.0.1:8420"}, emptyMenuData{}, noopMutator{})
	if err != nil {
		t.Fatalf("buildWebServer: %v", err)
	}
	h := srv.Handler()
	if w := serveForTest(t, h, "/api/menu", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /api/menu on a default loopback server = %d, want 401", w.Code)
	}
	token := readWebTokenFileForTest(t, webTokenFileForTest(t))
	w := serveForTest(t, h, "/?token="+token, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /?token=<generated> = %d, want 200", w.Code)
	}
	var cookie *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == "agentdeck_token" {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("the link set no auth cookie")
	}
	if w := serveForTest(t, h, "/api/menu", func(r *http.Request) { r.AddCookie(cookie) }); w.Code != http.StatusOK {
		t.Fatalf("/api/menu with the link's cookie = %d, want 200", w.Code)
	}
	if w := serveForTest(t, h, "/api/menu", func(r *http.Request) { r.Header.Set("Authorization", "Bearer wrong") }); w.Code != http.StatusUnauthorized {
		t.Fatalf("/api/menu with a wrong token = %d, want 401", w.Code)
	}
}

// --insecure-bind only allows a non-loopback bind without a token; on a
// loopback bind it does not switch the default token off.
func TestWebDefaultToken_InsecureBindOnLoopbackStillTokened(t *testing.T) {
	withTempHomeAndConfig(t, "")
	srv, err := buildWebServer("test-profile", []string{"--listen", "127.0.0.1:0", "--insecure-bind"}, emptyMenuData{}, noopMutator{})
	if err != nil {
		t.Fatalf("buildWebServer: %v", err)
	}
	if w := serveForTest(t, srv.Handler(), "/api/menu", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /api/menu = %d, want 401", w.Code)
	}
}

// Non-loopback rules from #3337 are unchanged: refused without a token,
// tokenless with --insecure-bind, and no token file is written for either.
func TestWebDefaultToken_NonLoopbackUnchanged(t *testing.T) {
	withTempHomeAndConfig(t, "")
	path := webTokenFileForTest(t)
	if _, err := buildWebServer("test-profile", []string{"--listen", "0.0.0.0:0"}, emptyMenuData{}, noopMutator{}); err == nil || !strings.Contains(err.Error(), "--insecure-bind") {
		t.Fatalf("non-loopback without a token: err = %v, want the #3337 refusal", err)
	}
	srv, err := buildWebServer("test-profile", []string{"--listen", "0.0.0.0:0", "--insecure-bind"}, emptyMenuData{}, noopMutator{})
	if err != nil {
		t.Fatalf("non-loopback with --insecure-bind: %v", err)
	}
	if w := serveForTest(t, srv.Handler(), "/api/menu", nil); w.Code != http.StatusOK {
		t.Fatalf("--insecure-bind server /api/menu = %d, want 200 (no token, unchanged)", w.Code)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("a non-loopback start wrote %s (err %v); the default token is loopback-only", path, err)
	}
}

// --no-auth keeps the old tokenless loopback server and writes no token file.
func TestWebNoAuth_LoopbackRunsWithoutToken(t *testing.T) {
	withTempHomeAndConfig(t, "")
	srv, err := buildWebServer("test-profile", []string{"--listen", "127.0.0.1:0", "--no-auth"}, emptyMenuData{}, noopMutator{})
	if err != nil {
		t.Fatalf("--no-auth: %v", err)
	}
	if w := serveForTest(t, srv.Handler(), "/api/menu", nil); w.Code != http.StatusOK {
		t.Fatalf("--no-auth /api/menu = %d, want 200", w.Code)
	}
	if _, err := os.Lstat(webTokenFileForTest(t)); !os.IsNotExist(err) {
		t.Fatalf("--no-auth wrote a token file (err %v)", err)
	}
}

func TestWebNoAuth_ConflictsAreUsageErrors(t *testing.T) {
	withTempHomeAndConfig(t, "")
	tokenPath := filepath.Join(t.TempDir(), "tok")
	if err := os.WriteFile(tokenPath, []byte("0123456789abcdef0123456789abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"with --token", []string{"--no-auth", "--token", "0123456789abcdef0123456789abcdef"}, "--no-auth cannot be combined with --token or --token-file"},
		{"with --token-file", []string{"--no-auth", "--token-file", tokenPath}, "--no-auth cannot be combined with --token or --token-file"},
		{"non-loopback", []string{"--no-auth", "--listen", "0.0.0.0:0"}, "--no-auth only applies to a loopback --listen address"},
		{"non-loopback with --insecure-bind", []string{"--no-auth", "--insecure-bind", "--listen", "0.0.0.0:0"}, "--no-auth only applies to a loopback --listen address"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseWebCommandOptions(tc.args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("parse %v: err = %v, want %q", tc.args, err, tc.want)
			}
			if _, err := buildWebServer("test-profile", tc.args, emptyMenuData{}, noopMutator{}); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("build %v: err = %v, want %q", tc.args, err, tc.want)
			}
		})
	}
}
