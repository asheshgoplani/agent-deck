package harness

import (
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

func TestSeparateDeckHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME"} {
		t.Setenv(key, filepath.Join(home, key))
	}
	deck := filepath.Join(home, "second deck")
	t.Setenv("AGENT_DECK_HOME", deck)
	for name, resolve := range map[string]func() (string, error){"config": agentpaths.ConfigDir, "data": agentpaths.DataDir, "cache": agentpaths.CacheDir} {
		got, err := resolve()
		if err != nil || got != deck {
			t.Errorf("%s directory = %q, %v, want %q", name, got, err, deck)
		}
	}
}
