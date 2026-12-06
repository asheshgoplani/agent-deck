//go:build !windows

package tmux

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"
)

// Regression for #419: attaching to a session left the previous session's
// output in the host terminal's scrollback, so scrolling up inside the new
// session showed the old one. Attach must clear the host scrollback before
// the tmux client paints anything, i.e. the very first bytes written to the
// terminal are the scrollback-clear escapes, for every way the attach ends.
func TestRegression_Issue419_AttachClearsHostScrollbackBeforeClientOutput(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	socket := fmt.Sprintf("adeck-issue419-%d", os.Getpid())
	name := "agentdeck_issue419_probe"
	if out, err := exec.Command("tmux", "-L", socket, "-f", "/dev/null", "new-session", "-d", "-s", name, "-x", "80", "-y", "24",
		"printf 'session-A-output\\n'; sleep 60").CombinedOutput(); err != nil {
		t.Fatalf("start isolated tmux: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-session", "-t", name).Run() })

	tests := []struct {
		name string
		// end makes the running attach return.
		end func(cancel context.CancelFunc)
	}{
		{"issue419 attach ended by context cancel", func(cancel context.CancelFunc) { cancel() }},
		{"issue419 attach ended by detach-client", func(context.CancelFunc) {
			_ = exec.Command("tmux", "-L", socket, "detach-client", "-s", name).Run()
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// The attach needs a real tty on stdin (raw mode); stdout is a
			// pipe so the exact byte order the terminal would receive is kept.
			ptmx, tty, err := pty.Open()
			if err != nil {
				t.Fatalf("pty.Open: %v", err)
			}
			if err := pty.Setsize(tty, &pty.Winsize{Cols: 80, Rows: 24}); err != nil {
				t.Fatalf("pty.Setsize: %v", err)
			}
			go func() { _, _ = io.Copy(io.Discard, ptmx) }()
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatalf("os.Pipe: %v", err)
			}
			var screen bytes.Buffer
			var screenMu sync.Mutex
			drained := make(chan struct{})
			go func() {
				defer close(drained)
				buf := make([]byte, 4096)
				for {
					n, err := r.Read(buf)
					screenMu.Lock()
					screen.Write(buf[:n])
					screenMu.Unlock()
					if err != nil {
						return
					}
				}
			}()
			t.Setenv("TERM", "xterm-256color")
			t.Setenv("TMUX", "")
			_ = os.Unsetenv("TMUX")
			oldIn, oldOut := os.Stdin, os.Stdout
			os.Stdin, os.Stdout = tty, w
			restored := false
			restore := func() {
				if restored {
					return
				}
				restored = true
				os.Stdin, os.Stdout = oldIn, oldOut
				_ = w.Close()
				<-drained
				_ = tty.Close()
				_ = ptmx.Close()
			}
			t.Cleanup(restore)

			sess := &Session{Name: name, SocketName: socket}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			clientUp := make(chan struct{})
			opts := AttachOptions{OnClientStarted: func(int) {
				for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
					if out, _ := exec.Command("tmux", "-L", socket, "list-clients", "-t", name).Output(); len(out) > 0 {
						break
					}
				}
				close(clientUp)
			}}
			done := make(chan error, 1)
			go func() {
				_, err := sess.AttachWithOptions(ctx, opts)
				done <- err
			}()
			select {
			case <-clientUp:
			case <-time.After(5 * time.Second):
				t.Fatal("attach client never started")
			}
			time.Sleep(200 * time.Millisecond) // let the client paint
			tc.end(cancel)
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("attach returned %v", err)
				}
			case <-time.After(5 * time.Second):
				cancel()
				t.Fatal("attach did not return")
			}
			restore()

			got := screen.Bytes()
			want := []byte(clearScrollbackCSI + itermClearScrollback)
			if !bytes.HasPrefix(got, want) {
				head := got
				if len(head) > 80 {
					head = head[:80]
				}
				t.Fatalf("attach must clear host scrollback (%q) before any tmux client output; terminal received first: %q", want, head)
			}
		})
	}
}
