package mcppool

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/testutil/logassert"
)

// A secret-bearing MCP URL: userinfo, path, query and fragment must never
// reach a log record; scheme and host should.
const (
	secretMCPURL   = "https://user:pw@h.example/mcp/SECRET123?apiKey=SECRET123#frag"
	redactedMCPURL = "https://h.example"
)

func captureHTTPLogs(t *testing.T) *logassert.Capture {
	t.Helper()
	capture := logassert.NewCapture()
	logger := slog.New(capture)
	origServer, origPool := httpLog, httpPoolLog
	httpLog, httpPoolLog = logger, logger
	t.Cleanup(func() { httpLog, httpPoolLog = origServer, origPool })
	return capture
}

func assertURLRedactedInLogs(t *testing.T, capture *logassert.Capture, msg string) {
	t.Helper()
	found := false
	for _, rec := range capture.Records() {
		line := rec.Message
		for k, v := range rec.Attrs {
			line += " " + k + "=" + fmt.Sprint(v)
		}
		if strings.Contains(line, "SECRET123") || strings.Contains(line, "pw@") || strings.Contains(line, "user:") {
			t.Errorf("log record leaks URL credentials: %s", line)
		}
		if rec.Message == msg {
			found = true
			if got := rec.String("url"); got != redactedMCPURL {
				t.Errorf("%s url = %q, want %q", msg, got, redactedMCPURL)
			}
		}
	}
	if !found {
		t.Fatalf("no %s record captured", msg)
	}
}

func TestHTTPPool_RegisterExternalLogRedactsURL(t *testing.T) {
	capture := captureHTTPLogs(t)
	pool := NewHTTPPool(context.Background())
	defer func() { _ = pool.Shutdown() }()

	if err := pool.RegisterExternal("secret", secretMCPURL); err != nil {
		t.Fatalf("RegisterExternal: %v", err)
	}
	assertURLRedactedInLogs(t, capture, "external_server_registered")
}

func TestHTTPServer_ServerReadyLogRedactsURL(t *testing.T) {
	ts, marker := markerHealthServer(t)
	capture := captureHTTPLogs(t)

	server := NewHTTPServer(context.Background(), "secret", secretMCPURL, ts.URL, "sh", fakeMCPArgs(marker), nil, 5*time.Second)
	if err := server.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = server.Stop() }()
	if !server.StartedByUs() {
		t.Fatal("expected the server process to be started by us")
	}
	assertURLRedactedInLogs(t, capture, "server_ready")
}
