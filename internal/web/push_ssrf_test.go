package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

// W-4: a push endpoint must be an https URL on a public host.
func TestPushSubscriptionValidate_RefusesUnsafeEndpoints(t *testing.T) {
	keys := pushSubscriptionKeys{P256DH: "k1", Auth: "k2"}
	for _, ep := range []string{
		"http://fcm.googleapis.com/fcm/send/x",
		"https://127.0.0.1:18433/internal-admin/hook",
		"https://localhost/x",
		"https://api.localhost/x",
		"https://10.0.0.5/x",
		"https://192.168.1.1/x",
		"https://172.16.0.1/x",
		"https://169.254.169.254/latest/meta-data",
		"https://[::1]/x",
		"https://[fe80::1]/x",
		"https://[fd00::1]/x",
		"https://0.0.0.0/x",
		"https://100.64.0.1/x",
		"https://user:pw@fcm.googleapis.com/x",
		"ftp://fcm.googleapis.com/x",
		"https:///x",
	} {
		if err := (pushSubscription{Endpoint: ep, Keys: keys}).validate(); err == nil {
			t.Errorf("endpoint %q accepted, want refusal", ep)
		}
	}
	for _, ep := range []string{
		"https://fcm.googleapis.com/fcm/send/abc",
		"https://updates.push.services.mozilla.com/wpush/v2/abc",
		"https://web.push.apple.com/QGx",
	} {
		if err := (pushSubscription{Endpoint: ep, Keys: keys}).validate(); err != nil {
			t.Errorf("endpoint %q refused: %v", ep, err)
		}
	}
}

func TestPushSubscribeEndpoint_RefusesLoopbackAndHugeBodies(t *testing.T) {
	srv := NewServer(Config{ListenAddr: "127.0.0.1:0"})
	push := newFakePushService(true)
	srv.push = push

	req := newLocalRequest(http.MethodPost, "/api/push/subscribe", strings.NewReader(`{"endpoint":"http://127.0.0.1:18433/internal-admin/hook","keys":{"p256dh":"a","auth":"b"}}`))
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("loopback endpoint subscribe = %d, want 400", rr.Code)
	}
	if len(push.subs) != 0 {
		t.Fatal("loopback endpoint was saved")
	}

	huge := `{"endpoint":"https://fcm.googleapis.com/x","keys":{"p256dh":"a","auth":"b"},"pad":"` + strings.Repeat("x", 1<<20) + `"}`
	req = newLocalRequest(http.MethodPost, "/api/push/subscribe", strings.NewReader(huge))
	rr = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusBadRequest && rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("1 MiB subscribe body = %d, want 400 or 413", rr.Code)
	}
}

// The dial guard runs on the resolved address, so a public-looking name
// that resolves (or rebinds) to a private address is still refused.
func TestPushHTTPClient_RefusesPrivateAddressAtDial(t *testing.T) {
	var hits atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	defer ts.Close()
	target := strings.Replace(ts.URL, "127.0.0.1", "localhost", 1) + "/hook"
	resp, err := pushHTTPClient.Post(target, "application/octet-stream", strings.NewReader("x"))
	if err == nil {
		_ = resp.Body.Close()
		t.Fatalf("push client reached %s (status %d), want a dial refusal", target, resp.StatusCode)
	}
	if hits.Load() != 0 {
		t.Fatal("the loopback listener received a push request")
	}
}

// Push errors log only the endpoint host: the full URL is a device
// capability.
func TestPushSendFailure_LogsHostOnly(t *testing.T) {
	logging.Shutdown()
	logDir := t.TempDir()
	logging.Init(logging.Config{Debug: true, LogDir: logDir, Level: "debug", Format: "json"})
	defer logging.Shutdown()

	store := newFakePushStore()
	focused := false
	const secretPath = "/fcm/send/device-capability-SECRETPART"
	_ = store.Upsert(context.Background(), pushSubscription{
		Endpoint:      "https://fcm.googleapis.com" + secretPath,
		ClientFocused: &focused,
		Keys:          pushSubscriptionKeys{P256DH: "k1", Auth: "k2"},
	})
	push := &pushService{
		enabled:    true,
		store:      store,
		sender:     &fakePushSender{statusCode: 500, returnError: errors.New(`Post "https://fcm.googleapis.com` + secretPath + `": boom`)},
		lastStatus: make(map[string]string),
	}
	push.sendTestPush(context.Background())
	logging.Shutdown()

	data, err := os.ReadFile(filepath.Join(logDir, "debug.log"))
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	body := string(data)
	if !strings.Contains(body, "push_test_send_failed") {
		t.Fatalf("no push_test_send_failed line; log:\n%s", body)
	}
	if strings.Contains(body, "SECRETPART") {
		t.Fatalf("log carries the full endpoint:\n%s", body)
	}
}

