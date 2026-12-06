package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The guide's Tailscale Funnel bullet must match the server: there is no
// separate sign-in page. Anyone who reaches the address gets the web UI's
// page, and the token is what keeps them out of the API.
func TestSecurityGuide_FunnelBulletMatchesServer(t *testing.T) {
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0", Token: "secret-token"})

	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, newLocalRequest(http.MethodGet, "/", nil))
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "app-root") {
		t.Fatalf("GET / without a token: status %d; want the web UI page (200), which the guide's Funnel bullet describes", rr.Code)
	}
	rr = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, newLocalRequest(http.MethodGet, "/api/menu", nil))
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/menu without a token: status %d, want 401", rr.Code)
	}

	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "guide", "security.md"))
	if err != nil {
		t.Fatal(err)
	}
	var bullet string
	for _, p := range regexp.MustCompile(`\n\s*\n|\n- `).Split(string(data), -1) {
		if strings.Contains(p, "Funnel") && strings.Contains(p, "anyone on the internet") {
			bullet = strings.Join(strings.Fields(p), " ")
		}
	}
	if bullet == "" {
		t.Fatal("guide has no Funnel bullet saying anyone on the internet can reach it")
	}
	if strings.Contains(bullet, "sign-in page") {
		t.Errorf("there is no sign-in page; anyone reaching the address gets the web UI and the token keeps them out: %q", bullet)
	}
	for _, w := range []string{"web UI", "token"} {
		if !strings.Contains(bullet, w) {
			t.Errorf("Funnel bullet must say anyone can reach the web UI and only the token keeps them out (missing %q): %q", w, bullet)
		}
	}
}
