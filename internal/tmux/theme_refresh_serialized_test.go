package tmux

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// themeCfg is a per-test stand-in for config.toml's theme key, read through
// the session's injected themeResolver.
type themeCfg struct{ v atomic.Value }

func newThemeCfg(theme string) *themeCfg {
	c := &themeCfg{}
	c.v.Store(theme)
	return c
}
func (c *themeCfg) set(theme string) { c.v.Store(theme) }
func (c *themeCfg) get() string      { return c.v.Load().(string) }

// newThemeTestSession builds a session on a private tmux server whose theme
// comes from cfg (the injected per-session resolver), not from config.toml.
func newThemeTestSession(t *testing.T, name string, cfg *themeCfg) (*Session, string) {
	t.Helper()
	socket, _ := makeIsolatedServer(t)
	return newThemeTestSessionOn(t, socket, name, cfg), socket
}

// newThemeTestSessionOn is newThemeTestSession on an existing private server.
func newThemeTestSessionOn(t *testing.T, socket, name string, cfg *themeCfg) *Session {
	t.Helper()
	s := NewSession(name, t.TempDir())
	s.SocketName = socket
	s.themeResolver = cfg.get
	return s
}

// Codex major 1: refreshes were not serialized across the tmux write and the
// applied-state update. A stale ApplyThemeOptions (it read theme = light just
// before the key was removed) racing an EnsureConfigured that read the new
// config could write last, so the live session ended light while the config
// had no theme. The two must end on the newest config.
func TestThemeRefresh_ConcurrentRefreshesEndOnNewestConfig(t *testing.T) {
	requireTmux(t)
	cfg := newThemeCfg(themeUnset)
	s, socket := newThemeTestSession(t, "theme-race", cfg)

	var stall atomic.Bool
	entered := make(chan struct{})
	release := make(chan struct{})
	s.themeResolver = func() string {
		v := cfg.get()
		if stall.CompareAndSwap(true, false) {
			close(entered)
			<-release
		}
		return v
	}

	require.NoError(t, s.Start(""))
	s.EnsureConfigured()
	requireThemeStyles(t, socket, s.Name, "", "", "no theme key")

	// The settings save paints light; its resolver read stalls after it
	// returned "light".
	cfg.set("light")
	stall.Store(true)
	applyDone := make(chan error, 1)
	go func() { applyDone <- s.ApplyThemeOptions() }()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("ApplyThemeOptions never read the theme through the session's resolver")
	}

	// The theme key is removed and the session is attached again.
	cfg.set(themeUnset)
	refreshDone := make(chan struct{})
	go func() { s.EnsureConfigured(); close(refreshDone) }()
	// Serialized, the refresh waits for the stalled write; unserialized it
	// finishes first. Either way release the stalled write afterwards.
	select {
	case <-refreshDone:
	case <-time.After(500 * time.Millisecond):
	}
	close(release)
	require.NoError(t, <-applyDone)
	select {
	case <-refreshDone:
	case <-time.After(10 * time.Second):
		t.Fatal("EnsureConfigured did not return")
	}

	requireThemeStyles(t, socket, s.Name, "", "", "after both refreshes (config has no theme key)")
}

