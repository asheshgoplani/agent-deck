package tmux

import (
	"context"
	"fmt"
	"os/exec"
	"testing"
	"time"

	"al.essio.dev/pkg/shellescape"
)

// Clears the cache by hand so a non-empty cacheContent after GetStatus means this poll captured the pane.
func pollCapturedStatus(t *testing.T, s *Session) (string, bool) {
	t.Helper()
	s.cacheMu.Lock()
	s.cacheContent = ""
	s.cacheTime = time.Time{}
	s.cacheMu.Unlock()
	status, err := s.GetStatus()
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	s.cacheMu.RLock()
	captured := s.cacheContent != ""
	s.cacheMu.RUnlock()
	return status, captured
}

// Plants the busy frame that a capture which read the pane before the send publishes after the send returns.
func pollAfterLatePreSendFrame(t *testing.T, s *Session) (status string, stale bool) {
	t.Helper()
	s.cacheMu.Lock()
	s.cacheContent = realisticClaudeContent
	s.cacheTime = time.Now()
	s.cacheMu.Unlock()
	status, err := s.GetStatus()
	if err != nil {
		t.Fatalf("GetStatus: %v", err)
	}
	s.cacheMu.RLock()
	stale = s.cacheContent == realisticClaudeContent
	s.cacheMu.RUnlock()
	return status, stale
}

// A send to a quiet prompt pane must force one capture even when window_activity has not moved.
func TestGetStatusCapturesOnceAfterSend(t *testing.T) {
	skipIfNoTmuxBinary(t)
	cases := []struct {
		name             string
		acknowledged     bool
		pollDuringSend   bool
		latePreSendFrame bool
		persistentSender bool
		want             string
	}{
		{name: "waiting", want: "waiting"},
		{name: "idle", acknowledged: true, want: "idle"},
		{name: "poll during send", pollDuringSend: true, want: "waiting"},
		{name: "late pre-send frame", latePreSendFrame: true, want: "waiting"},
		{name: "persistent sender", persistentSender: true, want: "waiting"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// stty -echo keeps the sent key off screen, so window_activity does not move.
			cmd := fmt.Sprintf("stty -echo; printf %%s %s; sleep 300", shellescape.Quote(realisticClaudeDoneContent))
			s := startPaneRunning(t, "capture-after-send-"+tc.name, cmd, "claude", "Cooked for 32s")
			send := func() error { return s.SendNamedKey("Enter") }
			if tc.persistentSender {
				ks, err := s.OpenKeySender()
				if err != nil {
					t.Fatalf("open key sender: %v", err)
				}
				t.Cleanup(func() { _ = ks.Close() })
				send = ks.SendEnter
			}
			time.Sleep(2 * time.Second) // window_activity counts whole seconds, so the startup output settles first
			if tc.acknowledged {
				s.Acknowledge()
			}

			status, captured := pollCapturedStatus(t, s)
			if status != tc.want || !captured {
				t.Fatalf("first poll = %q, captured=%v; want %q with a capture", status, captured, tc.want)
			}
			for poll := 2; poll <= 3; poll++ {
				if status, captured = pollCapturedStatus(t, s); status != tc.want || captured {
					t.Fatalf("quiet poll %d = %q, captured=%v; want %q without a capture", poll, status, captured, tc.want)
				}
			}

			if tc.pollDuringSend {
				// A poll that lands before send-keys runs sees the pre-send screen and must not use up the capture.
				original := keySenderExec
				keySenderExec = func(socketName string, args ...string) *exec.Cmd {
					if _, err := s.GetStatus(); err != nil {
						t.Errorf("poll during send: %v", err)
					}
					return original(socketName, args...)
				}
				t.Cleanup(func() { keySenderExec = original })
			}
			if err := send(); err != nil {
				t.Fatalf("send: %v", err)
			}
			if tc.latePreSendFrame {
				if status, stale := pollAfterLatePreSendFrame(t, s); status != tc.want || stale {
					t.Fatalf("poll after a late pre-send frame = %q, stale=%v; want %q from a fresh capture", status, stale, tc.want)
				}
			} else if status, captured = pollCapturedStatus(t, s); !captured {
				t.Fatalf("poll after a send = %q without a capture; want a fresh capture", status)
			}
			if status, captured = pollCapturedStatus(t, s); status != tc.want || captured {
				t.Fatalf("second poll after the send = %q, captured=%v; want %q without a capture", status, captured, tc.want)
			}
		})
	}
}

// When the activity lookup fails, the poll after a send goes through the fallback and must still read the pane.
func TestGetStatusFallbackReadsPaneAfterSend(t *testing.T) {
	skipIfNoTmuxBinary(t)
	cmd := fmt.Sprintf("stty -echo; printf %%s %s; sleep 300", shellescape.Quote(realisticClaudeDoneContent))
	s := startPaneRunning(t, "fallback-after-send", cmd, "claude", "Cooked for 32s")

	ctx, cancel := context.WithCancel(context.Background())
	original := GetPipeManager()
	SetPipeManager(NewPipeManager(ctx, nil))
	t.Cleanup(func() {
		SetPipeManager(original)
		cancel()
	})
	if _, err := s.GetWindowActivity(); err == nil {
		t.Fatal("GetWindowActivity succeeded with no control pipe; the test needs it to fail")
	}

	if err := s.SendNamedKey("Enter"); err != nil {
		t.Fatalf("send: %v", err)
	}
	if status, stale := pollAfterLatePreSendFrame(t, s); status != "waiting" || stale {
		t.Fatalf("fallback poll after a late pre-send frame = %q, stale=%v; want %q from a fresh capture", status, stale, "waiting")
	}
}
