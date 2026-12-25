package tmux

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// ExpireToolDetectionForTest clears a session's command-detection cache.
func ExpireToolDetectionForTest(s *Session) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.detectedTool = ""
	s.toolDetectedAt = time.Time{}
	s.mu.Unlock()
}

// SeedPaneInfoCacheForTest replaces the package's pane info cache with the
// supplied data and marks it fresh. Test cleanup wipes the cache back to its
// pristine zero state so concurrent or follow-on tests do not see seeded data.
//
// Production callers must use RefreshPaneInfoCache; this exists so packages
// outside internal/tmux (notably internal/ui) can drive snapshot/render tests
// without standing up a real tmux server.
func SeedPaneInfoCacheForTest(t testing.TB, info map[string]PaneInfo) {
	t.Helper()
	paneCacheMu.Lock()
	paneCacheData = info
	paneCacheTime = time.Now()
	paneCacheMu.Unlock()
	t.Cleanup(func() {
		paneCacheMu.Lock()
		paneCacheData = nil
		paneCacheTime = time.Time{}
		paneCacheMu.Unlock()
	})
}

// SeedWindowCacheForTest replaces the package's window cache with the supplied
// data and marks it fresh. Test cleanup wipes the cache back to its pristine
// zero state so concurrent or follow-on tests do not see seeded data.
//
// Production callers must use RefreshSessionCache; this exists so packages
// outside internal/tmux (notably internal/ui) can drive window-row injection
// through the real rebuildFlatItems path without standing up a real tmux
// server.
func SeedWindowCacheForTest(t testing.TB, windows map[string][]WindowInfo) {
	t.Helper()
	windowCacheMu.Lock()
	windowCacheData = windows
	windowCacheTime = time.Now()
	windowCacheMu.Unlock()
	t.Cleanup(func() {
		windowCacheMu.Lock()
		windowCacheData = nil
		windowCacheTime = time.Time{}
		windowCacheMu.Unlock()
	})
}

// ExpireStartupWindowForTest ends the session's startup window (see
// inStartupWindowLocked) so GetStatus classifies the pane from live evidence
// instead of reporting "starting".
//
// Why tests need this (issue #1720): a session leaves the startup window early
// only when a poll finds a busy indicator or a PROMPT indicator, and the shell
// prompt patterns are the literal strings "$ ", "# " and "% ". A pane running
// the developer's own login shell prints whatever prompt that shell is
// configured to print — fish, starship, powerlevel10k and friends end in "❯",
// and a dotfiles-managed zsh prompt need not contain any of the three. Those
// panes stay "starting" for the full startupStateWindow, so any test that
// asserts a tmux-derived waiting/idle/running verdict on a real shell session
// would pass or fail according to the machine's shell configuration. Ending the
// window explicitly makes the assertion about the code under test.
func ExpireStartupWindowForTest(t testing.TB, s *Session) {
	t.Helper()
	if s == nil {
		// Explicit return: t.Fatal is not a terminating call to static analysis,
		// so without it the writes below read as a possible nil dereference.
		t.Fatal("ExpireStartupWindowForTest: nil session")
		return
	}
	s.mu.Lock()
	s.startupAt = time.Time{}
	s.mu.Unlock()
}

// ExpirePaneInfoCacheForTest leaves the cache contents intact but rewinds the
// timestamp past the freshness threshold so GetCachedPaneInfo treats it as
// stale. Used to model the case where backgroundStatusUpdate hasn't run for a
// while (e.g. navigation hot-window) and the snapshot rebuild path must not
// blow away previously-known pane titles. t.Cleanup restores the timestamp
// so calling Expire alone (without a prior Seed that owns its own cleanup)
// is also safe.
func ExpirePaneInfoCacheForTest(t testing.TB) {
	t.Helper()
	paneCacheMu.Lock()
	paneCacheTime = time.Now().Add(-1 * time.Hour)
	paneCacheMu.Unlock()
	t.Cleanup(func() {
		paneCacheMu.Lock()
		paneCacheTime = time.Time{}
		paneCacheMu.Unlock()
	})
}

// SeedSessionCacheForTest replaces the default-socket session listing with the
// supplied names and marks it fresh; cleanup restores the zero state.
func SeedSessionCacheForTest(t testing.TB, names ...string) {
	t.Helper()
	data := make(map[string]int64, len(names))
	for _, n := range names {
		data[n] = time.Now().Unix()
	}
	sessionCacheMu.Lock()
	sessionCacheData = data
	sessionCacheTime = time.Now()
	sessionCacheListsDefault = true
	sessionCacheEpoch = pollStateEpoch.Load()
	sessionCacheMu.Unlock()
	t.Cleanup(func() {
		sessionCacheMu.Lock()
		sessionCacheData = nil
		sessionCacheTime = time.Time{}
		sessionCacheListsDefault = false
		sessionCacheEpoch = 0
		sessionCacheMu.Unlock()
	})
}

// StaleSocketForTest points TMUX_TMPDIR at a temp dir holding a socket file
// with no listener and returns its name, so a tmux client on it gets "no
// server running" (a missing socket file gives "error connecting" instead).
func StaleSocketForTest(t testing.TB) string {
	t.Helper()
	tmp, err := os.MkdirTemp("", "adsock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	dir := filepath.Join(tmp, fmt.Sprintf("tmux-%d", os.Getuid()))
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMUX_TMPDIR", tmp)
	name := "stale"
	l, err := net.Listen("unix", filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = l.Close()
	return name
}

// SetServerAliveForTest pins the cached IsServerAlive verdict for the next
// 5s cache window, so packages outside internal/tmux can drive the
// tmux-server-down path without killing a real server. Cleanup clears the
// cache so the next caller probes again.
func SetServerAliveForTest(t testing.TB, alive bool) {
	t.Helper()
	serverAliveMu.Lock()
	serverAliveVal = alive
	serverAliveTime = time.Now()
	serverAliveMu.Unlock()
	t.Cleanup(resetServerAliveCache)
}

func resetServerAliveCache() {
	serverAliveMu.Lock()
	serverAliveVal = true
	serverAliveTime = time.Time{}
	serverAliveMu.Unlock()
}
