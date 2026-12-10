package web

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/testutil/logassert"
)

// A push subscription endpoint path is a per-device capability URL; a failed
// send must log only the push service host, like the success paths do.
func TestPushSendFailedLogsOnlyEndpointHost(t *testing.T) {
	const endpoint = "https://push.example/wp/SECRET123?auth=SECRET123"
	skipStoredPushSubscriptionCheck(t)
	capture := logassert.NewCapture()
	orig := pushLog
	pushLog = slog.New(capture)
	t.Cleanup(func() { pushLog = orig })

	store := newFakePushStore()
	focused := false
	_ = store.Upsert(context.Background(), pushSubscription{Endpoint: endpoint, ClientFocused: &focused})
	push := &pushService{
		enabled:    true,
		store:      store,
		sender:     &fakePushSender{statusCode: http.StatusInternalServerError, returnError: errors.New("gateway error")},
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
		if strings.Contains(line, "SECRET123") {
			t.Errorf("log record leaks the push endpoint path: %s", line)
		}
		if rec.Message == "push_send_failed" || rec.Message == "push_test_send_failed" {
			seen[rec.Message] = true
			if got := rec.String("endpoint"); got != "push.example" {
				t.Errorf("%s endpoint = %q, want %q", rec.Message, got, "push.example")
			}
		}
	}
	for _, msg := range []string{"push_send_failed", "push_test_send_failed"} {
		if !seen[msg] {
			t.Errorf("no %s record captured", msg)
		}
	}
}

// skipStoredPushSubscriptionCheck turns off the send-time recheck of stored
// subscriptions for one test. The log redaction tests store subscriptions a
// real store would refuse (no keys, userinfo, no scheme) on purpose, to show
// that a failed send to such an entry still logs nothing of its endpoint.
func skipStoredPushSubscriptionCheck(t *testing.T) {
	t.Helper()
	prev := storedPushSubscriptionCheck
	storedPushSubscriptionCheck = func(pushSubscription) error { return nil }
	t.Cleanup(func() { storedPushSubscriptionCheck = prev })
}
