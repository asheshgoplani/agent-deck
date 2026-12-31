package tmux

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestCodexRealScreen is intentionally opt-in: it runs an actual Codex
// binary against a mock Responses endpoint, without an account. Run inside
// a disposable container (with codex and tmux installed):
//
//	AGENTDECK_REAL_CODEX=1 go test ./internal/tmux -run '^TestCodexRealScreen$' -v
//
// Issue #3868: unlike the saved/drawn fixtures, this exposes renderer drift
// in the installed Codex version. Keep real captures in the verbose test log.
func TestCodexRealScreen(t *testing.T) {
	if os.Getenv("AGENTDECK_REAL_CODEX") != "1" {
		t.Skip("set AGENTDECK_REAL_CODEX=1 to exercise the installed Codex")
	}
	codex, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("codex is not installed")
	}
	tmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux is not installed")
	}

	// A fresh short directory keeps the dedicated socket well below the
	// Unix-domain socket path limit. Never target the default server, even
	// in the package's already isolated TestMain.
	root, err := os.MkdirTemp("", "ad-real-codex-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	home, project, socket := filepath.Join(root, "home"), filepath.Join(root, "project"), filepath.Join(root, "tmux.sock")
	codexHome := filepath.Join(home, ".codex")
	for _, path := range []string{codexHome, project, filepath.Join(home, "runtime"), filepath.Join(home, "tmp")} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// Only the local test endpoints are served. Proxy settings on the child
	// below also direct any unexpected external HTTP traffic here, where it
	// is rejected rather than forwarded.
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.IsAbs() || r.Method == http.MethodConnect {
			http.Error(w, "external requests disabled", http.StatusForbidden)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"mock-test-model","object":"model"}]}`)
		default:
			http.Error(w, "unexpected fixture request", http.StatusNotImplemented)
		}
	}))
	t.Cleanup(provider.Close)

	config := fmt.Sprintf(`model = "mock-test-model"
model_provider = "mock-local"
model_reasoning_effort = "low"
approval_policy = "never"
sandbox_mode = "read-only"
web_search = "disabled"
check_for_update_on_startup = false
[model_providers.mock-local]
name = "Local test fixture"
base_url = %s
wire_api = "responses"
requires_openai_auth = false
supports_websockets = false
[features]
analytics = false
[projects.%s]
trust_level = "trusted"
`, strconv.Quote(provider.URL+"/v1"), strconv.Quote(project))
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}

	// Explicit allowlist: don't inherit auth tokens, real HOME/CODEX_HOME,
	// TMUX, shell initialization, or user MCP/config environment variables.
	env := []string{
		"HOME=" + home, "CODEX_HOME=" + codexHome,
		"XDG_CONFIG_HOME=" + filepath.Join(home, "config"),
		"XDG_DATA_HOME=" + filepath.Join(home, "data"),
		"XDG_CACHE_HOME=" + filepath.Join(home, "cache"),
		"XDG_STATE_HOME=" + filepath.Join(home, "state"),
		"XDG_RUNTIME_DIR=" + filepath.Join(home, "runtime"),
		"TMPDIR=" + filepath.Join(home, "tmp"),
		"PATH=" + filepath.Dir(codex) + ":/usr/bin:/bin",
		"SHELL=/bin/sh", "TERM=xterm-256color", "LANG=C.UTF-8",
		"HTTP_PROXY=" + provider.URL, "HTTPS_PROXY=" + provider.URL,
		"ALL_PROXY=" + provider.URL, "NO_PROXY=127.0.0.1,localhost",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
	}
	run := func(binary string, args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Dir, cmd.Env = project, env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	mustRun := func(binary string, args ...string) string {
		t.Helper()
		out, err := run(binary, args...)
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", filepath.Base(binary), args, err, out)
		}
		return out
	}
	t.Logf("Codex: %s; tmux: %s", strings.TrimSpace(mustRun(codex, "--version")), strings.TrimSpace(mustRun(tmux, "-V")))
	tmuxArgs := func(args ...string) []string {
		return append([]string{"-S", socket, "-f", "/dev/null"}, args...)
	}
	t.Cleanup(func() {
		// The path is unique to this test, even if new-session fails.
		_, _ = run(tmux, tmuxArgs("kill-server")...)
	})
	// Start a disposable placeholder so remain-on-exit is configured before
	// Codex is launched. Preserve an early CLI failure for diagnosis instead
	// of losing the entire server when its sole pane exits.
	mustRun(tmux, tmuxArgs("new-session", "-d", "-x", "120", "-y", "32", "-s", "codex", "-c", project, "sleep", "60")...)
	mustRun(tmux, tmuxArgs("set-window-option", "-t", "codex:0", "remain-on-exit", "on")...)
	// Newer Codex versions can use a shared background daemon. Keep
	// this probe self-contained, using the supported foreground mode
	// when advertised. The read-only tool sandbox remains enabled.
	codexArgs := []string{codex, "--sandbox", "read-only"}
	if strings.Contains(mustRun(codex, "--help"), "--no-daemon") {
		codexArgs = append(codexArgs, "--no-daemon")
	}
	args := append([]string{"respawn-pane", "-k", "-t", "codex:0.0", "-c", project}, codexArgs...)
	mustRun(tmux, tmuxArgs(args...)...)

	// Watch the actual drawn placeholder without using the reader under
	// test to establish readiness; otherwise a reader failure looks like
	// a boot timeout. No fixed sleep is needed before the first capture.
	deadline := time.Now().Add(30 * time.Second)
	var pane string
	for {
		pane = mustRun(tmux, tmuxArgs("capture-pane", "-p", "-t", "codex:0.0")...)
		if dead := strings.TrimSpace(mustRun(tmux, tmuxArgs("display-message", "-p", "-t", "codex:0.0", "#{pane_dead}")...)); dead == "1" {
			t.Fatalf("Codex exited before drawing its composer\n%s", pane)
		}
		if strings.Contains(pane, "› Ask Codex to do anything") && strings.Contains(pane, "mock-test-model") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Codex did not draw its empty composer\n%s", pane)
		}
		time.Sleep(100 * time.Millisecond)
	}
	size := strings.TrimSpace(mustRun(tmux, tmuxArgs("display-message", "-p", "-t", "codex:0.0", "#{pane_width}x#{pane_height}")...))
	if size != "120x32" {
		t.Fatalf("unexpected pane size %s", size)
	}
	t.Logf("empty composer (%s):\n%s", size, pane)
	if !CodexPaneAtComposer(StripANSI(pane)) {
		t.Fatal("empty real Codex composer was not recognized")
	}
}
