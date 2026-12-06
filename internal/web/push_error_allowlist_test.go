package web

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/testutil/logassert"
)

// allowListEndpoint has path and query tokens shorter than six characters.
const allowListEndpoint = "https://push.example:8443/wp/Ab3?auth=Zq9"

// allowListSecrets are the parts of allowListEndpoint that must never be
// logged, plus the endpoint in the encodings the crafted errors use.
func allowListSecrets() []string {
	return []string{
		"Ab3", "Zq9", "/wp",
		base64.StdEncoding.EncodeToString([]byte(allowListEndpoint)),
		base64.RawURLEncoding.EncodeToString([]byte(allowListEndpoint)),
		hex.EncodeToString([]byte(allowListEndpoint)),
		url.QueryEscape(allowListEndpoint),
		url.QueryEscape(url.QueryEscape(allowListEndpoint)),
	}
}

// wrapper is a custom error type that wraps its cause through Unwrap.
type wrapper struct {
	msg   string
	cause error
}

func (w *wrapper) Error() string { return w.msg + ": " + w.cause.Error() }
func (w *wrapper) Unwrap() error { return w.cause }

// timeoutErr reports a timeout and carries endpoint data in its text.
type timeoutErr struct{ msg string }

func (e timeoutErr) Error() string   { return e.msg }
func (e timeoutErr) Timeout() bool   { return true }
func (e timeoutErr) Temporary() bool { return true }

// sendErrorLogs runs both push send paths with a sender that fails with
// (status, sendErr) and returns the "error" attribute of the two failure
// records. Every record is checked for the endpoint secrets.
func sendErrorLogs(t *testing.T, name string, status int, sendErr error) []string {
	t.Helper()
	skipStoredPushSubscriptionCheck(t)
	capture := logassert.NewCapture()
	orig := pushLog
	pushLog = slog.New(capture)
	defer func() { pushLog = orig }()

	store := newFakePushStore()
	focused := false
	_ = store.Upsert(context.Background(), pushSubscription{Endpoint: allowListEndpoint, ClientFocused: &focused})
	push := &pushService{
		enabled:    true,
		store:      store,
		sender:     &fakePushSender{statusCode: status, returnError: sendErr},
		lastStatus: make(map[string]string),
	}
	push.notifySubscribers(context.Background(), pushTransition{Session: &MenuSession{ID: "sess-1"}, Status: "waiting"})
	push.sendTestPush(context.Background())

	var got []string
	for _, rec := range capture.Records() {
		line := rec.Message
		for k, v := range rec.Attrs {
			line += " " + k + "=" + fmt.Sprint(v)
		}
		for _, bad := range allowListSecrets() {
			if strings.Contains(strings.ToLower(line), strings.ToLower(bad)) {
				t.Errorf("%s: log record leaks %q: %s", name, bad, line)
			}
		}
		if rec.Message == "push_send_failed" || rec.Message == "push_test_send_failed" {
			got = append(got, rec.String("error"))
		}
	}
	if len(got) != 2 {
		t.Fatalf("%s: got %d send failure records, want 2", name, len(got))
	}
	return got
}

func assertSendErrorLog(t *testing.T, name string, status int, sendErr error, want string) {
	t.Helper()
	for _, got := range sendErrorLogs(t, name, status, sendErr) {
		if got != want {
			t.Errorf("%s: error = %q, want %q", name, got, want)
		}
	}
}