// Codex major 2: Start recorded the theme as applied before its batched
// option write ran, and ignored that write's error, so a failed write was
// never repaired. A failed write must leave nothing recorded, errors from
// ApplyThemeOptions/RefreshTheme reach the caller, and the next refresh
// writes the styles.
func TestThemeRefresh_FailedWriteIsNotRecordedAndRetried(t *testing.T) {
	requireTmux(t)
	cfg := newThemeCfg("light")
	s, socket := newThemeTestSession(t, "theme-fail", cfg)

	var failNext atomic.Bool
	var writes atomic.Int32
	errInjected := errors.New("injected tmux failure")
	s.themeRunner = func(args []string) error {
		writes.Add(1)
		if failNext.CompareAndSwap(true, false) {
			return errInjected
		}
		return runBoundedRun(socket, args...)
	}

	// Start's batched option write fails: Start returns that error (round 1
	// Codex major: it was logged and Start succeeded), records nothing, and
	// does not leave the half-configured session running.
	failNext.Store(true)
	require.ErrorIs(t, s.Start(""), errInjected, "Start must return its failed option write")
	require.Equal(t, int32(1), writes.Load(), "Start must write the theme through the session's runner")
	s.themeMu.Lock()
	applied := s.themeApplied
	s.themeMu.Unlock()
	require.False(t, applied, "a failed Start write must not be recorded as applied")
	alive, err := s.ProbeExists()
	require.NoError(t, err)
	require.False(t, alive, "Start failed: the session it created must be torn down, not left unowned")

	// The retried Start writes the theme, and the next refresh needs no write.
	require.NoError(t, s.Start(""))
	requireThemeStyles(t, socket, s.Name, "bg=#f9f9f9", "bg=#f9f9f9", "retried Start after the failed write")
	s.EnsureConfigured()
	requireThemeStyles(t, socket, s.Name, "bg=#f9f9f9", "bg=#f9f9f9", "refresh after the retried Start")

	// An error from ApplyThemeOptions reaches the caller and clears the
	// record, so an unchanged config is still written again.
	cfg.set("dark")
	failNext.Store(true)
	require.ErrorIs(t, s.ApplyThemeOptions(), errInjected)
	requireThemeStyles(t, socket, s.Name, "bg=#f9f9f9", "bg=#f9f9f9", "after the failed ApplyThemeOptions")
	require.NoError(t, s.RefreshTheme())
	requireThemeStyles(t, socket, s.Name, "default", "default", "refresh after the failed ApplyThemeOptions")

	// RefreshTheme returns its own write error too.
	cfg.set("light")
	failNext.Store(true)
	require.ErrorIs(t, s.RefreshTheme(), errInjected)
	require.NoError(t, s.RefreshTheme())
	requireThemeStyles(t, socket, s.Name, "bg=#f9f9f9", "bg=#f9f9f9", "refresh after the failed refresh")

	// With the config unchanged and the last write recorded, a refresh
	// costs no tmux call.
	before := writes.Load()
	require.NoError(t, s.RefreshTheme())
	require.Equal(t, before, writes.Load(), "an unchanged, recorded theme must not be written again")
}

// Guard for the fix above: a batch that failed only because the session's
// command already exited (the session is gone) is not an option failure.
// Start must not turn it into its own error, or the caller's spawn check
// could no longer report the real cause (#2099 dies-before-pane paths).
func TestThemeRefresh_StartBatchFailedOnGoneSessionKeepsStartOK(t *testing.T) {
	requireTmux(t)
	s, socket := newThemeTestSession(t, "theme-gone", newThemeCfg("light"))
	s.themeRunner = func(args []string) error {
		// The pane's command exited before the batch reached tmux.
		require.NoError(t, runBoundedRun(socket, "kill-session", "-t", s.Name))
		return errors.New("can't find session")
	}
	require.NoError(t, s.Start(""), "a gone session is reported by the spawn check, not as an option failure")
	s.themeMu.Lock()
	applied := s.themeApplied
	s.themeMu.Unlock()
	require.False(t, applied, "a failed write must not be recorded even when Start goes on")
}

