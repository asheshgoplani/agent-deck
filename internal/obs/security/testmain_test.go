package security

import (
	"os"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

func TestMain(m *testing.M) {
	os.Exit(runTestMain(m))
}

// runTestMain holds the real TestMain body so the cleanup defers run (os.Exit
// skips deferred calls).
func runTestMain(m *testing.M) int {
	// Every probe here reads injected fixture roots; isolating HOME is the
	// backstop in case one ever falls back to the real home.
	cleanupHome := testutil.IsolateHome()
	defer cleanupHome()
	cleanupTmux := testutil.IsolateTmuxSocket()
	defer cleanupTmux()
	return m.Run()
}