// Error text that carries the endpoint, a short path or query token, or the
// endpoint in base64, base64url, hex, percent or double-percent encoding is
// never logged, in any part, also when wrapped.
func TestPushSendErrorLog_EncodedEndpointNeverLogged(t *testing.T) {
	texts := map[string]string{
		"short path token":  "gateway rejected subscription Ab3",
		"short query token": "gateway rejected auth Zq9",
		"base64":            "bad endpoint " + base64.StdEncoding.EncodeToString([]byte(allowListEndpoint)),
		"base64url":         "bad endpoint " + base64.RawURLEncoding.EncodeToString([]byte(allowListEndpoint)),
		"hex":               "bad endpoint " + hex.EncodeToString([]byte(allowListEndpoint)),
		"percent":           "bad endpoint " + url.QueryEscape(allowListEndpoint),
		"double percent":    "bad endpoint " + url.QueryEscape(url.QueryEscape(allowListEndpoint)),
	}
	const want = "push send failed: status=502 class=other"
	for name, text := range texts {
		assertSendErrorLog(t, name, 502, errors.New(text), want)
		assertSendErrorLog(t, name+" %w", 502, fmt.Errorf("webpush: %w", errors.New(text)), want)
		assertSendErrorLog(t, name+" custom wrapper", 502, &wrapper{msg: "send", cause: errors.New(text)}, want)
		assertSendErrorLog(t, name+" joined", 502, errors.Join(errors.New("send"), errors.New(text)), want)
	}
}

// The Op and Net fields of *url.Error and *net.OpError are logged only when
// they are one of the known constants; any other value, however short, is
// replaced by the placeholder "other".
func TestPushSendErrorLog_OpAndNetFieldsAllowListed(t *testing.T) {
	crafted := &url.Error{
		Op:  "Ab3",
		URL: allowListEndpoint,
		Err: &net.OpError{Op: "Zq9", Net: "Ab3", Err: errors.New("Zq9")},
	}
	assertSendErrorLog(t, "crafted op and net", 0, crafted,
		"push send failed: status=none class=url_error,net_error url_op=other net_op=other net=other")
	assertSendErrorLog(t, "crafted op and net wrapped", 0, fmt.Errorf("webpush: %w", &wrapper{msg: "send", cause: crafted}),
		"push send failed: status=none class=url_error,net_error url_op=other net_op=other net=other")

	known := &url.Error{
		Op:  "Post",
		URL: allowListEndpoint,
		Err: &net.OpError{Op: "dial", Net: "tcp4", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)},
	}
	assertSendErrorLog(t, "known op and net", 0, fmt.Errorf("webpush: %w", known),
		"push send failed: status=none class=url_error,net_error,connection_refused url_op=Post net_op=dial net=tcp4")
}

// The status code and the error class stay in the log for common failures,
// found through %w, custom wrappers and errors.Join.
func TestPushSendErrorLog_KeepsStatusAndClass(t *testing.T) {
	cases := []struct {
		name   string
		status int
		err    error
		want   string
	}{
		{"gateway status", 500, errors.New("push gateway status 500"), "push send failed: status=500 class=other"},
		{"dns", 0, &url.Error{Op: "Post", URL: allowListEndpoint, Err: &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "Ab3.push.example"}}},
			"push send failed: status=none class=url_error,net_error,dns url_op=Post net_op=dial net=tcp"},
		{"timeout", 0, &wrapper{msg: "send", cause: timeoutErr{msg: "deadline for " + allowListEndpoint}}, "push send failed: status=none class=timeout"},
		{"deadline exceeded", 0, fmt.Errorf("Ab3: %w", context.DeadlineExceeded), "push send failed: status=none class=timeout"},
		{"canceled", 0, fmt.Errorf("Ab3: %w", context.Canceled), "push send failed: status=none class=canceled"},
		{"tls", 0, errors.Join(errors.New("Zq9"), x509.UnknownAuthorityError{}), "push send failed: status=none class=tls"},
		{"connection reset", 0, &wrapper{msg: "Ab3", cause: syscall.ECONNRESET}, "push send failed: status=none class=connection_reset"},
		{"unreachable", 0, fmt.Errorf("Ab3: %w", syscall.EHOSTUNREACH), "push send failed: status=none class=unreachable"},
		{"eof", 503, fmt.Errorf("Zq9: %w", io.ErrUnexpectedEOF), "push send failed: status=503 class=eof"},
	}
	for _, tc := range cases {
		assertSendErrorLog(t, tc.name, tc.status, tc.err, tc.want)
	}
}
