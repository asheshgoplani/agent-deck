package tmux

import (
	"fmt"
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

// A send to a quiet prompt pane must force one capture even when window_activity has not moved.
func TestGetStatusCapturesOnceAfterSend(t *testing.T) {
	cases := []struct {
		name         string
		acknowledged bool
		want         string
	}{
		{name: "waiting", want: "waiting"},
		{name: "idle", acknowledged: true, want: "idle"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// stty -echo keeps the sent key off screen, so window_activity does not move.
			cmd := fmt.Sprintf("stty -echo; printf %%s %s; sleep 300", shellescape.Quote(realisticClaudeDoneContent))
			s := startPaneRunning(t, "capture-after-send-"+tc.name, cmd, "claude", "Cooked for 32s")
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

			if err := s.SendNamedKey("Enter"); err != nil {
				t.Fatalf("send: %v", err)
			}
			if status, captured = pollCapturedStatus(t, s); !captured {
				t.Fatalf("poll after a send = %q without a capture; want a fresh capture", status)
			}
			if status, captured = pollCapturedStatus(t, s); status != tc.want || captured {
				t.Fatalf("second poll after the send = %q, captured=%v; want %q without a capture", status, captured, tc.want)
			}
		})
	}
}
