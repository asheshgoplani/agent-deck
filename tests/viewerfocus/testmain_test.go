// Package viewerfocus drives `agent-deck session focus --attach` end to end
// (#3653): the real binary against real tmux clients on a private socket.
// It lives in its own package so it builds against any agent-deck tree,
// which is what makes it a red-on-base reproduction of the bug.
package viewerfocus

import (
	"os"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/testutil"
	"github.com/asheshgoplani/agent-deck/tests/eval/harness"
)

func TestMain(m *testing.M) {
	// Pin the Go caches before HOME moves: the harness builds the binary
	// with `go build`, which would otherwise start from an empty cache.
	testutil.PinGoCaches()
	cleanupHome := testutil.IsolateHome()
	cleanupTmux := testutil.IsolateTmuxSocket()
	code := m.Run()
	harness.RemoveBuildArtifacts()
	cleanupTmux()
	cleanupHome()
	os.Exit(code)
}
