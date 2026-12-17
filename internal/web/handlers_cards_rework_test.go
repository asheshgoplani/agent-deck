package web

import (
	"context"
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
	"time"

	"github.com/asheshgoplani/agent-deck/internal/cards"
)

// Rework 1 regression tests ported from the rev-fable black-box probes
// (probe.py): proxy exposure, wrong-capability throttling, a slow sink that
// outlives the phone connection, and the shared-uid refusal text.

type cardLab struct {
	s   *Server
	key *ecdsa.PrivateKey
	t   *testing.T
}

func newCardLab(t *testing.T, top string, shared bool) *cardLab {
	t.Helper()
	prev := cards.DetectSharedUID
	cards.DetectSharedUID = func() (bool, string) {
		if shared {
			return true, "fixture: TMUX is set"
		}
		return false, ""
	}
	t.Cleanup(func() { cards.DetectSharedUID = prev })
	// Recorded requests have no real connection; the agent runs as another user.
	prevPeer := cards.LookupPeerUID
	cards.LookupPeerUID = func(string, string) (int, error) { return os.Getuid() + 1, nil }
	t.Cleanup(func() { cards.LookupPeerUID = prevPeer })
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "cards.toml")
	cfg := top + fmt.Sprintf("[sessions]\none = \"%x\"\n\n[[templates]]\nid = \"ok\"\nkind = \"approve\"\ntitle = \"OK?\"\nallowed_sessions = [\"one\"]\n", sha256.Sum256([]byte("only-open")))
	if err := os.WriteFile(path, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	desk, err := cards.Load(path, base64.StdEncoding.EncodeToString(pub))
	if err != nil {
		t.Fatal(err)
	}
	s := NewServer(Config{ListenAddr: "127.0.0.1:0", Token: "owner", WebMutations: true, Cards: desk})
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	return &cardLab{s: s, key: key, t: t}
}

func (l *cardLab) do(ctx context.Context, url, body string, header map[string]string) *httptest.ResponseRecorder {
	method := "POST"
	if body == "" {
		method = "GET"
	}
	r := newLocalRequest(method, url, strings.NewReader(body)).WithContext(ctx)
	r.RemoteAddr = "127.0.0.1:3210"
	r.Header.Set("Origin", "http://localhost")
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	l.s.Handler().ServeHTTP(w, r)
	return w
}

func (l *cardLab) agent(body string, header map[string]string) *httptest.ResponseRecorder {
	h := map[string]string{"X-Card-Session": "only-open"}
	for k, v := range header {
		h[k] = v
	}
	return l.do(context.Background(), "/api/card-requests", body, h)
}

func (l *cardLab) inbox() []cards.Card {
	w := l.do(context.Background(), "/api/cards", "", map[string]string{"Authorization": "Bearer owner"})
	var list []cards.Card
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &list) != nil {
		l.t.Fatal(w.Code, w.Body)
	}
	return list
}

func (l *cardLab) sign(body string) string {
	h := sha256.Sum256([]byte(body))
	sig, err := ecdsa.SignASN1(rand.Reader, l.key, h[:])
	if err != nil {
		l.t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(sig)
}

func TestCardRequestRefusedThroughLocalProxy(t *testing.T) {
	l := newCardLab(t, "", false)
	for _, h := range []map[string]string{
		{"X-Forwarded-For": "203.0.113.9"},
		{"Forwarded": "for=203.0.113.9"},
		{"X-Real-Ip": "203.0.113.9"},
	} {
		if w := l.agent(`{"action":"list"}`, h); w.Code != http.StatusForbidden {
			t.Fatalf("proxied agent request served (%v): %d %s", h, w.Code, w.Body)
		}
	}
	if w := l.agent(`{"action":"list"}`, nil); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
}

func TestCardRequestWrongCapabilityThrottled(t *testing.T) {
	l := newCardLab(t, "", false)
	codes := map[int]int{}
	for i := range 40 {
		w := l.agent(`{"action":"list"}`, map[string]string{"X-Card-Session": fmt.Sprintf("wrong-%d", i)})
		codes[w.Code]++
	}
	if codes[http.StatusTooManyRequests] == 0 || codes[http.StatusBadRequest] > 10 {
		t.Fatalf("wrong capabilities not throttled: %v", codes)
	}
	if w := l.agent(`{"action":"list"}`, nil); w.Code != 200 {
		t.Fatal("valid capability throttled", w.Code)
	}
}

func TestCardSharedUIDRefusalReachesAgent(t *testing.T) {
	l := newCardLab(t, "", true)
	w := l.agent(`{"action":"open","type":"secret","sink":"keychain","title":"New login","timeout":60000000000}`, nil)
	if w.Code != http.StatusBadRequest || !strings.HasPrefix(w.Body.String(), "secret cards refused:") || !strings.Contains(w.Body.String(), "docs/cards.md#separate-account") {
		t.Fatalf("refusal text lost: %d %q", w.Code, w.Body)
	}
	if w := l.agent(`{"action":"open","type":"ok","timeout":60000000000}`, nil); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	if w := l.agent(`{"action":"open","type":"approve","title":"x","timeout":60000000000}`, nil); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	got := map[string]string{}
	for _, c := range l.inbox() {
		got[c.Title] = c.Template
	}
	if got["OK?"] != "ok" || got["x"] != "" {
		t.Fatalf("template label: %v", got)
	}
}

// The phone gives up after its own timeout. The helper must still finish.
func TestCardSlowSinkSurvivesDisconnect(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "written")
	bw := "#!/bin/sh\n/bin/cat >/dev/null\n/bin/sleep 1\n: > " + marker + "\n"
	if err := os.WriteFile(filepath.Join(dir, "bw"), []byte(bw), 0700); err != nil {
		t.Fatal(err)
	}
	session := filepath.Join(dir, "bw-session")
	if err := os.WriteFile(session, []byte("fixture-session\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)
	l := newCardLab(t, fmt.Sprintf("bitwarden_session_file = %q\n", session), false)
	if w := l.agent(`{"action":"open","type":"secret","sink":"bitwarden","title":"Slow","timeout":60000000000}`, nil); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	c := l.inbox()[0]
	body := fmt.Sprintf(`{"id":%q,"nonce":%q,"state":"approved","secret":"dmFsdWU="}`, c.ID, c.Nonce)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	w := l.do(ctx, "/api/cards", body, map[string]string{"Authorization": "Bearer owner", "X-Card-Signature": l.sign(body)})
	if _, err := os.Stat(marker); err != nil || w.Code != http.StatusNoContent {
		t.Fatalf("slow sink killed by client disconnect: %d, %v", w.Code, err)
	}
	res := l.agent(fmt.Sprintf(`{"action":"status","id":%q}`, c.ID), nil)
	if !strings.Contains(res.Body.String(), `"state":"approved"`) {
		t.Fatal(res.Body)
	}
}
