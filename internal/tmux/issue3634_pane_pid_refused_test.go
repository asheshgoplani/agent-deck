//go:build !windows

package tmux

import (
	"errors"
	"fmt"
	"testing"
)

// A pane-pid lookup refused by a socket that a server still holds must not
// say the pane is gone; a dead server's socket still must.
func TestIssue3634_RefusedPanePIDIsNotGone(t *testing.T) {
	for _, held := range []bool{true, false} {
		t.Run(fmt.Sprintf("held=%v", held), func(t *testing.T) {
			s, path, _ := coldRefusal(t)
			if held {
				RecordServerPID(s.SocketName, privateTmuxServerPID(t))
				t.Cleanup(func() { forgetServerPIDForTest(path) })
			}
			_, err := s.PanePID()
			if gone := errors.Is(err, ErrPaneTargetGone); gone == held {
				t.Errorf("held=%v: ErrPaneTargetGone=%v (%v)", held, gone, err)
			}
			if refused := errors.Is(err, ErrServerRefused); refused != held {
				t.Errorf("held=%v: ErrServerRefused=%v (%v)", held, refused, err)
			}
		})
	}
}
