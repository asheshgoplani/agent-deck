package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A refused AGENT_DECK_HOME must not move worker scratch dirs to the
// shared <TempDir>/agent-deck.
func TestWorkerScratchDirRoot_NoTempFallbackUnderRefusedHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), "deck")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(home, 0o777); err != nil { // #nosec G302 -- the unsafe home under test
		t.Fatal(err)
	}
	t.Setenv("AGENT_DECK_HOME", home)
	tmp := filepath.Clean(os.TempDir())
	if dir := workerScratchDirRoot(); strings.HasPrefix(filepath.Clean(dir), tmp+string(filepath.Separator)) {
		t.Errorf("workerScratchDirRoot() = %q under a refused home, want no temp fallback", dir)
	}
}
