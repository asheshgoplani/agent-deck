package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
