package web

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// A server that may be dead or busy is not a missing session: the browser
// keeps retrying and says which button helps if it stays that way (#3634).
func TestIssue3634_WebUnknownServer(t *testing.T) {
	// A line break makes the kernel socket listing inconclusive on Linux too.
	tmp, err := os.MkdirTemp("", "ad\n3634v")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	dir := filepath.Join(tmp, fmt.Sprintf("tmux-%d", os.Getuid()))
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMUX_TMPDIR", tmp)
	t.Setenv("TMUX", "")
	const socket = "i3634v"
	l, err := net.Listen("unix", filepath.Join(dir, socket))
	if err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = l.Close()

	bin, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatal(err)
	}
	tmux.SetSocketBinaries(map[string]string{socket: bin})
	t.Cleanup(func() { tmux.SetSocketBinaries(nil) })
	t.Setenv("TMUX", filepath.Join(dir, socket)+",123,0")
	if tmux.SocketPathFor("") == filepath.Join(dir, socket) {
		t.Fatal("expected different default socket")
	}
	if ok, err := tmuxSessionExists("work", ""); ok || err == nil {
		t.Errorf("inherited configured socket was not retried: %v, %v", ok, err)
	}
	exists, err := tmuxSessionExists("work", socket)
	if exists || err == nil {
		t.Fatalf("tmuxSessionExists = (%v, %v), want an error the browser retries", exists, err)
	}
	code, message, _ := terminalAttachFailure(fmt.Errorf("check tmux session: %w", err))
	want := "tmux isn't answering right now, it may just be busy. Trying again; if it stays that way, use the Restart button."
	if code != "TERMINAL_ATTACH_FAILED" || message != want {
		t.Errorf("browser gets [%s] %q, want %q", code, message, want)
	}
}
