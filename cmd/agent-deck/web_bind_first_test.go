package main

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"
)

// WT3-2: the /?token= link must be shown only once agent-deck web holds its
// port. If another local process already listens there, a link shown before
// the bind hands the reusable owner token to that process the moment the
// owner opens it. These tests hold the port with their own listener, run the
// real binary (headless and TUI) and check that no link and no token is
// shown anywhere, that a clear error names the address, and that no file
// under HOME (debug.log included) holds the token.

// portTakenMessage is the part of the error that says why.
const portTakenMessage = "in use by another process"

// holdLoopbackPort listens on a free loopback port for the whole test and
// returns its address.
func holdLoopbackPort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return ln.Addr().String()
}

// bindFirstHome is a throwaway HOME with no first-run dialogs, no telemetry
// or update check, and its own tmux socket name; env is the environment to
// run the binary in.
func bindFirstHome(t *testing.T) (home string, env []string) {
	t.Helper()
	home = t.TempDir()
	cfg := filepath.Join(home, ".config", "agent-deck", "config.toml")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o700); err != nil {
		t.Fatal(err)
	}
	socket := fmt.Sprintf("bindfirst-%d", time.Now().UnixNano())
	body := "[telemetry]\ndisabled = true\n[updates]\ncheck_enabled = false\n[claude]\nhooks_enabled = false\n[tmux]\nsocket_name = '" + socket + "'\n"
	if err := os.WriteFile(cfg, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, kv := range os.Environ() {
		key := strings.SplitN(kv, "=", 2)[0]
		if key == "HOME" || key == "TERM" || strings.HasPrefix(key, "XDG_") || strings.HasPrefix(key, "AGENTDECK_") || strings.HasPrefix(key, "TMUX") {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "HOME="+home, "TERM=xterm-256color", "AGENTDECK_SKIP_UPDATE_CHECK=1")
	return home, env
}

// generatedTokenUnder returns the generated owner token under home, or ""
// when none was written.
func generatedTokenUnder(t *testing.T, home string) (token, path string) {
	if t != nil {
		t.Helper()
	}
	_ = filepath.WalkDir(home, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "web-default-token" {
			if data, rerr := os.ReadFile(p); rerr == nil {
				token, path = strings.TrimSpace(string(data)), p
			}
		}
		return nil
	})
	return token, path
}

// redactTokenForTest replaces the generated token under home in s, so a
// failure message never prints it.
func redactTokenForTest(home, s string) string {
	if token, _ := generatedTokenUnder(nil, home); token != "" {
		s = strings.ReplaceAll(s, token, "<token>")
	}
	return s
}

// tailForTest keeps the last 3000 bytes of s.
func tailForTest(s string) string {
	if len(s) > 3000 {
		return s[len(s)-3000:]
	}
	return s
}

// assertTokenNowhere fails when out or any file under home other than the
// token file holds the token or a /?token= link.
func assertTokenNowhere(t *testing.T, home, out string) {
	t.Helper()
	token, tokenPath := generatedTokenUnder(t, home)
	if strings.Contains(out, "?token=") {
		t.Errorf("a /?token= link was shown although the port is held by another process:\n%s", tailForTest(redactTokenForTest(home, out)))
	}
	if token != "" && (strings.Contains(out, token) || strings.Contains(out, token[:16])) {
		t.Errorf("the owner token was shown although the port is held by another process")
	}
	// No file holds the token, and none (debug.log included) records a
	// /?token= link, even a redacted one: the TUI must never be handed
	// the link, not even for a moment before the bind error replaces it.
	_ = filepath.WalkDir(home, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || p == tokenPath {
			return nil
		}
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			return nil
		}
		if token != "" && bytes.Contains(data, []byte(token)) {
			t.Errorf("%s holds the owner token", p)
		}
		if bytes.Contains(data, []byte("?token=")) {
			t.Errorf("%s records a /?token= link although the port is held by another process", p)
		}
		return nil
	})
}

func TestWebStartup_PortTakenHeadlessShowsNoLink(t *testing.T) {
	bin := channelsCLIBinary(t)
	addr := holdLoopbackPort(t)
	home, env := bindFirstHome(t)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "web", "--no-tui", "--listen", addr)
	cmd.Env = env
	cmd.Dir = home
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("agent-deck web --no-tui did not exit within 60 s on a taken port; stdout %q stderr %q", redactTokenForTest(home, stdout.String()), redactTokenForTest(home, stderr.String()))
	}
	out := stdout.String() + stderr.String()
	assertTokenNowhere(t, home, out)
	if err == nil {
		t.Errorf("agent-deck web --no-tui exited 0 on a port held by another process")
	}
	if !strings.Contains(stderr.String(), addr) || !strings.Contains(stderr.String(), portTakenMessage) {
		t.Errorf("stderr = %q, want a clear error naming %s and saying the port is %s", redactTokenForTest(home, stderr.String()), addr, portTakenMessage)
	}
}

func TestWebStartup_PortTakenTUIShowsErrorNotLink(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("requires tmux")
	}
	bin := channelsCLIBinary(t)
	addr := holdLoopbackPort(t)
	home, env := bindFirstHome(t)

	cmd := exec.Command(bin, "web", "--listen", addr)
	cmd.Env = env
	cmd.Dir = home
	terminal, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: 220, Rows: 40})
	if err != nil {
		t.Fatal(err)
	}
	processDone := make(chan struct{})
	go func() { _ = cmd.Wait(); close(processDone) }()
	stopTUI := func() {
		_, _ = terminal.WriteString("q")
		select {
		case <-processDone:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			select {
			case <-processDone:
			case <-time.After(3 * time.Second):
				t.Error("TUI cleanup timed out")
			}
		}
		_ = terminal.Close()
	}
	var outMu sync.Mutex
	var all []byte
	go func() {
		buf := make([]byte, 8192)
		for {
			n, err := terminal.Read(buf)
			if n > 0 {
				outMu.Lock()
				all = append(all, buf[:n]...)
				for _, query := range []struct{ request, response string }{
					{"\x1b]11;?\x1b\\", "\x1b]11;rgb:0000/0000/0000\x1b\\"},
					{"\x1b]11;?\a", "\x1b]11;rgb:0000/0000/0000\x1b\\"},
					{"\x1b[6n", "\x1b[1;1R"},
				} {
					if bytes.Contains(buf[:n], []byte(query.request)) {
						_, _ = terminal.WriteString(query.response)
					}
				}
				outMu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()
	output := func() string {
		outMu.Lock()
		defer outMu.Unlock()
		return string(all)
	}
	// Wait for the bind error, or for a link (the failure this test is
	// about), then a little longer: a link must not come later either.
	deadline := time.Now().Add(45 * time.Second)
	for {
		out := output()
		if strings.Contains(out, portTakenMessage) || strings.Contains(out, "?token=") {
			break
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(2 * time.Second)
	stopTUI()
	out := output()
	assertTokenNowhere(t, home, out)
	// The error must be on the TUI's own screen (after it switched to the
	// alternate screen), not only on the stderr the TUI covers.
	screen := out
	if i := strings.LastIndex(out, "\x1b[?1049h"); i >= 0 {
		screen = out[i:]
	}
	if !strings.Contains(screen, portTakenMessage) || !strings.Contains(screen, addr) {
		t.Errorf("the TUI did not show an error naming %s and saying the port is %s; its output ends %q", addr, portTakenMessage, tailForTest(redactTokenForTest(home, out)))
	}
}