// Codex major 3: the test hook was a package global, so two sessions (or two
// parallel tests) shared it. The resolver is per session: two sessions with
// different resolvers, refreshed in parallel, each end on their own theme.
// Run with -race as well.
func TestThemeRefresh_ResolverIsPerSession(t *testing.T) {
	requireTmux(t)
	light, socket := newThemeTestSession(t, "theme-per-light", newThemeCfg("light"))
	dark := newThemeTestSessionOn(t, socket, "theme-per-dark", newThemeCfg("dark"))

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, s := range []*Session{light, dark} {
		wg.Add(1)
		go func(s *Session) {
			defer wg.Done()
			errs <- s.Start("")
		}(s)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	for i := 0; i < 5; i++ {
		for _, s := range []*Session{light, dark} {
			wg.Add(1)
			go func(s *Session, i int) {
				defer wg.Done()
				if i%2 == 0 {
					s.EnsureConfigured()
				} else {
					_ = s.ApplyThemeOptions()
				}
			}(s, i)
		}
	}
	wg.Wait()

	requireThemeStyles(t, socket, light.Name, "bg=#f9f9f9", "bg=#f9f9f9", "session with the light resolver")
	requireThemeStyles(t, socket, dark.Name, "default", "default", "session with the dark resolver")
}

// Codex major 4: the applied record ignored which window styles
// OptionOverrides kept out of the write. With window-style overridden the
// theme was recorded as fully applied, so removing the override on the live
// session never brought the theme's window-style back.
func TestThemeRefresh_OverrideRemovedOnLiveSessionWritesStyle(t *testing.T) {
	requireTmux(t)
	cfg := newThemeCfg("light")
	s, socket := newThemeTestSession(t, "theme-override", cfg)
	s.OptionOverrides = map[string]string{"window-style": "bg=#000000"}

	require.NoError(t, s.Start(""))
	s.EnsureConfigured()
	requireThemeStyles(t, socket, s.Name, "bg=#000000", "bg=#f9f9f9", "window-style overridden")

	// The override goes away on the live session; the theme is unchanged.
	s.OptionOverrides = nil
	s.EnsureConfigured()
	requireThemeStyles(t, socket, s.Name, "bg=#f9f9f9", "bg=#f9f9f9", "override removed")

	// And an override added later is left alone by refreshes.
	s.OptionOverrides = map[string]string{"window-active-style": "bg=#111111"}
	themeTmux(t, socket, "set-option", "-t", s.Name, "window-active-style", "bg=#111111")
	cfg.set("dark")
	s.EnsureConfigured()
	requireThemeStyles(t, socket, s.Name, "default", "bg=#111111", "dark theme with window-active-style overridden")
}

func themeTmux(t *testing.T, socket string, args ...string) {
	t.Helper()
	tmuxCtl(t, socket)(args...)
}

// The status bar pass (ConfigureStatusBar: Start, first EnsureConfigured)
// writes status-style from its own theme read. It is serialized with the
// theme writes too: a stale status bar pass must not land after a newer
// ApplyThemeOptions.
func TestThemeRefresh_StatusBarPassSerializedWithThemeWrites(t *testing.T) {
	requireTmux(t)
	cfg := newThemeCfg("light")
	s, socket := newThemeTestSession(t, "theme-status", cfg)

	var stall atomic.Bool
	entered := make(chan struct{})
	release := make(chan struct{})
	s.themeResolver = func() string {
		v := cfg.get()
		if stall.CompareAndSwap(true, false) {
			close(entered)
			<-release
		}
		return v
	}
	require.NoError(t, s.Start(""))

	// A status bar pass reads theme = light and stalls.
	stall.Store(true)
	barDone := make(chan struct{})
	go func() { s.ConfigureStatusBar(); close(barDone) }()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		close(release)
		t.Fatal("ConfigureStatusBar never read the theme through the session's resolver")
	}

	// The theme key is removed and the settings save applies it.
	cfg.set(themeUnset)
	applyDone := make(chan error, 1)
	go func() { applyDone <- s.ApplyThemeOptions() }()
	var applyErr error
	applied := false
	select {
	case applyErr = <-applyDone:
		applied = true
	case <-time.After(500 * time.Millisecond):
	}
	close(release)
	<-barDone
	if !applied {
		select {
		case applyErr = <-applyDone:
		case <-time.After(10 * time.Second):
			t.Fatal("ApplyThemeOptions did not return")
		}
	}
	require.NoError(t, applyErr)

	out := tmuxCtl(t, socket)("show-options", "-q", "-v", "-t", s.Name, "status-style")
	require.Equal(t, "bg=#1a1b26,fg=#a9b1d6", out, "status-style must follow the newest config (no theme key), not the stale status bar pass")
	requireThemeStyles(t, socket, s.Name, "", "", "window styles after the settings save")
}

// Round 2 Claude minor: ConfigureStatusBar (SyncTmuxDisplayName, a title
// rename) writes status-style from its own theme read, outside the record.
// If that read was a theme the config has since left, the record must not
// make the next refresh skip: the status bar must follow the config again.
func TestThemeRefresh_StatusBarPassClearsRecord(t *testing.T) {
	requireTmux(t)
	cfg := newThemeCfg("light")
	s, socket := newThemeTestSession(t, "theme-status-rec", cfg)
	require.NoError(t, s.Start(""))
	s.EnsureConfigured()
	statusStyle := func() string {
		return tmuxCtl(t, socket)("show-options", "-q", "-v", "-t", s.Name, "status-style")
	}
	require.Equal(t, "bg=#e9e9ec,fg=#343b58", statusStyle(), "light recorded")

	// The config goes dark for a moment and a title rename repaints the bar.
	cfg.set("dark")
	s.ConfigureStatusBar()
	require.Equal(t, "bg=#1a1b26,fg=#a9b1d6", statusStyle(), "status bar pass painted dark")

	// Back to light (the recorded theme): the refresh must write it again.
	cfg.set("light")
	require.NoError(t, s.RefreshTheme())
	require.Equal(t, "bg=#e9e9ec,fg=#343b58", statusStyle(), "status-style must follow the config after a status bar pass")
	requireThemeStyles(t, socket, s.Name, "bg=#f9f9f9", "bg=#f9f9f9", "window styles")
}
