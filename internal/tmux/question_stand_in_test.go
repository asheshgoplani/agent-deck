package tmux

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/term"
)

const standInEnv = "AGENTDECK_TEST_QUESTION_STAND_IN"

// TestQuestionStandIn is not a test: run in a tmux pane by
// TestMessageDoesNotAnswerAQuestion, it stands in for an agent whose question
// opens while a message is on its way in. Measured with the real Antigravity
// CLI 1.6.3: the open question takes 1 to 4 without Enter, Enter takes the
// preselected "Yes", a bracketed paste and Alt+M are ignored.
func TestQuestionStandIn(t *testing.T) {
	spec := os.Getenv(standInEnv)
	if spec == "" {
		t.Skip("stand-in for TestMessageDoesNotAnswerAQuestion")
	}
	opensOn, ran, _ := strings.Cut(spec, ":")
	if _, err := term.MakeRaw(int(os.Stdin.Fd())); err != nil {
		t.Fatal(err)
	}
	fmt.Print("\x1b[?2004hready\r\n")
	var in []byte
	open, buf := false, make([]byte, 1)
	for {
		if n, err := os.Stdin.Read(buf); err != nil || n == 0 {
			return
		}
		in = append(in, buf[0])
		pasting := bytes.Count(in, []byte("\x1b[200~")) > bytes.Count(in, []byte("\x1b[201~"))
		key := buf[0]
		switch {
		case open && !pasting && (key >= '1' && key <= '4' || key == '\r'):
			_ = os.WriteFile(ran, in, 0o600)
			fmt.Print("command ran\r\n")
		case !open && bytes.Contains(in, []byte(opensOn)):
			open = true
			fmt.Print("Run this command?\r\n> 1. Yes\r\n  2. No\r\n")
		}
		if bytes.HasSuffix(in, []byte("\x1bm")) {
			fmt.Print("submitted\r\n")
		}
	}
}

// A message on its way into a pane never answers a question that opens in the
// middle of it: not with a digit in the text, not with the key that submits it.
func TestMessageDoesNotAnswerAQuestion(t *testing.T) {
	skipIfNoTmuxBinary(t)
	const message = "look at the list and fix step 1 of it, please"
	antigravity := func(s *Session) {
		s.SetPasteOnly(PasteOnlyAlways)
		s.SetSubmitKey("M-m")
	}
	for name, tc := range map[string]struct {
		opensOn string
		set     func(*Session)
		ran     bool
	}{
		// The first two show that the stand-in behaves like the real one.
		"typed, a digit answers":        {"look at", func(*Session) {}, true},
		"pasted, Enter answers":         {"please", func(s *Session) { s.SetPasteOnly(PasteOnlyAlways) }, true},
		"opens in the text":             {"look at", antigravity, false},
		"opens just before the submit":  {"please", antigravity, false},
		"opens with the end of a paste": {"\x1b[201~", antigravity, false},
	} {
		t.Run(name, func(t *testing.T) {
			socket, _ := startPrivateTmuxServer(t)
			ran := filepath.Join(t.TempDir(), "ran")
			out, err := tmuxExec(socket, "new-session", "-d", "-s", "standin", "-x", "120", "-y", "40",
				"-e", standInEnv+"="+tc.opensOn+":"+ran, os.Args[0], "-test.run=^TestQuestionStandIn$").CombinedOutput()
			if err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			s := &Session{Name: "standin", SocketName: socket}
			tc.set(s)
			pane, err := s.PinPane()
			if err != nil {
				t.Fatal(err)
			}
			shows := func(want string) string {
				var screen string
				for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
					if screen, _ = pane.CapturePaneFresh(); strings.Contains(screen, want) {
						return ""
					}
				}
				return screen
			}
			if screen := shows("ready"); screen != "" {
				t.Fatalf("the stand-in did not start:\n%s", screen)
			}
			if err := pane.SendKeysAndEnterCheckedGuarded(message, nil, nil, nil); err != nil {
				t.Fatal(err)
			}
			want := "submitted"
			if tc.ran {
				want = "command ran"
			}
			if screen := shows(want); screen != "" {
				t.Fatalf("no %q on the screen:\n%s", want, screen)
			}
			if _, err := os.Stat(ran); (err == nil) != tc.ran {
				t.Errorf("command ran: %v, want %v", err == nil, tc.ran)
			}
		})
	}
}
