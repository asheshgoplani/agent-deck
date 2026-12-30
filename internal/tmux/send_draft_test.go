package tmux

import (
	"os/exec"
	"strings"
	"testing"
)

// TestSendDraftChecked_NoUnframedFallbackAndNoEnter verifies that strict draft
// delivery:
//   - strips escape sequences (including bracketed-paste end \x1b[201~),
//     CR/CRLF, C0 (except TAB/LF), DEL and C1 controls,
//   - always delivers via load-buffer + paste-buffer -p -r -d with no Enter,
//   - refuses instead of degrading to unframed send-keys -l when load-buffer
//     fails.
func TestSendDraftChecked_NoUnframedFallbackAndNoEnter(t *testing.T) {
	t.Run("strips controls and pastes framed without Enter", func(t *testing.T) {
		calls := recordTransport(t)
		s := &Session{Name: "draft-safe"}
		hostile := "first\r\nsecond\x1b[201~\nSUBMIT\x03\x04\u009b201~\x1b]52;c;eA==\x07"
		if err := s.SendDraftChecked(hostile, nil); err != nil {
			t.Fatalf("SendDraftChecked: %v", err)
		}
		var sawLoad, sawPaste bool
		for _, c := range *calls {
			joined := strings.Join(c.argv, " ")
			if strings.Contains(joined, "send-keys") || strings.Contains(joined, "Enter") {
				t.Fatalf("SendDraftChecked invoked send-keys/Enter: %q", joined)
			}
			if strings.HasPrefix(joined, "load-buffer") {
				sawLoad = true
				body := c.stdin.String()
				if strings.ContainsAny(body, "\r\x1b\x03\x04\x07") || strings.Contains(body, "\u009b") {
					t.Fatalf("control bytes reached load-buffer: %q", body)
				}
				if !strings.Contains(body, "first\nsecond\nSUBMIT") {
					t.Fatalf("normalized text missing from load-buffer: %q", body)
				}
			}
			if strings.HasPrefix(joined, "paste-buffer -p -r -d") {
				sawPaste = true
			}
		}
		if !sawLoad || !sawPaste {
			t.Fatalf("expected load-buffer and paste-buffer -p -r -d, got: %v", argvs(*calls))
		}
	})

	t.Run("load-buffer failure refuses without send-keys fallback", func(t *testing.T) {
		orig := keySenderExec
		t.Cleanup(func() { keySenderExec = orig })
		var recorded [][]string
		keySenderExec = func(_ string, args ...string) *exec.Cmd {
			recorded = append(recorded, append([]string(nil), args...))
			if len(args) > 0 && args[0] == "load-buffer" {
				return exec.Command("false")
			}
			return exec.Command("true")
		}
		s := &Session{Name: "draft-no-fallback"}
		err := s.SendDraftChecked("line 1\nline 2", nil)
		if err == nil {
			t.Fatal("expected error when load-buffer fails")
		}
		for _, argv := range recorded {
			if len(argv) > 0 && (argv[0] == "send-keys" || argv[0] == "paste-buffer") {
				t.Fatalf("draft degraded or pasted after load-buffer failed: %v", recorded)
			}
		}
	})
}
