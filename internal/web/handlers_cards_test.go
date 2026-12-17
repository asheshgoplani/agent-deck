package web

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/cards"
)

func TestCardRoutes(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "cards.toml")
	if err := os.WriteFile(path, fmt.Appendf(nil, "[sessions]\none = \"%x\"\n", sha256.Sum256([]byte("only-open"))), 0600); err != nil {
		t.Fatal(err)
	}
	desk, err := cards.Load(path, base64.StdEncoding.EncodeToString(pub))
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(Config{ListenAddr: "127.0.0.1:0", Token: "owner", WebMutations: true, Cards: desk})
	defer s.Shutdown(t.Context())
	request := func(url, body, bearer, session, sig string, want int) string {
		t.Helper()
		method := "POST"
		if body == "" {
			method = "GET"
		}
		r := newLocalRequest(method, url, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:3210"
		r.Header.Set("Origin", "http://localhost")
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		if session == "cookie" {
			r.AddCookie(&http.Cookie{Name: tokenCookieName, Value: "owner"})
		}
		r.Header.Set("X-Card-Session", session)
		r.Header.Set("X-Card-Signature", sig)
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: got %d want %d: %s", url, w.Code, want, w.Body)
		}
		return w.Body.String()
	}
	const owner = "/api/cards"
	const agent = "/api/card-requests"
	const open = `{"action":"open","type":"approve","title":"<a>Hello</a>","timeout":60000000000}`
	request(agent, open, "owner", "", "", 400)
	out := request(agent, open, "", "only-open", "", 200)
	if strings.Contains(out, "nonce") {
		t.Fatal("nonce in agent response")
	}
	request(owner, "", "", "cookie", "", 401)
	request(owner, "", "", "only-open", "", 401)
	inbox := request(owner, "", "owner", "", "", 200)
	var list []cards.Card
	if strings.Contains(inbox, "<a>") || json.Unmarshal([]byte(inbox), &list) != nil || len(list) != 1 {
		t.Fatal(inbox)
	}
	body := fmt.Sprintf(`{"id":%q,"nonce":%q,"state":"approved","reason":"ok"}`, list[0].ID, list[0].Nonce)
	request(agent, body, "", "only-open", "", 400)
	request(owner, body, "owner", "", "", 403)
	h := sha256.Sum256([]byte(body))
	sig, err := ecdsa.SignASN1(rand.Reader, key, h[:])
	if err != nil {
		t.Fatal(err)
	}
	signature := base64.StdEncoding.EncodeToString(sig)
	request(owner, body, "owner", "", signature, 204)
	request(owner, body, "owner", "", signature, 409)
	got := request(agent, `{"action":"list"}`, "", "only-open", "", 200)
	if !strings.Contains(got, `"reason":"ok"`) {
		t.Fatal(got)
	}
}
