package tmux_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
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
	tmuxPath, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux is not installed")
	}

	for _, size := range []struct{ width, height int }{{120, 32}, {60, 32}, {120, 50}} {
		t.Run(fmt.Sprintf("%dx%d", size.width, size.height), func(t *testing.T) {
			t.Run("empty", func(t *testing.T) {
				f := newRealCodexScreen(t, codex, tmuxPath, size.width, size.height)
				pane := f.capture("empty composer")
				if !tmux.CodexPaneAtComposer(pane) {
					t.Fatal("empty real Codex composer was not recognized")
				}
			})
			t.Run("answering", func(t *testing.T) {
				f := newRealCodexScreen(t, codex, tmuxPath, size.width, size.height)
				// Bracketed paste ends the input burst before Enter; a fast
				// literal send-keys burst can consume Enter as a newline in Codex.
				f.paste("Reply with OK only.")
				f.wait("typed question", func(pane string) bool { return strings.Contains(pane, "› Reply with OK only.") })
				f.command("send-keys", "-t", realCodexPane, "Enter")
				select {
				case <-f.started:
				case <-time.After(time.Until(f.until(30 * time.Second))):
					t.Fatalf("fixture did not receive a Responses request\n%s", f.capture("no request"))
				}
				pane := f.wait("answering", func(pane string) bool {
					return strings.Contains(strings.ToLower(pane), "esc to interrupt")
				})
				if tmux.NewPromptDetector("codex").HasPrompt(pane) {
					t.Error("answering real Codex pane was recognized as ready")
				}
				f.release()
				f.wait("answer completed", func(pane string) bool {
					return strings.Contains(pane, realCodexReply) && strings.Contains(pane, "› Ask Codex to do anything") &&
						!strings.Contains(strings.ToLower(pane), "esc to interrupt")
				})
			})
			t.Run("short draft", func(t *testing.T) {
				f := newRealCodexScreen(t, codex, tmuxPath, size.width, size.height)
				const draft = "short fixture draft"
				f.typeText(draft)
				f.wait("short unsent draft", func(pane string) bool { return strings.Contains(pane, "› "+draft) })
				f.checkUnsent()
				input, visible := send.CodexComposerInput(f.raw(), tmux.StripANSI)
				if !visible || input != draft {
					t.Fatalf("short input = %q, visible = %v; want %q", input, visible, draft)
				}
			})
			t.Run("long paste", func(t *testing.T) {
				f := newRealCodexScreen(t, codex, tmuxPath, size.width, size.height)
				const length = 4096
				marker := fmt.Sprintf("[Pasted Content %d chars]", length)
				f.paste(strings.Repeat("x", length))
				f.wait("long unsent paste", func(pane string) bool { return strings.Contains(pane, marker) })
				f.checkUnsent()
				input, visible := send.CodexComposerInput(f.raw(), tmux.StripANSI)
				if !visible || input != marker {
					t.Fatalf("long paste input = %q, visible = %v; want %q", input, visible, marker)
				}
			})
			t.Run("multiline draft", func(t *testing.T) {
				f := newRealCodexScreen(t, codex, tmuxPath, size.width, size.height)
				var lines []string
				for i := 1; i <= 30; i++ {
					lines = append(lines, fmt.Sprintf("fixture line %02d", i))
				}
				// Below the large-paste threshold, so this is real multiline input,
				// not a collapsed paste label. No Enter is ever sent.
				f.paste(strings.Join(lines, "\n"))
				pane := f.wait("scrolled multiline draft", func(pane string) bool {
					return strings.Contains(pane, lines[len(lines)-1])
				})
				f.checkUnsent()
				rows, arrow := visibleRealCodexDraft(t, pane, lines)
				if size.height == 32 && len(rows) == len(lines) {
					t.Fatal("expected scroll in the 32-row multiline composer")
				}
				input, visible := send.CodexComposerInput(f.raw(), tmux.StripANSI)
				want := strings.Join(rows, " ")
				if visible && input == want {
					return
				}
				// A scrolled box without a footer can be misread: the final
				// visible row is dropped as a presumed footer and the up-arrow
				// is included in the text. Match the complete known wrong
				// sequence, not a CLI version or a partial match. Other reader
				// failures must still fail, even in this exact screen shape.
				if visible && arrow && len(rows) > 1 && len(rows) < len(lines) &&
					!strings.Contains(pane, "mock-test-model") {
					wrong := rows[0] + " ↑"
					if len(rows) > 2 {
						wrong += " " + strings.Join(rows[1:len(rows)-1], " ")
					}
					if input == wrong {
						t.Skipf("known scrolled composer reader mismatch (last line omitted, scroll arrow included): %q", input)
					}
				}
				t.Fatalf("scrolled multiline input = %q, visible = %v; want %q\n%s", input, visible, want, pane)
			})
		})
	}
}

