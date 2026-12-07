//go:build !windows

package session

import (
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
)

// Regression for #413: remote attach ran ssh with a piped stdin, so the remote
// side never learned the local terminal size, and on detach the TUI was not
// told to re-query its size, leaving the dashboard laid out for the wrong
// dimensions (plus leaked remote styles).
//
// The test drives the real runRemoteAttach with a pty standing in for the
// user's terminal (os.Stdin) and a short-lived "transport" that reports the
// size it sees, then checks the three things the fix guarantees.
func TestRegression_Issue413_RemoteAttachKeepsTUILayout(t *testing.T) {
	if _, err := exec.LookPath("stty"); err != nil {
		t.Skip("stty not available")
	}
	termPTY, termTTY, err := pty.Open()
	if err != nil {
		t.Skipf("pty.Open: %v", err)
	}
	defer func() { _ = termPTY.Close(); _ = termTTY.Close() }()
	const rows, cols = 37, 123
	if err := pty.Setsize(termPTY, &pty.Winsize{Rows: rows, Cols: cols}); err != nil {
		t.Fatalf("Setsize: %v", err)
	}
	out, err := os.CreateTemp(t.TempDir(), "attach-out")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()

	winch := make(chan os.Signal, 8)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)

	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = termTTY, out
	restored := false
	restore := func() {
		if !restored {
			os.Stdin, os.Stdout = oldIn, oldOut
			restored = true
		}
	}
	defer restore()

	// Drain anything delivered before the attach starts.
	for len(winch) > 0 {
		<-winch
	}
	// The sleep keeps the transport alive long enough for its output to be
	// copied before the attach tears the PTY down.
	cmd := exec.Command("sh", "-c", "stty size; sleep 0.5")
	attachErr := runRemoteAttach(cmd, "ssh", nil)
	restore()
	if attachErr != nil {
		t.Fatalf("runRemoteAttach: %v", attachErr)
	}

	gotWinch := false
	select {
	case <-winch:
		gotWinch = true
	case <-time.After(2 * time.Second):
	}

	data, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)

	checks := []struct {
		name string
		ok   bool
		msg  string
	}{
		{"issue413 remote side sees the local terminal size", strings.Contains(text, "37 123"),
			"transport did not see the local 37x123 terminal; output: " + strings.TrimSpace(text)},
		{"issue413 SIGWINCH to self so the TUI re-queries its size", gotWinch,
			"no SIGWINCH delivered to the process after the attach returned"},
		{"issue413 leaked remote styles are reset", strings.Contains(text, "\x1b[0m\x1b[24m\x1b[39m\x1b[49m"),
			"style reset sequence missing from attach output"},
	}
	for _, c := range checks {
		t.Run(c.name, func(t *testing.T) {
			if !c.ok {
				t.Fatal(c.msg)
			}
		})
	}
}
