package tmux

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// unsafeDeckHome sets AGENT_DECK_HOME to a world-writable directory, which
// fails the home's safety check, so every data path under it fails to
// resolve.
func unsafeDeckHome(t *testing.T) {
	t.Helper()
	home := filepath.Join(t.TempDir(), "deck")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(home, 0o777); err != nil { // #nosec G302 -- the unsafe home under test
		t.Fatal(err)
	}
	t.Setenv("AGENT_DECK_HOME", home)
}

func underTemp(p string) bool {
	tmp := filepath.Clean(os.TempDir())
	return p == tmp || strings.HasPrefix(filepath.Clean(p), tmp+string(filepath.Separator))
}

// A custom deck whose home is refused must not fall back to the shared
// <TempDir>/agent-deck: that would run it against state other users and
// decks can reach.
func TestDeckHome_LogAndBadgeDirsNoTempFallback(t *testing.T) {
	unsafeDeckHome(t)
	t.Setenv(badgeUpdatesDirEnv, "")
	if dir := LogDir(); underTemp(dir) {
		t.Errorf("LogDir() = %q under a refused home, want no temp fallback", dir)
	}
	if dir := BadgeUpdatesDir(); underTemp(dir) {
		t.Errorf("BadgeUpdatesDir() = %q under a refused home, want no temp fallback", dir)
	}
}