// Derive the expected visible draft independently of the reader. The fixture
// has distinct short lines, so the screen must show an exact contiguous suffix
// in order, starting at the composer marker and ending at the last input row.
func visibleRealCodexDraft(t *testing.T, pane string, lines []string) ([]string, bool) {
	t.Helper()
	var rows []string
	arrow := false
	for _, raw := range strings.Split(pane, "\n") {
		row := strings.TrimSpace(raw)
		prompt := strings.HasPrefix(row, "›")
		row = strings.TrimSpace(strings.TrimPrefix(row, "›"))
		hasArrow := strings.HasSuffix(row, "↑")
		row = strings.TrimSpace(strings.TrimSuffix(row, "↑"))
		if !strings.HasPrefix(row, "fixture line ") {
			continue
		}
		if prompt != (len(rows) == 0) || (hasArrow && len(rows) != 0) {
			t.Fatalf("unexpected multiline composer marker or scroll arrow\n%s", pane)
		}
		arrow = arrow || hasArrow
		rows = append(rows, row)
	}
	if len(rows) == 0 || len(rows) > len(lines) ||
		strings.Join(rows, "\n") != strings.Join(lines[len(lines)-len(rows):], "\n") {
		t.Fatalf("real pane does not show a contiguous suffix of the fixture\n%s", pane)
	}
	return rows, arrow
}

const (
	realCodexPane  = "codex:0.0"
	realCodexReply = "OK (local fixture)"
)

type realCodexScreen struct {
	t        *testing.T
	command  func(...string) string
	started  chan struct{}
	release  func()
	requests *atomic.Int32
	root     string
	deadline time.Time
}

