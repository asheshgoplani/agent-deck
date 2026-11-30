package tmux

import (
	"os/exec"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// themeStylesOf returns the window-level window-style and window-active-style
// of the session's current window on the private test server (empty when the
// option is unset there).
func themeStylesOf(t *testing.T, socket, name string) (string, string) {
	t.Helper()
	read := func(opt string) string {
		out, err := exec.Command("tmux", "-L", socket, "show-options", "-w", "-q", "-v", "-t", name, opt).CombinedOutput()
		require.NoError(t, err, "show-options %s: %s", opt, out)
		return strings.TrimSpace(string(out))
	}
	return read("window-style"), read("window-active-style")
}

func requireThemeStyles(t *testing.T, socket, name, wantWin, wantActive, when string) {
	t.Helper()
	ws, was := themeStylesOf(t, socket, name)
	if ws != wantWin || was != wantActive {
		t.Fatalf("%s: window-style / window-active-style = %q / %q, want %q / %q", when, ws, was, wantWin, wantActive)
	}
}

// QA-1: a live session painted light (theme = "light") kept bg=#f9f9f9 after
// the theme key was removed from config.toml; only a session restart cleared
// it. The next use of the same live session (attach runs EnsureConfigured)
// must bring the window styles in line with the config, without a restart.
func TestThemeRefresh_QA1_ThemeKeyRemovedClearsLiveSession(t *testing.T) {
	requireTmux(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("COLORFGBG", "")
	writeThemeConfig(t, home, "light")

	socket, _ := makeIsolatedServer(t)
	s := NewSession("qa1-live", t.TempDir())
	s.SocketName = socket
	require.NoError(t, s.Start(""))
	s.EnsureConfigured()
	requireThemeStyles(t, socket, s.Name, "bg=#f9f9f9", "bg=#f9f9f9", "theme = light")

	// The user removes the theme key by hand; the session stays up.
	writeThemeConfig(t, home, "")
	s.EnsureConfigured()
	requireThemeStyles(t, socket, s.Name, "", "", "theme key removed, live session used again")

	// And back: the light background returns on the next use.
	writeThemeConfig(t, home, "light")
	s.EnsureConfigured()
	requireThemeStyles(t, socket, s.Name, "bg=#f9f9f9", "bg=#f9f9f9", "theme = light again")
}

// QA-1, after an agent-deck restart: the tmux session survived, painted light
// by the earlier process; the new process reconnects it lazily and configures
// it on first use. That first EnsureConfigured must clear the stale light
// background when config.toml no longer has a theme key.
func TestThemeRefresh_QA1_ReconnectedSessionClearsStaleLight(t *testing.T) {
	requireTmux(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("COLORFGBG", "")
	writeThemeConfig(t, home, "light")

	socket, _ := makeIsolatedServer(t)
	first := NewSession("qa1-reconnect", t.TempDir())
	first.SocketName = socket
	require.NoError(t, first.Start(""))
	requireThemeStyles(t, socket, first.Name, "bg=#f9f9f9", "bg=#f9f9f9", "theme = light")

	writeThemeConfig(t, home, "")
	s := ReconnectSessionLazy(first.Name, first.DisplayName, first.WorkDir, "", "idle")
	s.SocketName = socket
	s.EnsureConfigured()
	requireThemeStyles(t, socket, s.Name, "", "", "theme key removed, reconnected session configured")
}

// QA-1, pinned at the tmux call: when the theme key is removed, the refresh
// sends "set-option -t <session> -u window-style" and "-u window-active-style"
// (an empty style is an unset, not a skipped option), and the light style the
// earlier write put on the live session is gone afterwards.
func TestThemeRefresh_QA1_KeyRemovedSendsUnsetForBothWindowStyles(t *testing.T) {
	requireTmux(t)
	cfg := newThemeCfg("light")
	s, socket := newThemeTestSession(t, "qa1-unset", cfg)

	var mu sync.Mutex
	var calls [][]string
	s.themeRunner = func(args []string) error {
		mu.Lock()
		calls = append(calls, append([]string(nil), args...))
		mu.Unlock()
		return runBoundedRun(socket, args...)
	}

	require.NoError(t, s.Start(""))
	require.NoError(t, s.RefreshTheme())
	requireThemeStyles(t, socket, s.Name, "bg=#f9f9f9", "bg=#f9f9f9", "theme = light")

	mu.Lock()
	calls = nil
	mu.Unlock()
	cfg.set(themeUnset)
	require.NoError(t, s.RefreshTheme())

	mu.Lock()
	got := calls
	mu.Unlock()
	require.Len(t, got, 1, "removing the theme key must cause exactly one tmux write")
	joined := " " + strings.Join(got[0], " ") + " "
	for _, opt := range []string{"window-style", "window-active-style"} {
		want := " set-option -t " + s.Name + " -u " + opt + " "
		require.Contains(t, joined, want, "theme key removed: the write must unset %s", opt)
	}
	require.NotContains(t, joined, "bg=#f9f9f9", "theme key removed: the write must not set the light style again")
	requireThemeStyles(t, socket, s.Name, "", "", "theme key removed, after the unset write")
}
