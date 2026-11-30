package session

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/testutil/logassert"
)

// An HTTP MCP URL carrying credentials in userinfo, path, query and fragment.
// The transport_http / http_server_started records must log only scheme and
// host.
const (
	mcpURLSecret   = "https://user:pw@h.example/mcp/SECRET123?apiKey=SECRET123#frag"
	mcpURLRedacted = "https://h.example"
)

func mcpURLCaptureLogs(t *testing.T) *logassert.Capture {
	t.Helper()
	capture := logassert.NewCapture()
	logger := slog.New(capture)
	origCat, origHTTP := mcpCatLog, httpPoolLog
	mcpCatLog, httpPoolLog = logger, logger
	t.Cleanup(func() { mcpCatLog, httpPoolLog = origCat, origHTTP })
	return capture
}

func mcpURLAssertRedacted(t *testing.T, capture *logassert.Capture, msg string) {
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
			if got := rec.String("url"); got != mcpURLRedacted {
				t.Errorf("%s url = %q, want %q", msg, got, mcpURLRedacted)
			}
		}
	}
	if !found {
		t.Fatalf("no %s record captured", msg)
	}
}

func mcpURLUseConfig(t *testing.T, defs map[string]MCPDef) {
	t.Helper()
	t.Cleanup(resetUserConfigCache(t, &UserConfig{MCPs: defs}))
}

func TestMCPURLLog_LocalMcpJSONRedactsURL(t *testing.T) {
	mcpURLUseConfig(t, map[string]MCPDef{"secret": {URL: mcpURLSecret, Transport: "http"}})
	capture := mcpURLCaptureLogs(t)

	mcpFile := filepath.Join(t.TempDir(), ".mcp.json")
	if err := WriteMergedMcpJSONFile(mcpFile, []string{"secret"}, ""); err != nil {
		t.Fatalf("WriteMergedMcpJSONFile: %v", err)
	}
	// The written config itself must keep the full URL; only the log is redacted.
	data, err := os.ReadFile(mcpFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "SECRET123") {
		t.Fatalf(".mcp.json lost the configured URL: %s", data)
	}
	mcpURLAssertRedacted(t, capture, "transport_http")
}

func TestMCPURLLog_ManagedServersRedactsURL(t *testing.T) {
	mcpURLUseConfig(t, map[string]MCPDef{"secret": {URL: mcpURLSecret, Transport: "http"}})
	capture := mcpURLCaptureLogs(t)

	servers := buildManagedMCPServers([]string{"secret"}, "global")
	if servers["secret"].URL != mcpURLSecret {
		t.Fatalf("managed server URL = %q, want the configured URL", servers["secret"].URL)
	}
	mcpURLAssertRedacted(t, capture, "transport_http")
}

func TestMCPURLLog_UserScopeRedactsURL(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	mcpURLUseConfig(t, map[string]MCPDef{"secret": {URL: mcpURLSecret, Transport: "http"}})
	capture := mcpURLCaptureLogs(t)

	if err := WriteUserMCP([]string{"secret"}); err != nil {
		t.Fatalf("WriteUserMCP: %v", err)
	}
	mcpURLAssertRedacted(t, capture, "transport_http")
}

func TestMCPURLLog_StartHTTPServerRedactsURL(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	marker := filepath.Join(t.TempDir(), "up")
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := os.Stat(marker); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer health.Close()

	globalPoolMu.Lock()
	prevPool := globalHTTPPool
	globalPoolMu.Unlock()
	t.Cleanup(func() {
		globalPoolMu.Lock()
		if globalHTTPPool != nil && globalHTTPPool != prevPool {
			_ = globalHTTPPool.Shutdown()
		}
		globalHTTPPool = prevPool
		globalPoolMu.Unlock()
	})
	globalPoolMu.Lock()
	globalHTTPPool = nil
	globalPoolMu.Unlock()

	capture := mcpURLCaptureLogs(t)
	def := MCPDef{
		URL:       mcpURLSecret,
		Transport: "http",
		Server: &HTTPServerConfig{
			Command:        "sh",
			Args:           []string{"-c", `touch "$0"; exec sleep 30`, marker},
			StartupTimeout: 5000,
			HealthCheck:    health.URL,
		},
	}
	if err := StartHTTPServer("secret-url-log", &def); err != nil {
		t.Fatalf("StartHTTPServer: %v", err)
	}
	globalPoolMu.Lock()
	pool := globalHTTPPool
	globalPoolMu.Unlock()
	if pool != nil {
		defer func() { _ = pool.Stop("secret-url-log") }()
	}
	mcpURLAssertRedacted(t, capture, "http_server_started")
}
