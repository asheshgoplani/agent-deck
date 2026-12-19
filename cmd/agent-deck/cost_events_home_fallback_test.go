package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A refused AGENT_DECK_HOME must not send cost events to the shared
// <TempDir>/agent-deck.
func TestGetCostEventsDir_NoTempFallbackUnderRefusedHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), "deck")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(home, 0o777); err != nil { // #nosec G302 -- the unsafe home under test
		t.Fatal(err)
	}
	t.Setenv("AGENT_DECK_HOME", home)
	tmp := filepath.Clean(os.TempDir())
	if dir := getCostEventsDir(); strings.HasPrefix(filepath.Clean(dir), tmp+string(filepath.Separator)) {
		t.Errorf("getCostEventsDir() = %q under a refused home, want no temp fallback", dir)
	}
}
