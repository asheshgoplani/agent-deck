//go:build !windows

package tmux

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"
)

// Regression for #618: on attach and on detach agent-deck cleared the host
// terminal's scrollback with CSI 3 J only. iTerm2 3.6.x ignores that when
// "Save lines to scrollback in alternate screen mode" is off, so the previous
// session's output bled into the next one. Both boundaries must also emit the
// iTerm2-specific OSC 1337 ClearScrollback.
//
// The test drives a real AttachWithOptions on a pty (so it does not depend on
// the test runner having a terminal on stdin) and checks what the outer
// terminal actually received before the detach key and after it.
func TestRegression_Issue618_AttachAndDetachEmitITermClearScrollback(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	socket := fmt.Sprintf("adeck-618-%d", os.Getpid())
	name := "agentdeck_issue618_probe"
	if out, err := exec.Command("tmux", "-L", socket, "-f", "/dev/null", "new-session", "-d", "-s", name, "-x", "80", "-y", "24", "sleep 60").CombinedOutput(); err != nil {
		t.Fatalf("start isolated tmux: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-server").Run() })

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	if err := pty.Setsize(tty, &pty.Winsize{Cols: 80, Rows: 24}); err != nil {
		t.Fatalf("pty.Setsize: %v", err)
	}
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("TMUX", "")
	_ = os.Unsetenv("TMUX")
	t.Setenv("AGENTDECK_ITERM_BADGE", "0")

	var screen bytes.Buffer
	var screenMu sync.Mutex
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		buf := make([]byte, 4096)
		for {
			n, err := ptmx.Read(buf)
			screenMu.Lock()
			screen.Write(buf[:n])
			screenMu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	snapshot := func() []byte {
		screenMu.Lock()
		defer screenMu.Unlock()
		return append([]byte(nil), screen.Bytes()...)
	}
	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = tty, tty
	t.Cleanup(func() {
		os.Stdin, os.Stdout = oldIn, oldOut
		_ = tty.Close()
		_ = ptmx.Close()
		<-drained
	})

	sess := &Session{Name: name, SocketName: socket}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var beforeDetach int // bytes the terminal had received when Ctrl+Q was typed
	opts := AttachOptions{OnClientStarted: func(int) {
		go func() {
			for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
				out, _ := exec.Command("tmux", "-L", socket, "list-clients", "-t", name).Output()
				if len(out) > 0 {
					break
				}
			}
			time.Sleep(200 * time.Millisecond) // let the client draw its first frame
			beforeDetach = len(snapshot())
			_, _ = ptmx.Write([]byte{0x11}) // Ctrl+Q
		}()
	}}
	done := make(chan error, 1)
	go func() {
		_, err := sess.AttachWithOptions(ctx, opts)
		done <- err
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("attach returned %v", err)
		}
	case <-time.After(8 * time.Second):
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
		t.Fatalf("attach did not end on Ctrl+Q; terminal got %q", snapshot())
	}
	// cleanupAttach writes synchronously before AttachWithOptions returns;
	// give the pty reader a moment to collect it.
	time.Sleep(200 * time.Millisecond)
	all := snapshot()
	if beforeDetach == 0 || beforeDetach > len(all) {
		t.Fatalf("detach snapshot not taken (beforeDetach=%d, total=%d)", beforeDetach, len(all))
	}

	escapes := []struct {
		name string
		seq  string
	}{
		{"CSI 3 J", "\x1b[3J"},
		{"iTerm2 OSC 1337 ClearScrollback", "\x1b]1337;ClearScrollback\a"},
	}
	boundaries := []struct {
		name string
		out  []byte
	}{
		{"on attach", all[:beforeDetach]},
		{"on detach", all[beforeDetach:]},
	}
	for _, b := range boundaries {
		for _, e := range escapes {
			if !bytes.Contains(b.out, []byte(e.seq)) {
				t.Errorf("%s: terminal never received %s (%q); got %q", b.name, e.name, e.seq, b.out)
			}
		}
	}
}