// W-4 (review round 1): IPv6 transition and deprecated ranges that can
// embed or reach private addresses are refused as well.
func TestPublicPushAddr_RefusesTransitionRanges(t *testing.T) {
	for _, a := range []string{
		"2002:c0a8:0101::1", // 6to4 wrapping 192.168.1.1
		"2002:7f00:1::1",    // 6to4 wrapping 127.0.0.1
		"fec0::1",           // site-local (deprecated)
		"64:ff9b:1::a00:5",  // local-use NAT64
	} {
		if publicPushAddr(netip.MustParseAddr(a)) {
			t.Errorf("%s accepted as a public push address", a)
		}
	}
	if !publicPushAddr(netip.MustParseAddr("2607:f8b0:4004:800::200e")) {
		t.Error("a global unicast IPv6 address was refused")
	}
}

// W-4 (review round 2): a subscription saved by an older release, before
// endpoints were validated, is checked again before every send. An unsafe
// one is never sent to and is dropped from the store.
func TestPushSend_RevalidatesStoredSubscriptions(t *testing.T) {
	store := newFakePushStore()
	focused := false
	keys := pushSubscriptionKeys{P256DH: "k1", Auth: "k2"}
	for _, ep := range []string{
		"http://fcm.googleapis.com/fcm/send/plain",
		"https://127.0.0.1:18433/internal-admin/hook",
		"https://169.254.169.254/latest/meta-data",
	} {
		// The fake store, like the file written by an older release, does
		// not validate.
		_ = store.Upsert(context.Background(), pushSubscription{Endpoint: ep, ClientFocused: &focused, Keys: keys})
	}
	const good = "https://fcm.googleapis.com/fcm/send/ok"
	_ = store.Upsert(context.Background(), pushSubscription{Endpoint: good, ClientFocused: &focused, Keys: keys})

	for name, send := range map[string]func(p *pushService){
		"test": func(p *pushService) { p.sendTestPush(context.Background()) },
		"notify": func(p *pushService) {
			p.notifySubscribers(context.Background(), pushTransition{Session: &MenuSession{ID: "s1"}, Status: "waiting"})
		},
	} {
		sender := &recordingPushSender{}
		push := &pushService{enabled: true, store: store, sender: sender, lastStatus: make(map[string]string)}
		send(push)
		if got := sender.endpoints(); len(got) != 1 || got[0] != good {
			t.Fatalf("%s push sent to %v, want only %s", name, got, good)
		}
	}
	subs, _ := store.List(context.Background())
	if len(subs) != 1 || subs[0].Endpoint != good {
		t.Fatalf("unsafe stored subscriptions kept: %+v", subs)
	}
}

type recordingPushSender struct {
	mu   sync.Mutex
	sent []string
}

func (s *recordingPushSender) Send(_ []byte, sub pushSubscription) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, sub.Endpoint)
	return http.StatusCreated, nil
}

func (s *recordingPushSender) endpoints() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.sent...)
}

// W-4 (review round 2): the push client does not follow a redirect to a
// non-https or non-public URL.
func TestPushHTTPClient_RefusesUnsafeRedirect(t *testing.T) {
	if pushHTTPClient.CheckRedirect == nil {
		t.Fatal("push client follows every redirect (no CheckRedirect)")
	}
	for _, target := range []string{
		"http://fcm.googleapis.com/plain",
		"https://127.0.0.1/admin",
		"https://localhost/admin",
	} {
		req, _ := http.NewRequest(http.MethodPost, target, nil)
		via := []*http.Request{httptest.NewRequest(http.MethodPost, "https://fcm.googleapis.com/x", nil)}
		if err := pushHTTPClient.CheckRedirect(req, via); err == nil {
			t.Errorf("redirect to %s allowed", target)
		}
	}
	req, _ := http.NewRequest(http.MethodPost, "https://fcm.googleapis.com/y", nil)
	via := []*http.Request{httptest.NewRequest(http.MethodPost, "https://fcm.googleapis.com/x", nil)}
	if pushHTTPClient.CheckRedirect(req, via) != nil {
		t.Error("a redirect to a public https push URL was refused")
	}
}
