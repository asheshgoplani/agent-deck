package ratelimitproof

import (
	"os"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/testutil"
)

// TestMain isolates HOME, the XDG dirs and the tmux socket like every
// package, then either runs the tests or, in a child started by one of
// them (childScenarioEnv set), runs that one update-check step.
func TestMain(m *testing.M) {
	os.Exit(runTestMain(m))
}

func runTestMain(m *testing.M) int {
	if scenario := os.Getenv(childScenarioEnv); scenario != "" {
		// The parent test already gave the child a temp HOME and cache.
		return runChildScenario(scenario)
	}
	cleanupHome := testutil.IsolateHome()
	defer cleanupHome()
	cleanupTmux := testutil.IsolateTmuxSocket()
	defer cleanupTmux()
	return m.Run()
}