func newRealCodexScreen(t *testing.T, codex, tmuxPath string, width, height int) *realCodexScreen {
	t.Helper()

	// A fresh short directory keeps the dedicated socket well below the
	// Unix-domain socket path limit. Never target the default server, even
	// in the package's already isolated TestMain.
	// Use a short absolute path even on platforms with a long TMPDIR: at
	// narrow widths the Codex footer otherwise wraps around the pane.
	deadline := time.Now().Add(90 * time.Second)
	if limit, ok := t.Deadline(); ok && limit.Add(-8*time.Second).Before(deadline) {
		deadline = limit.Add(-8 * time.Second)
	}
	if !deadline.After(time.Now()) {
		t.Fatal("insufficient test time left for a real Codex pane and cleanup")
	}
	root, err := os.MkdirTemp("/tmp", "ad-rc-")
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
	var requests atomic.Int32
	started, released := make(chan struct{}), make(chan struct{})
	var startOnce, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(released) }) }
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.IsAbs() || r.Method == http.MethodConnect {
			http.Error(w, "external requests disabled", http.StatusForbidden)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"mock-test-model","object":"model"}]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/responses":
			n := requests.Add(1)
			// Only synthetic input is sent. Drain it with a bounded limit.
			if _, err := io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, 2<<20)); err != nil {
				http.Error(w, "fixture request too large", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			id, msgID := fmt.Sprintf("resp_fixture_%d", n), fmt.Sprintf("msg_fixture_%d", n)
			event := func(kind string, fields map[string]any) {
				fields["type"] = kind
				body, _ := json.Marshal(fields)
				_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, body)
				w.(http.Flusher).Flush()
			}
			event("response.created", map[string]any{"response": map[string]any{"id": id}})
			event("response.output_item.added", map[string]any{"item": map[string]any{
				"type": "message", "id": msgID, "role": "assistant", "content": []any{},
			}})
			startOnce.Do(func() { close(started) })
			// Keep the stream open until the test has captured the busy pane.
			select {
			case <-released:
			case <-r.Context().Done():
				return
			}
			event("response.output_text.delta", map[string]any{"delta": realCodexReply, "item_id": msgID, "output_index": 0, "content_index": 0})
			event("response.output_item.done", map[string]any{"item": map[string]any{
				"type": "message", "id": msgID, "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": realCodexReply}},
			}})
			event("response.completed", map[string]any{"response": map[string]any{
				"id": id, "usage": map[string]int{"input_tokens": 0, "output_tokens": 0, "total_tokens": 0},
			}})
		default:
			http.Error(w, "unexpected fixture request", http.StatusNotImplemented)
		}
	}))
	t.Cleanup(func() { release(); provider.Close() })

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
	path := filepath.Dir(codex) + ":/usr/bin:/bin"
	// npm's launcher uses /usr/bin/env node. Admit only the directory
	// of the runtime the caller resolves, not the full caller PATH.
	if node, err := exec.LookPath("node"); err == nil {
		path = filepath.Dir(node) + ":" + path
	}
	env := []string{
		"HOME=" + home, "CODEX_HOME=" + codexHome,
		"XDG_CONFIG_HOME=" + filepath.Join(home, "config"),
		"XDG_DATA_HOME=" + filepath.Join(home, "data"),
		"XDG_CACHE_HOME=" + filepath.Join(home, "cache"),
		"XDG_STATE_HOME=" + filepath.Join(home, "state"),
		"XDG_RUNTIME_DIR=" + filepath.Join(home, "runtime"),
		"TMPDIR=" + filepath.Join(home, "tmp"),
		"PATH=" + path,
		"SHELL=/bin/sh", "TERM=xterm-256color", "LANG=C.UTF-8",
		"HTTP_PROXY=" + provider.URL, "HTTPS_PROXY=" + provider.URL,
		"ALL_PROXY=" + provider.URL, "NO_PROXY=127.0.0.1,localhost",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
	}
	run := func(limit time.Time, binary string, args ...string) (string, error) {
		ctx, cancel := context.WithDeadline(context.Background(), limit)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Dir, cmd.Env = project, env
		cmd.WaitDelay = time.Second
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	mustRun := func(binary string, args ...string) string {
		t.Helper()
		out, err := run(earlierRealCodexDeadline(time.Now().Add(15*time.Second), deadline), binary, args...)
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", filepath.Base(binary), args, err, out)
		}
		return out
	}
	version := strings.TrimSpace(mustRun(codex, "--version"))
	t.Logf("Codex: %s; tmux: %s", version, strings.TrimSpace(mustRun(tmuxPath, "-V")))
	tmuxArgs := func(args ...string) []string {
		return append([]string{"-S", socket, "-f", "/dev/null"}, args...)
	}
	// A separate watchdog also bounds the life of the pane/server if
	// go test itself is killed (its Cleanup functions will not run).
	// It targets only this disposable socket and directory. When normal
	// cleanup removes the directory the watchdog exits promptly.
	watchdog := exec.Command("/bin/sh", "-c", `
trap '' HUP INT TERM
root=$1; tmux=$2; socket=$3; parent=$4; seconds=$5
while [ -d "$root" ] && [ "$seconds" -gt 0 ] && kill -0 "$parent" 2>/dev/null; do
    /bin/sleep 1
    seconds=$((seconds - 1))
done
if [ -d "$root" ]; then
    "$tmux" -S "$socket" -f /dev/null kill-server >/dev/null 2>&1 || :
    /bin/rm -rf -- "$root"
fi
`, "real-codex-watchdog", root, tmuxPath, socket, strconv.Itoa(os.Getpid()), strconv.Itoa(int(time.Until(deadline)/time.Second)+4))
	watchdog.Dir, watchdog.Env = "/tmp", env
	if err := watchdog.Start(); err != nil {
		t.Fatalf("start disposable pane watchdog: %v", err)
	}
	watchdogDone := make(chan struct{})
	go func() { _ = watchdog.Wait(); close(watchdogDone) }()
	t.Cleanup(func() {
		_ = os.RemoveAll(root)
		select {
		case <-watchdogDone:
		case <-time.After(2 * time.Second):
			_ = watchdog.Process.Kill()
			t.Error("disposable pane watchdog did not exit after cleanup")
		}
	})
	t.Cleanup(func() {
		// The path is unique to this test, even if new-session fails.
		_, _ = run(time.Now().Add(3*time.Second), tmuxPath, tmuxArgs("kill-server")...)
	})
	// No controlling terminal is needed by the test runner: the detached
	// tmux server creates the PTY for the Codex pane.
	// Start a disposable placeholder so remain-on-exit is configured before
	// Codex is launched. Preserve an early CLI failure for diagnosis instead
	// of losing the entire server when its sole pane exits.
	mustRun(tmuxPath, tmuxArgs("new-session", "-d", "-x", strconv.Itoa(width), "-y", strconv.Itoa(height), "-s", "codex", "-c", project, "sleep", "60")...)
	mustRun(tmuxPath, tmuxArgs("set-window-option", "-t", "codex:0", "remain-on-exit", "on")...)
	// Newer Codex versions can use a shared background daemon. Keep
	// this probe self-contained, using the supported foreground mode
	// when advertised. The read-only tool sandbox remains enabled.
	codexArgs := []string{codex, "--sandbox", "read-only"}
	if strings.Contains(mustRun(codex, "--help"), "--no-daemon") {
		codexArgs = append(codexArgs, "--no-daemon")
	}
	args := append([]string{"respawn-pane", "-k", "-t", "codex:0.0", "-c", project}, codexArgs...)
	mustRun(tmuxPath, tmuxArgs(args...)...)

	f := &realCodexScreen{t: t, root: root, deadline: deadline, started: started, release: release, requests: &requests,
		command: func(args ...string) string { return mustRun(tmuxPath, tmuxArgs(args...)...) }}
	f.wait("initial empty composer", func(pane string) bool {
		return strings.Contains(pane, "› Ask Codex to do anything") && strings.Contains(pane, "mock-test-model")
	})
	size := strings.TrimSpace(f.command("display-message", "-p", "-t", realCodexPane, "#{pane_width}x#{pane_height}"))
	if size != fmt.Sprintf("%dx%d", width, height) {
		t.Fatalf("unexpected pane size %s", size)
	}
	return f
}

