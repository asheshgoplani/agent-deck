package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Codex round 3 (W-3): a request that carries the right owner token in one
// slot must not hide a wrong guess in another slot. Every presented owner
// credential that does not match counts as a failure, so a client cannot keep
// guessing in ?token= (or a cookie, or the bearer) for free.
func TestAuthFailures_ValidCredentialDoesNotMaskWrongGuess(t *testing.T) {
	type slots struct {
		bearer, query string
		cookies       []string
	}
	for _, tc := range []struct {
		name  string
		build func(guess string) slots
	}{
		{"valid bearer, wrong ?token=", func(g string) slots { return slots{bearer: strongTestToken, query: g} }},
		{"valid ?token=, wrong bearer", func(g string) slots { return slots{bearer: g, query: strongTestToken} }},
		{"valid cookie, wrong ?token=", func(g string) slots { return slots{query: g, cookies: []string{strongTestToken}} }},
		{"valid bearer, wrong cookie", func(g string) slots { return slots{bearer: strongTestToken, cookies: []string{g}} }},
		{"valid cookie, wrong cookie", func(g string) slots { return slots{cookies: []string{strongTestToken, g}} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := NewServer(Config{ListenAddr: "127.0.0.1:0", Token: strongTestToken, MenuData: &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}})
			now := time.Unix(1_700_000_000, 0)
			srv.authThrottle.now = func() time.Time { return now }
			send := func(s slots) *httptest.ResponseRecorder {
				path := "/api/menu"
				if s.query != "" {
					path += "?token=" + s.query
				}
				req := newLocalRequest(http.MethodGet, path, nil)
				req.RemoteAddr = "192.0.2.40:5000"
				if s.bearer != "" {
					req.Header.Set("Authorization", "Bearer "+s.bearer)
				}
				for _, c := range s.cookies {
					req.AddCookie(&http.Cookie{Name: tokenCookieName, Value: c})
				}
				rr := httptest.NewRecorder()
				srv.Handler().ServeHTTP(rr, req)
				return rr
			}
			for i := 0; i < authFailureLimit; i++ {
				send(tc.build(fmt.Sprintf("guess-%d", i)))
			}
			if rr := send(slots{bearer: strongTestToken}); rr.Code != http.StatusTooManyRequests {
				t.Fatalf("after %d masked wrong guesses the client is not throttled: right bearer = %d, want 429", authFailureLimit, rr.Code)
			}
		})
	}
}

// The tightening must not lock out a normal client: the right token in
// every slot it uses is never a failure.
func TestAuthFailures_ValidInEverySlotNotCounted(t *testing.T) {
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0", Token: strongTestToken, MenuData: &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}})
	for i := 0; i < 3*authFailureLimit; i++ {
		req := newLocalRequest(http.MethodGet, "/api/menu?token="+strongTestToken, nil)
		req.RemoteAddr = "192.0.2.41:5000"
		req.Header.Set("Authorization", "Bearer "+strongTestToken)
		req.AddCookie(&http.Cookie{Name: tokenCookieName, Value: strongTestToken})
		rr := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rr, req)
		if rr.Code != http.StatusOK {
			t.Fatalf("request %d with the right token everywhere = %d, want 200", i, rr.Code)
		}
	}
}
