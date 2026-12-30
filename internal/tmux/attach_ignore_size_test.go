package tmux

import (
	"context"
	"reflect"
	"testing"
)

// attach-session -f came in tmux 3.2. A phone web terminal on an older or
// unknown tmux must attach without it, or tmux rejects the attach.
func TestTmuxSupportsAttachIgnoreSize(t *testing.T) {
	for ver, want := range map[string]bool{
		"":       false,
		"3.0a":   false,
		"3.1c":   false,
		"3.2":    true,
		"3.6":    true,
		"master": false,
	} {
		if got := tmuxSupportsAttachIgnoreSize(ver); got != want {
			t.Errorf("tmuxSupportsAttachIgnoreSize(%q) = %v, want %v", ver, got, want)
		}
	}
}

func TestSessionAttachCmdWithOptions_PhoneIgnoreSizeNeedsTmux32(t *testing.T) {
	s := &Session{Name: "agentdeck_demo", SocketName: "deck-test"}
	base := s.attachCmd(context.Background()).Args
	flagged := append(append([]string{}, base...), "-f", "ignore-size")

	for _, tc := range []struct {
		name       string
		supported  bool
		ignoreSize bool
		want       []string
	}{
		{"phone on tmux 3.2+", true, true, flagged},
		{"phone on older or unknown tmux", false, true, base},
		{"desktop on tmux 3.2+", true, false, base},
		{"desktop on older tmux", false, false, base},
	} {
		t.Run(tc.name, func(t *testing.T) {
			orig := supportsAttachIgnoreSize
			t.Cleanup(func() { supportsAttachIgnoreSize = orig })
			supportsAttachIgnoreSize = func(string) bool { return tc.supported }
			got := s.attachCmdWithOptions(context.Background(), tc.ignoreSize).Args
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("args = %v, want %v", got, tc.want)
			}
		})
	}
}
