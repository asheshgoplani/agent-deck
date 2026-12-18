package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/cards"
)

// Rework 2: over a real loopback connection the service looks up which unix
// user owns the asking socket. Here the test process is both the agent and
// the service, so secret cards are refused even though the host probe says
// the desk is separate. Approve cards still open.
func TestCardSecretRefusedForSameUIDPeerOverTCP(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("peer lookup reads /proc/net/tcp")
	}
	real := cards.LookupPeerUID
	l := newCardLab(t, "", false)
	cards.LookupPeerUID = real
	srv := httptest.NewServer(l.s.Handler())
	defer srv.Close()
	post := func(body string) (int, string) {
		req, err := http.NewRequest("POST", srv.URL+"/api/card-requests", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Card-Session", "only-open")
		req.Header.Set("Origin", srv.URL)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	for _, sink := range []string{"keychain", "bitwarden"} {
		code, body := post(`{"action":"open","type":"secret","sink":"` + sink + `","title":"x","timeout":60000000000}`)
		if code != http.StatusBadRequest || !strings.Contains(body, "secret cards refused") || !strings.Contains(body, "asked") {
			t.Fatalf("%s secret card from a same-uid peer: %d %s", sink, code, body)
		}
	}
	if code, body := post(`{"action":"open","type":"approve","title":"x","timeout":60000000000}`); code != http.StatusOK {
		t.Fatalf("approve from a same-uid peer: %d %s", code, body)
	}
}
