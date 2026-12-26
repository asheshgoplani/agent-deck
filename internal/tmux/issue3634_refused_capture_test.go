//go:build !windows

package tmux

import (
	"errors"
	"strings"
	"testing"
)

// A capture refused by a busy server says nothing about the pane: the send
// verifier must not report it gone.
func TestIssue3634_RefusedCaptureIsNotPaneGone(t *testing.T) {
	for _, held := range []bool{true, false} {
		name := "no-server"
		if held {
			name = "busy-server"
		}
		t.Run(name, func(t *testing.T) {
			s, path, _ := coldRefusal(t)
			if held {
				RecordServerPID(s.SocketName, privateTmuxServerPID(t))
				t.Cleanup(func() { forgetServerPIDForTest(path) })
			}
			_, err := s.CapturePaneFresh()
			if err == nil || strings.Contains(err.Error(), "timed out") {
				t.Fatalf("capture err = %v, want a refusal", err)
			}
			if gone := errors.Is(err, ErrCaptureGone); gone == held {
				t.Errorf("held=%v: ErrCaptureGone = %v (%v)", held, gone, err)
			}
		})
	}
}
