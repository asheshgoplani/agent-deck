package web

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/testutil/logassert"
)

// An endpoint that does not parse as an absolute URL with a host must not be
// logged in any part: it is replaced by a fixed placeholder.
func TestEndpointForLog_MalformedEndpointHidesEverything(t *testing.T) {
	for _, in := range []string{
		"push.example/wp/SECRET123",
		"SECRET123",
		"user:SECRET123@push.example/wp",
		"://push.example/wp/SECRET123",
		"https://push.example/wp/\nSECRET123",
		"  /wp/SECRET123?auth=SECRET123  ",
	} {
		got := endpointForLog(in)
		if strings.Contains(got, "SECRET123") || got != logging.RedactedURL {
			t.Errorf("endpointForLog(%q) = %q, want %q", in, got, logging.RedactedURL)
		}
	}
	if got := endpointForLog("https://push.example:8443/wp/SECRET123?auth=SECRET123"); got != "push.example:8443" {
		t.Errorf("endpointForLog(valid) = %q, want %q", got, "push.example:8443")
	}
}

// The skip and failure log lines for a subscription stored with a malformed
// endpoint must not carry any part of it, in the endpoint or error attribute.
func TestPushLogsHideMalformedEndpoint(t *testing.T) {
	const endpoint = "push.example/wp/SECRET123?auth=SECRET123"
	skipStoredPushSubscriptionCheck(t)
	capture := logassert.NewCapture()
	orig := pushLog
	pushLog = slog.New(capture)
	t.Cleanup(func() { pushLog = orig })

	store := newFakePushStore()
	unfocused, focused := false, true
	_ = store.Upsert(context.Background(), pushSubscription{Endpoint: endpoint, ClientFocused: &unfocused})
	push := &pushService{
		enabled: true,
		store:   store,
		sender: &fakePushSender{
			statusCode:  http.StatusBadRequest,
			returnError: errors.New("send to " + endpoint + " rejected"),
		},
		lastStatus: make(map[string]string),
	}
	push.notifySubscribers(context.Background(), pushTransition{Session: &MenuSession{ID: "sess-1"}, Status: "waiting"})
	push.sendTestPush(context.Background())

	_ = store.Upsert(context.Background(), pushSubscription{Endpoint: endpoint, ClientFocused: &focused})
	push.notifySubscribers(context.Background(), pushTransition{Session: &MenuSession{ID: "sess-1"}, Status: "running"})

	seen := map[string]bool{}
	for _, rec := range capture.Records() {
		line := rec.Message
		for k, v := range rec.Attrs {
			line += " " + k + "=" + fmt.Sprint(v)
		}
		if strings.Contains(line, "SECRET123") || strings.Contains(line, "/wp") {
			t.Errorf("log record leaks the malformed push endpoint: %s", line)
		}
		switch rec.Message {
		case "push_send_failed", "push_test_send_failed", "push_skipped":
			seen[rec.Message] = true
			if got := rec.String("endpoint"); got != logging.RedactedURL {
				t.Errorf("%s endpoint = %q, want %q", rec.Message, got, logging.RedactedURL)
			}
		}
	}
	for _, msg := range []string{"push_send_failed", "push_test_send_failed", "push_skipped"} {
		if !seen[msg] {
			t.Errorf("no %s record captured", msg)
		}
	}
}
