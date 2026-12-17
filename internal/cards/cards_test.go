package cards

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
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testDesk(t *testing.T) (*Desk, *ecdsa.PrivateKey) {
	t.Helper()
	return testDeskConfig(t, "", "")
}

// testDeskConfig adds top-level keys (before any table) and extra tables. The
// desk never probes the host: it starts on a fake, separate-account desk.
func testDeskConfig(t *testing.T, top, tables string) (*Desk, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "cards.toml")
	config := top + fmt.Sprintf(`
[sessions]
alice="%x"
bob="%x"

[[templates]]
id="publish"
title="Publish {project}?"
fields=["project"]
kind="approve"
allowed_sessions=["alice"]
`, sha256.Sum256([]byte("alice-token")), sha256.Sum256([]byte("bob-token"))) + tables
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	d, err := Load(path, base64.StdEncoding.EncodeToString(pub))
	if err != nil {
		t.Fatal(err)
	}
	d.probe = func() (bool, string) { return false, "" }
	// Requests come from an agent account other than the service's.
	d.peerUID = func(string, string) (int, error) { return os.Getuid() + 1, nil }
	return d, key
}

func sign(t *testing.T, k *ecdsa.PrivateKey, b []byte) string {
	t.Helper()
	h := sha256.Sum256(b)
	sig, err := ecdsa.SignASN1(rand.Reader, k, h[:])
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(sig)
}

func openTest(t *testing.T, d *Desk, r Request) Card {
	t.Helper()
	r.Action = "open"
	r.Timeout = time.Minute
	out, err := d.Do("alice-token", r)
	if err != nil {
		t.Fatal(err)
	}
	result := out.(Result)
	if result.State != "pending" {
		t.Fatal(result)
	}
	for _, c := range d.Inbox() {
		if c.ID == result.ID {
			return c
		}
	}
	t.Fatal("missing card")
	return Card{}
}

func TestOwnerOnly(t *testing.T) {
	d, k := testDesk(t)
	r := Request{Action: "open", Type: "publish", Fields: map[string]string{"project": "docs"}, Timeout: time.Minute}
	for _, tok := range []string{"", "bob-token", "unknown"} {
		if _, err := d.Do(tok, r); err == nil {
			t.Fatal("untrusted request accepted")
		}
	}
	c := openTest(t, d, r)
	if c.Title != "Publish docs?" || c.SessionID != "alice" {
		t.Fatal(c)
	}
	for _, a := range []string{"answer", "approve", "cancel", "status"} {
		if _, err := d.Do("bob-token", Request{Action: a, ID: c.ID}); err == nil {
			t.Fatal(a)
		}
	}
	b, _ := json.Marshal(answer{ID: c.ID, Nonce: c.Nonce, State: "approved"})
	sig := sign(t, k, b)
	_, other := testDesk(t)
	if d.Answer(context.Background(), b, sign(t, other, b)) == nil || d.Answer(context.Background(), append(b, ' '), sig) == nil {
		t.Fatal("unsigned answer")
	}
	wrong, _ := json.Marshal(answer{ID: c.ID, Nonce: c.ID, State: "approved"})
	if d.Answer(context.Background(), wrong, sign(t, k, wrong)) == nil {
		t.Fatal("nonce ignored")
	}
	var won atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if d.Answer(context.Background(), b, sig) == nil {
				won.Add(1)
			}
		})
	}
	wg.Wait()
	if won.Load() != 1 || len(d.Inbox()) != 0 {
		t.Fatal("single use")
	}
	out, err := d.Do("alice-token", Request{Action: "status", ID: c.ID})
	if err != nil || out.(Result).State != "approved" {
		t.Fatal(out, err)
	}
}

func TestSecretFailureConsumesCard(t *testing.T) {
	d, k := testDesk(t)
	c := openTest(t, d, Request{Type: "secret", Sink: "bitwarden", Title: "Test"})
	d.store = func(_ context.Context, s, account, label string, value []byte) (string, error) {
		if string(value) != "fixture" || s != c.Sink || account != "card-"+c.ID || label != c.Name {
			t.Error("wrong sink input")
		}
		return "", fmt.Errorf("fixture")
	}
	b, _ := json.Marshal(answer{ID: c.ID, Nonce: c.Nonce, State: "approved", Secret: []byte("fixture")})
	sig := sign(t, k, b)
	for range 2 {
		if err := d.Answer(context.Background(), b, sig); err == nil || strings.Contains(err.Error(), "fixture") {
			t.Fatal("failure must be opaque")
		}
	}
	out, err := d.Do("alice-token", Request{Action: "status", ID: c.ID})
	if err != nil || out.(Result).State != "cancelled" || out.(Result).Error == "" {
		t.Fatal(out, err)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "fixture") || strings.Contains(string(raw), c.Nonce) {
		t.Fatal("private data returned")
	}
}

func TestOpenValidationAndLimits(t *testing.T) {
	for _, r := range []Request{
		{Type: "secret", Sink: "other", Title: "x"},
		{Type: "approve", Title: "\x1b[31m"},
		{Type: "approve", Title: strings.Repeat("x", 201)},
		{Type: "approve", Title: "x", Detail: "\u202edirection"},
		{Type: "pick-one", Title: "x", Options: []string{"A", "A"}},
		{Type: "publish", Title: "override", Fields: map[string]string{"project": "docs"}},
	} {
		d, _ := testDesk(t)
		r.Action = "open"
		r.Timeout = time.Minute
		if _, err := d.Do("alice-token", r); err == nil {
			t.Error(r)
		}
	}
	d, _ := testDesk(t)
	r := Request{Action: "open", Type: "approve", Title: "ok", Timeout: time.Minute}
	for range 6 {
		openTest(t, d, r)
	}
	if _, err := d.Do("alice-token", r); err != errRate {
		t.Fatal(err)
	}
	if _, err := d.Do("bob-token", r); err != nil {
		t.Fatal(err)
	}
}

func TestChoiceAndClosed(t *testing.T) {
	for _, state := range []string{"expired", "cancelled", "approved", "denied"} {
		d, k := testDesk(t)
		c := openTest(t, d, Request{Type: "pick-one", Title: "Color?", Options: []string{"red", "blue"}})
		a := answer{ID: c.ID, Nonce: c.Nonce, State: "approved", Choice: "green"}
		send := func() error { b, _ := json.Marshal(a); return d.Answer(t.Context(), b, sign(t, k, b)) }
		if send() == nil {
			t.Fatal("unlisted option")
		}
		a.Choice = "blue"
		switch state {
		case "expired":
			d.entries[c.ID].card.ExpiresAt = time.Now()
		case "cancelled":
			if _, err := d.Do("alice-token", Request{Action: "cancel", ID: c.ID}); err != nil {
				t.Fatal(err)
			}
		case "denied":
			a.State = "denied"
			a.Choice = ""
		}
		err := send()
		if (err == nil) != (state == "approved" || state == "denied") {
			t.Fatal(state, err)
		}
		out, err := d.Do("alice-token", Request{Action: "status", ID: c.ID})
		if err != nil || out.(Result).State != state || state == "approved" && out.(Result).Choice != "blue" {
			t.Fatal(out, err)
		}
	}
}
