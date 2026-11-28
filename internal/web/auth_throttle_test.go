package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

const strongTestToken = "f3c9a1d07b5e42c8a6d19e0b7c3f5a28"

// W-3: an owner token on a non-loopback bind must be long and varied
// enough to resist guessing; loopback keeps accepting any token.
func TestCheckBindSecurity_NonLoopbackWeakToken_Refused(t *testing.T) {
	for _, tok := range []string{
		"secret",
		strings.Repeat("a", 40),           // long but one character
		"f3c9a1d07b5e42c8a6d19e0b7c3f5a2", // 31 characters
	} {
		if err := CheckBindSecurity("0.0.0.0:8420", tok, false); err == nil {
			t.Errorf("non-loopback bind with weak token %q: expected refusal", tok)
		} else if !strings.Contains(err.Error(), "--token-file") {
			t.Errorf("weak-token refusal should point at --token-file, got %v", err)
		}
	}
	if err := CheckBindSecurity("0.0.0.0:8420", strongTestToken, false); err != nil {
		t.Errorf("non-loopback bind with a strong token: %v", err)
	}
	if err := CheckBindSecurity("127.0.0.1:8420", "secret", false); err != nil {
		t.Errorf("loopback bind with a short token should stay allowed: %v", err)
	}
}

func throttleReq(srv *Server, remote, auth string) *httptest.ResponseRecorder {
	req := newLocalRequest(http.MethodGet, "/api/menu", nil)
	req.RemoteAddr = remote
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	return rr
}

// W-3: repeated failed owner auth from one client gets 429 + Retry-After,
// even for the right token, until the window passes. Other clients are
// unaffected.
func TestAuthFailures_ThrottledPerClient(t *testing.T) {
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0", Token: strongTestToken, MenuData: &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}})
	now := time.Unix(1_700_000_000, 0)
	srv.authThrottle.now = func() time.Time { return now }
	const attacker = "192.0.2.10:5000"
	for i := 0; i < authFailureLimit; i++ {
		if rr := throttleReq(srv, attacker, fmt.Sprintf("Bearer guess-%d", i)); rr.Code != http.StatusUnauthorized {
			t.Fatalf("guess %d = %d, want 401", i, rr.Code)
		}
	}
	rr := throttleReq(srv, attacker, "Bearer guess-x")
	if rr.Code != http.StatusTooManyRequests {
		t.Fatalf("guess after %d failures = %d, want 429", authFailureLimit, rr.Code)
	}
	if ra, err := strconv.Atoi(rr.Header().Get("Retry-After")); err != nil || ra <= 0 {
		t.Fatalf("Retry-After = %q, want a positive number of seconds", rr.Header().Get("Retry-After"))
	}
	if rr := throttleReq(srv, attacker, "Bearer "+strongTestToken); rr.Code != http.StatusTooManyRequests {
		t.Fatalf("right token during lockout = %d, want 429 (no oracle)", rr.Code)
	}
	if rr := throttleReq(srv, "192.0.2.11:5000", "Bearer "+strongTestToken); rr.Code != http.StatusOK {
		t.Fatalf("other client with the right token = %d, want 200", rr.Code)
	}
	now = now.Add(authFailureWindow + time.Second)
	if rr := throttleReq(srv, attacker, "Bearer "+strongTestToken); rr.Code != http.StatusOK {
		t.Fatalf("right token after the window = %d, want 200", rr.Code)
	}
}

// W-3: the failure table never grows past its cap.
func TestAuthFailures_BoundedMemory(t *testing.T) {
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0", Token: strongTestToken, MenuData: &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}})
	for i := 0; i < authFailureMaxClients+500; i++ {
		throttleReq(srv, fmt.Sprintf("10.%d.%d.%d:1", (i>>16)&0xff, (i>>8)&0xff, i&0xff), "Bearer nope")
	}
	srv.authThrottle.mu.Lock()
	n := len(srv.authThrottle.clients)
	srv.authThrottle.mu.Unlock()
	if n > authFailureMaxClients+1 {
		t.Fatalf("failure table holds %d clients, want <= %d", n, authFailureMaxClients+1)
	}
}

// A wrong (stale) token cookie is cleared, so a browser left with one after
// a token rotation stops resending it and does not keep itself locked out.
func TestAuthFailures_StaleCookieCleared(t *testing.T) {
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0", Token: strongTestToken, MenuData: &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}})
	req := newLocalRequest(http.MethodGet, "/api/menu", nil)
	req.AddCookie(&http.Cookie{Name: tokenCookieName, Value: "old-token"})
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("stale cookie = %d, want 401", rr.Code)
	}
	if sc := rr.Header().Get("Set-Cookie"); !strings.Contains(sc, tokenCookieName+"=;") || !strings.Contains(sc, "Max-Age=0") {
		t.Fatalf("stale cookie not cleared: Set-Cookie %q", sc)
	}
}
