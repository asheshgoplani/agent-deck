package web

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/testutil/logassert"
)

const failClosedEndpoint = "https://user:PWSECRET@push.example:8443/wp/SECRET123?auth=SECRET123"

// assertWithheld checks that got is the fixed send-error message with no part
// of the endpoint in any case.
func assertWithheld(t *testing.T, name, got string) {
	t.Helper()
	low := strings.ToLower(got)
	for _, bad := range []string{"secret", "/wp", "auth=", "://", "%2f", "%3a", "user:"} {
		if strings.Contains(low, bad) {
			t.Errorf("%s: pushErrorForLog leaked %q: %q", name, bad, got)
		}
	}
	if !strings.HasPrefix(got, "push send failed: status=") || strings.Contains(low, "push.example") {
		t.Errorf("%s: pushErrorForLog = %q, want the fixed send-error message", name, got)
	}
}

// A *url.Error anywhere in a %w chain, with a nested *net.OpError whose text
// repeats the URL, is never partly cleaned: only the error classes and the
// allow-listed op names are logged.
func TestPushErrorForLog_FailsClosedOnWrappedURLError(t *testing.T) {
	opErr := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("lookup " + failClosedEndpoint + ": no such host")}
	cases := map[string]error{
		"url.Error":                 &url.Error{Op: "Post", URL: failClosedEndpoint, Err: opErr},
		"one %w":                    fmt.Errorf("send: %w", &url.Error{Op: "Post", URL: failClosedEndpoint, Err: opErr}),
		"two %w":                    fmt.Errorf("notify: %w", fmt.Errorf("send: %w", &url.Error{Op: "Post", URL: failClosedEndpoint, Err: opErr})),
		"redirect URL not endpoint": fmt.Errorf("send: %w", &url.Error{Op: "Post", URL: "https://other.example/r/SECRET123", Err: errors.New("stopped after 10 redirects")}),
		"upper-case URL":            &url.Error{Op: "Post", URL: strings.ToUpper(failClosedEndpoint), Err: opErr},
	}
	for name, err := range cases {
		got := pushErrorForLog(err, 0)
		assertWithheld(t, name, got)
		if !strings.Contains(got, "class=url_error") {
			t.Errorf("%s: pushErrorForLog = %q, want the error class url_error", name, got)
		}
	}
	got := pushErrorForLog(fmt.Errorf("send: %w", &url.Error{Op: "Post", URL: failClosedEndpoint, Err: opErr}), 0)
	if want := "push send failed: status=none class=url_error,net_error url_op=Post net_op=dial net=tcp"; got != want {
		t.Errorf("pushErrorForLog = %q, want %q", got, want)
	}
}

// A plain error (not *url.Error) whose text carries the endpoint in any
// encoding or normalisation, any scheme://, query string or userinfo is
// logged as the fixed message only.
func TestPushErrorForLog_FailsClosedOnURLVariants(t *testing.T) {
	cases := map[string]string{
		"full URL":              "send to " + failClosedEndpoint + " failed",
		"percent-encoded":       "send to " + url.QueryEscape(failClosedEndpoint) + " failed",
		"double percent":        "send to " + url.QueryEscape(url.QueryEscape(failClosedEndpoint)) + " failed",
		"path-escaped":          "send to " + url.PathEscape(failClosedEndpoint) + " failed",
		"upper case":            "POST " + strings.ToUpper(failClosedEndpoint) + " failed",
		"trailing slash":        "gateway rejected push.example:8443/wp/SECRET123/",
		"path token only":       "gateway rejected /wp/secret123",
		"token percent-encoded": "gateway rejected token SECRET%31%32%33",
		"other scheme URL":      "redirected to HTTPS://cdn.example/x failed",
		"json-escaped URL":      `body {"url":"https:\/\/push.example:8443\/wp\/SECRET123"}`,
		"query string only":     "gateway rejected ?auth=SECRET123",
		"userinfo only":         "bad credentials user:PWSECRET@push.example:8443",
		"broken escape":         "gateway rejected %zzSECRET123",
	}
	for name, msg := range cases {
		for variant, err := range map[string]error{name: errors.New(msg), name + " wrapped": fmt.Errorf("send: %w", errors.New(msg))} {
			got := pushErrorForLog(err, 0)
			assertWithheld(t, variant, got)
			if got != "push send failed: status=none class=other" {
				t.Errorf("%s: pushErrorForLog = %q", variant, got)
			}
		}
	}
}

// An error without any URL is still logged as fixed text: the status code
// and the class, never the error text.
func TestPushErrorForLog_PlainErrorLogsOnlyStatusAndClass(t *testing.T) {
	cases := []struct {
		msg    string
		status int
		want   string
	}{
		{"push gateway status 500", 500, "push send failed: status=500 class=other"},
		{"dial tcp 10.0.0.1:443: connect: connection refused", 0, "push send failed: status=none class=other"},
		{"push.example:8443 returned 410 Gone", 410, "push send failed: status=410 class=other"},
	}
	for _, tc := range cases {
		if got := pushErrorForLog(errors.New(tc.msg), tc.status); got != tc.want {
			t.Errorf("pushErrorForLog(%q, %d) = %q, want %q", tc.msg, tc.status, got, tc.want)
		}
	}
	if got := pushErrorForLog(nil, 500); got != "" {
		t.Errorf("pushErrorForLog(nil) = %q, want empty", got)
	}
}

// Both send-failure log lines use the fixed form for a sender error that
// wraps a *url.Error carrying an upper-case, percent-encoded endpoint.
func TestPushSendFailedLogsGenericErrorForURLCause(t *testing.T) {
	skipStoredPushSubscriptionCheck(t)
	capture := logassert.NewCapture()
	orig := pushLog
	pushLog = slog.New(capture)
	t.Cleanup(func() { pushLog = orig })

	cause := &url.Error{
		Op:  "Post",
		URL: strings.ToUpper(failClosedEndpoint),
		Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("via " + url.QueryEscape(failClosedEndpoint))},
	}
	store := newFakePushStore()
	focused := false
	_ = store.Upsert(context.Background(), pushSubscription{Endpoint: failClosedEndpoint, ClientFocused: &focused})
	push := &pushService{
		enabled:    true,
		store:      store,
		sender:     &fakePushSender{statusCode: http.StatusBadGateway, returnError: fmt.Errorf("webpush: %w", cause)},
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
		if strings.Contains(strings.ToLower(line), "secret") {
			t.Errorf("log record leaks the push endpoint: %s", line)
		}
		if rec.Message == "push_send_failed" || rec.Message == "push_test_send_failed" {
			seen[rec.Message] = true
			assertWithheld(t, rec.Message, rec.String("error"))
		}
	}
	for _, msg := range []string{"push_send_failed", "push_test_send_failed"} {
		if !seen[msg] {
			t.Errorf("no %s record captured", msg)
		}
	}
}