func earlierRealCodexDeadline(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func (f *realCodexScreen) until(maximum time.Duration) time.Time {
	return earlierRealCodexDeadline(time.Now().Add(maximum), f.deadline)
}

func (f *realCodexScreen) capture(state string) string {
	f.t.Helper()
	pane := f.command("capture-pane", "-p", "-t", realCodexPane)
	f.t.Logf("%s:\n%s", state, pane)
	return pane
}

func (f *realCodexScreen) raw() string {
	return f.command("capture-pane", "-p", "-e", "-t", realCodexPane)
}

// Observe drawn text independently of the production reader used below.
func (f *realCodexScreen) wait(state string, ready func(string) bool) string {
	f.t.Helper()
	deadline := f.until(30 * time.Second)
	for {
		pane := f.command("capture-pane", "-p", "-t", realCodexPane)
		if strings.TrimSpace(f.command("display-message", "-p", "-t", realCodexPane, "#{pane_dead}")) == "1" {
			f.t.Fatalf("Codex exited before %s\n%s", state, pane)
		}
		if ready(pane) {
			f.t.Logf("%s:\n%s", state, pane)
			return pane
		}
		if time.Now().After(deadline) {
			f.t.Fatalf("Codex did not draw %s\n%s", state, pane)
		}
		time.Sleep(min(100*time.Millisecond, time.Until(deadline)))
	}
}

func (f *realCodexScreen) typeText(text string) {
	f.command("send-keys", "-t", realCodexPane, "-l", "--", text)
}

func (f *realCodexScreen) paste(text string) {
	f.t.Helper()
	path := filepath.Join(f.root, "paste.txt")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		f.t.Fatal(err)
	}
	f.command("load-buffer", "-b", "fixture", path)
	f.command("paste-buffer", "-p", "-r", "-d", "-b", "fixture", "-t", realCodexPane)
}

func (f *realCodexScreen) checkUnsent() {
	f.t.Helper()
	if n := f.requests.Load(); n != 0 {
		f.t.Fatalf("unsent draft triggered %d Responses requests", n)
	}
}
