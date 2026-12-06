package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

const strongTestToken = "f3c9a1d07b5e42c8a6d19e0b7c3f5a28"

// weakNoticeReq sends GET /api/menu from remote with an optional
// X-Forwarded-For and bearer.
func weakNoticeReq(srv *Server, remote, xff, bearer string) *httptest.ResponseRecorder {
	req := newLocalRequest(http.MethodGet, "/api/menu", nil)
	req.RemoteAddr = remote
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	return rr
}

// A weak owner token is accepted on a loopback bind, but once a request
// comes through a local proxy (Tailscale Serve or Funnel) the server says
// so: WeakOwnerTokenProxied drives the /connect notice. Direct loopback
// use, a remote peer's own X-Forwarded-For and a strong token do not. The
// note never changes a response.
func TestWeakOwnerTokenProxied(t *testing.T) {
	newSrv := func(token string) *Server {
		return NewServer(Config{ListenAddr: "127.0.0.1:0", Token: token, MenuData: &fakeMenuDataLoader{snapshot: &MenuSnapshot{}}})
	}
	weak := newSrv("owner-secret")
	if !weak.WeakOwnerToken() {
		t.Fatal("owner-secret not reported weak")
	}
	if rr := weakNoticeReq(weak, "127.0.0.1:50000", "", "owner-secret"); rr.Code != http.StatusOK {
		t.Fatalf("direct loopback = %d, want 200", rr.Code)
	}
	if rr := weakNoticeReq(weak, "192.0.2.5:5000", "100.64.0.5", "owner-secret"); rr.Code != http.StatusOK {
		t.Fatalf("remote peer = %d, want 200", rr.Code)
	}
	if weak.WeakOwnerTokenProxied() {
		t.Fatal("direct or remote use reported as proxied")
	}
	if rr := weakNoticeReq(weak, "127.0.0.1:41000", "100.64.0.5", "owner-secret"); rr.Code != http.StatusOK {
		t.Fatalf("through the proxy = %d, want 200 (warned, not refused)", rr.Code)
	}
	if rr := weakNoticeReq(weak, "127.0.0.1:41000", "100.64.0.5", "wrong"); rr.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token through the proxy = %d, want 401 (unchanged auth)", rr.Code)
	}
	if !weak.WeakOwnerTokenProxied() {
		t.Fatal("weak token through a proxy not reported")
	}

	strong := newSrv(strongTestToken)
	weakNoticeReq(strong, "127.0.0.1:41000", "100.64.0.5", strongTestToken)
	if strong.WeakOwnerToken() || strong.WeakOwnerTokenProxied() {
		t.Fatal("strong token reported weak")
	}
}
