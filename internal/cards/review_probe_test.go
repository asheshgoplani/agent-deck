package cards

// Ported from the rev-claude security review probes (review-probe_test.go.txt),
// adapted to the rework-1 API. They are regression tests now.

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func probeBody(t *testing.T, v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestReviewProbeForgeAndReplay(t *testing.T) {
	d, key := testDesk(t)
	c := openTest(t, d, Request{Type: "approve", Title: "Deploy?"})
	ok := probeBody(t, map[string]string{"id": c.ID, "nonce": c.Nonce, "state": "approved"})

	// 1. no / garbage / foreign-key signature
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	for name, sig := range map[string]string{"empty": "", "garbage": "AAAA", "otherkey": sign(t, other, ok)} {
		if err := d.Answer(context.Background(), ok, sig); !errors.Is(err, ErrDenied) {
			t.Errorf("%s signature accepted: %v", name, err)
		}
	}
	// 2. body tampered after signing (whitespace)
	sig := sign(t, key, ok)
	if err := d.Answer(context.Background(), append(ok, ' '), sig); err == nil {
		t.Error("tampered body accepted")
	}
	// 3. wrong nonce, correct signature
	bad := probeBody(t, map[string]string{"id": c.ID, "nonce": "x" + c.Nonce, "state": "approved"})
	if err := d.Answer(context.Background(), bad, sign(t, key, bad)); err == nil {
		t.Error("wrong nonce accepted")
	}
	// 4. unknown field / trailing JSON
	extra := []byte(`{"id":"` + c.ID + `","nonce":"` + c.Nonce + `","state":"approved","session":"bob"}`)
	if err := d.Answer(context.Background(), extra, sign(t, key, extra)); err == nil {
		t.Error("unknown field accepted")
	}
	trail := append(append([]byte{}, ok...), []byte(`{}`)...)
	if err := d.Answer(context.Background(), trail, sign(t, key, trail)); err == nil {
		t.Error("trailing JSON accepted")
	}
	// 5. first valid answer works, replay refused, flip refused
	if err := d.Answer(context.Background(), ok, sig); err != nil {
		t.Fatalf("valid answer refused: %v", err)
	}
	if err := d.Answer(context.Background(), ok, sig); err == nil {
		t.Error("replay accepted")
	}
	deny := probeBody(t, map[string]string{"id": c.ID, "nonce": c.Nonce, "state": "denied"})
	if err := d.Answer(context.Background(), deny, sign(t, key, deny)); err == nil {
		t.Error("second decision accepted")
	}
	// 6. agent cannot cancel after answer, other session cannot see/cancel
	if _, err := d.Do("bob-token", Request{Action: "status", ID: c.ID}); err == nil {
		t.Error("bob read alice's card")
	}
	if _, err := d.Do("bob-token", Request{Action: "cancel", ID: c.ID}); err == nil {
		t.Error("bob cancelled alice's card")
	}
	// 7. Do has no answer action
	for _, a := range []string{"answer", "approve", "approved", "resolve"} {
		if _, err := d.Do("alice-token", Request{Action: a, ID: c.ID}); err == nil {
			t.Errorf("Do accepted action %q", a)
		}
	}
}

func TestReviewProbeExpiry(t *testing.T) {
	d, key := testDesk(t)
	out, err := d.Do("alice-token", Request{Action: "open", Type: "approve", Title: "x", Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	id := out.(Result).ID
	nonce := d.Inbox()[0].Nonce
	time.Sleep(1100 * time.Millisecond)
	b := probeBody(t, map[string]string{"id": id, "nonce": nonce, "state": "approved"})
	if err := d.Answer(context.Background(), b, sign(t, key, b)); err == nil {
		t.Error("expired card answered")
	}
}

func TestReviewProbeSecretFailClosedAndShape(t *testing.T) {
	d, key := testDesk(t)
	var calls atomic.Int32
	d.store = func(_ context.Context, sink, account, label string, v []byte) (string, error) {
		calls.Add(1)
		return "", ErrSink
	}
	c := openTest(t, d, Request{Type: "secret", Title: "New login", Sink: "bitwarden"})
	// approved without secret refused
	b := probeBody(t, map[string]string{"id": c.ID, "nonce": c.Nonce, "state": "approved"})
	if err := d.Answer(context.Background(), b, sign(t, key, b)); err == nil {
		t.Error("secret card approved without secret")
	}
	// secret + choice refused
	b = probeBody(t, map[string]any{"id": c.ID, "nonce": c.Nonce, "state": "approved", "choice": "x", "secret": []byte("pw")})
	if err := d.Answer(context.Background(), b, sign(t, key, b)); err == nil {
		t.Error("secret+choice accepted")
	}
	b = probeBody(t, map[string]any{"id": c.ID, "nonce": c.Nonce, "state": "approved", "secret": []byte("hunter2-marker")})
	if err := d.Answer(context.Background(), b, sign(t, key, b)); !errors.Is(err, ErrSink) {
		t.Fatalf("want ErrSink, got %v", err)
	}
	out, _ := d.Do("alice-token", Request{Action: "status", ID: c.ID})
	r := out.(Result)
	js, _ := json.Marshal(r)
	if r.State != "cancelled" || r.SecretRef != "" || containsMarker(js) {
		t.Errorf("not fail-closed: %s", js)
	}
	// retry of same signed answer after failure refused (no second write)
	if err := d.Answer(context.Background(), b, sign(t, key, b)); err == nil || calls.Load() != 1 {
		t.Errorf("retry after sink failure: err=%v calls=%d", err, calls.Load())
	}
	// unknown sink refused at open
	if _, err := d.Do("alice-token", Request{Action: "open", Type: "secret", Title: "x", Sink: "exec", Timeout: time.Minute}); err == nil {
		t.Error("unknown sink accepted")
	}
}

func containsMarker(b []byte) bool {
	return json.Valid(b) && (string(b) != "" && (contains(b, "hunter2") || contains(b, "aHVudGVy")))
}
func contains(b []byte, s string) bool {
	return len(s) > 0 && string(b) != "" && indexOf(string(b), s) >= 0
}
func indexOf(h, n string) int {
	for i := 0; i+len(n) <= len(h); i++ {
		if h[i:i+len(n)] == n {
			return i
		}
	}
	return -1
}

// Template allowlist vs built-in kinds: bob is not allowed "publish" but can
// produce an identical-looking card with a built-in approve.
func TestReviewProbeTemplateAllowlistBypassByBuiltin(t *testing.T) {
	d, _ := testDesk(t)
	if _, err := d.Do("bob-token", Request{Action: "open", Type: "publish", Fields: map[string]string{"project": "web"}, Timeout: time.Minute}); !errors.Is(err, ErrDenied) {
		t.Fatalf("template allowlist not enforced: %v", err)
	}
	if _, err := d.Do("bob-token", Request{Action: "open", Type: "approve", Title: "Publish web?", Timeout: time.Minute}); err != nil {
		t.Fatalf("builtin refused: %v", err)
	}
	// Rework 1: the phone can now tell the two apart. A built-in card carries
	// no template id; only a template card does.
	for _, c := range d.Inbox() {
		if c.Template != "" {
			t.Fatalf("built-in card labelled as template %q", c.Template)
		}
	}
}

func TestReviewProbeRateLimit(t *testing.T) {
	d, _ := testDesk(t)
	n := 0
	for i := 0; i < 20; i++ {
		if _, err := d.Do("alice-token", Request{Action: "open", Type: "approve", Title: "x", Timeout: time.Minute}); err == nil {
			n++
		}
	}
	if n != 6 {
		t.Errorf("burst allowed %d opens, want 6", n)
	}
	// bob unaffected
	if _, err := d.Do("bob-token", Request{Action: "open", Type: "approve", Title: "x", Timeout: time.Minute}); err != nil {
		t.Errorf("bob blocked by alice: %v", err)
	}
}

func TestReviewProbeTextValidation(t *testing.T) {
	d, _ := testDesk(t)
	for name, title := range map[string]string{
		"rlo":   "Approve \u202egnp.exe",
		"nul":   "a\x00b",
		"esc":   "\x1b[31mred",
		"nl":    "line1\nline2",
		"zwj":   "a\u200db",
		"long":  strings.Repeat("a", 201),
		"blank": "   ",
	} {
		if _, err := d.Do("bob-token", Request{Action: "open", Type: "approve", Title: title, Timeout: time.Minute}); err == nil {
			t.Errorf("title %s accepted", name)
		}
	}
}
