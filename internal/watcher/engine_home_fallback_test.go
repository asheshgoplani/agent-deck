package watcher

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A refused AGENT_DECK_HOME must not move the triage dir or the clients
// file to the shared <TempDir>/agent-deck.
func TestNewEngine_NoTempFallbackUnderRefusedHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), "deck")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(home, 0o777); err != nil { // #nosec G302 -- the unsafe home under test
		t.Fatal(err)
	}
	t.Setenv("AGENT_DECK_HOME", home)
	e := NewEngine(EngineConfig{})
	defer e.cancel()
	tmp := filepath.Clean(os.TempDir()) + string(filepath.Separator)
	if strings.HasPrefix(filepath.Clean(e.cfg.TriageDir), tmp) {
		t.Errorf("TriageDir = %q under a refused home, want no temp fallback", e.cfg.TriageDir)
	}
	if strings.HasPrefix(filepath.Clean(e.cfg.ClientsPath), tmp) {
		t.Errorf("ClientsPath = %q under a refused home, want no temp fallback", e.cfg.ClientsPath)
	}
}
