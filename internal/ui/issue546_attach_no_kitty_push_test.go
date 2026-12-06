package ui

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Regression for #546: every attach path pushed Kitty keyboard mode 1
// (ESC[>1u) on the host terminal before handing it to tmux (and popped it
// with ESC[<u on return). Under Ghostty and other kitty-protocol terminals
// the arrow keys then reached tmux as CSI-u sequences it did not understand,
// so arrows stopped working inside attached sessions. No attach ExecCommand
// may write the Kitty push/pop sequences to the terminal.
func TestRegression_Issue546_AttachPathsDoNotPushKittyKeyboard(t *testing.T) {
	missing := &tmux.Session{
		Name:       "agentdeck_issue546_missing",
		SocketName: fmt.Sprintf("adeck-issue546-%d", os.Getpid()),
	}
	runner := session.NewSSHRunner("issue546", session.RemoteConfig{Host: "issue546.invalid"})

	tests := []struct {
		name string
		run  func() error
	}{
		{"issue546 attachCmd", func() error { return attachCmd{session: missing}.Run() }},
		{"issue546 attachWindowCmd", func() error { return attachWindowCmd{session: missing, windowIndex: 1}.Run() }},
		// An invalid shell mode is refused before any ssh process starts.
		{"issue546 remoteAttachCmd", func() error {
			return remoteAttachCmd{runner: runner, sessionID: "x", shellMode: "issue546-invalid"}.Run()
		}},
		// A startup query combined with resume is refused before any ssh round trip.
		{"issue546 remoteCreateAndAttachCmd", func() error {
			return remoteCreateAndAttachCmd{
				runner:    runner,
				opts:      session.RemoteAddOptions{StartQuery: "q", ResumeSessionID: "r"},
				createCtx: context.Background(),
			}.Run()
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// stdin is a pipe (not a tty) so a local attach fails fast instead
			// of taking over a terminal; stdout is captured.
			inR, inW, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			outR, outW, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			captured := make(chan []byte, 1)
			go func() {
				b, _ := io.ReadAll(outR)
				captured <- b
			}()
			oldIn, oldOut := os.Stdin, os.Stdout
			os.Stdin, os.Stdout = inR, outW
			runErr := tc.run()
			os.Stdin, os.Stdout = oldIn, oldOut
			_ = outW.Close()
			_ = inW.Close()
			_ = inR.Close()
			got := <-captured
			if runErr == nil {
				t.Fatalf("expected the attach to fail fast against a missing target")
			}
			for _, seq := range []string{"\x1b[>1u", "\x1b[<u"} {
				if bytes.Contains(got, []byte(seq)) {
					t.Errorf("attach path wrote Kitty keyboard sequence %q to the terminal (breaks arrow keys on Ghostty); wrote %q", seq, got)
				}
			}
		})
	}
}
