package tmux

import (
	"os/exec"
	"strings"
	"testing"
)

// Regression for #1625: agent-deck force-set extended-keys,
// extended-keys-format and escape-time on every spawn, so a user's
// `set -s extended-keys off` could never win (Enter stopped submitting on
// some terminals). Each key must be left alone when the user pinned it, and
// still be applied by default. EnableMouseMode is one of the two spawn sites
// that apply these defaults.
func TestRegression_Issue1625_EnableMouseModeHonoursUserKeyOptions(t *testing.T) {
	requireTmux(t)

	// user-pinned value, different from what agent-deck would force
	cases := []struct {
		key, userValue, forced string
	}{
		{"extended-keys", "off", "on"},
		{"extended-keys-format", "xterm", "csi-u"},
		{"escape-time", "500", "10"},
	}

	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			socket, target := makeIsolatedServer(t)
			ctl := func(args ...string) (string, error) {
				out, err := exec.Command("tmux", append([]string{"-L", socket}, args...)...).CombinedOutput()
				return strings.TrimSpace(string(out)), err
			}
			read := func() string {
				v, err := ctl("show-options", "-sv", tc.key)
				if err != nil {
					t.Skipf("tmux does not support %s: %s", tc.key, v)
				}
				return v
			}

			if out, err := ctl("set-option", "-s", tc.key, tc.userValue); err != nil {
				t.Skipf("tmux cannot set %s: %s", tc.key, out)
			}
			if got := read(); got != tc.userValue {
				t.Skipf("tmux normalised %s to %q, cannot run the check", tc.key, got)
			}

			// The user pinned the key: it must survive.
			pinned := &Session{Name: target, SocketName: socket, OptionOverrides: map[string]string{tc.key: tc.userValue}}
			if err := pinned.EnableMouseMode(); err != nil {
				t.Fatalf("EnableMouseMode: %v", err)
			}
			if got := read(); got != tc.userValue {
				t.Fatalf("%s = %q after EnableMouseMode with the key pinned, want the user's %q (agent-deck clobbered it)", tc.key, got, tc.userValue)
			}

			// Not pinned: agent-deck's default applies.
			free := &Session{Name: target, SocketName: socket}
			if err := free.EnableMouseMode(); err != nil {
				t.Fatalf("EnableMouseMode: %v", err)
			}
			if got := read(); got != tc.forced {
				t.Fatalf("%s = %q after EnableMouseMode without an override, want agent-deck's default %q", tc.key, got, tc.forced)
			}
		})
	}
}
