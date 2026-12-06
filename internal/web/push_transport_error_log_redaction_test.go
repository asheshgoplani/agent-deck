package web

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"net/url"
	"strings"
	"testing"

	webpush "github.com/SherClockHolmes/webpush-go"
	"github.com/asheshgoplani/agent-deck/internal/testutil/logassert"
)

// TestPushSendFailedRedactsTransportErrorURL drives the real VAPID sender at a
// closed localhost port, so the HTTP client returns a genuine *url.Error whose
// message carries the request URL. Neither failure log may repeat the
// endpoint's userinfo, path token or query.
func TestPushSendFailedRedactsTransportErrorURL(t *testing.T) {
	const endpoint = "https://user:PWSECRET@127.0.0.1:1/wp/SECRET123?auth=SECRET123"
	// The send-time endpoint check and the dial guard would refuse this
	// loopback endpoint before any connection; let it through so the HTTP
	// client fails with a real connection error.
	skipStoredPushSubscriptionCheck(t)
	prevAllowed := pushDialAllowed
	pushDialAllowed = func(netip.Addr) bool { return true }
	t.Cleanup(func() { pushDialAllowed = prevAllowed })
	capture := logassert.NewCapture()
	orig := pushLog
	pushLog = slog.New(capture)
	t.Cleanup(func() { pushLog = orig })

	priv, pub, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	focused := false
	store := newFakePushStore()
	_ = store.Upsert(context.Background(), pushSubscription{
		Endpoint: endpoint,
		Keys: pushSubscriptionKeys{
			P256DH: base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()),
			Auth:   base64.RawURLEncoding.EncodeToString(auth),
		},
		ClientFocused: &focused,
	})
	push := &pushService{
		enabled:    true,
		store:      store,
		sender:     &vapidPushSender{subject: "mailto:test@example.invalid", publicKey: pub, privateKey: priv},
		lastStatus: make(map[string]string),
	}

	push.notifySubscribers(context.Background(), pushTransition{Session: &MenuSession{ID: "sess-1"}, Status: "waiting"})
	push.sendTestPush(context.Background())

	seen := map[string]bool{}
	for _, rec := range capture.Records() {
		line := rec.Message
		for k, v := range rec.Attrs {
			line += " " + k + "=" + fmt.Sprint(v)
		}
		if strings.Contains(line, "SECRET123") || strings.Contains(line, "PWSECRET") {
			t.Errorf("log record leaks the push endpoint: %s", line)
		}
		if rec.Message == "push_send_failed" || rec.Message == "push_test_send_failed" {
			seen[rec.Message] = true
			if got := rec.String("endpoint"); got != "127.0.0.1:1" {
				t.Errorf("%s endpoint = %q, want the host only", rec.Message, got)
			}
			if got := rec.String("error"); !strings.Contains(got, "class=url_error") || !strings.Contains(got, "connection_refused") {
				t.Errorf("%s error = %q, want the transport error classes", rec.Message, got)
			}
		}
	}
	for _, msg := range []string{"push_send_failed", "push_test_send_failed"} {
		if !seen[msg] {
			t.Errorf("no %s record captured", msg)
		}
	}
}

func TestPushErrorForLog_WrappedURLError(t *testing.T) {
	const endpoint = "https://user:PWSECRET@push.example:8443/wp/SECRET123?auth=SECRET123#frag"
	err := fmt.Errorf("send: %w", &url.Error{Op: "Post", URL: endpoint, Err: errors.New("connection reset")})

	got := pushErrorForLog(err, 0)
	if strings.Contains(got, "SECRET123") || strings.Contains(got, "PWSECRET") {
		t.Fatalf("pushErrorForLog leaked the endpoint: %q", got)
	}
	// Only the status, the error classes and the allow-listed op are logged.
	want := `push send failed: status=none class=url_error url_op=Post`
	if got != want {
		t.Fatalf("pushErrorForLog = %q, want %q", got, want)
	}
	if got := pushErrorForLog(errors.New("push gateway status 500"), 500); got != "push send failed: status=500 class=other" {
		t.Fatalf("plain error changed: %q", got)
	}
}
