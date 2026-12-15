package main

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/update"
)

// The com.agentdeck.* launch agents are host-wide units of the default deck:
// an update run from a custom AGENT_DECK_HOME must not reload them.
func TestAgentDeckHome_UpdateDoesNotRebootstrapLaunchAgents(t *testing.T) {
	t.Setenv(agentpaths.HomeEnv, t.TempDir())
	called := false
	orig := rebootstrapLaunchAgentsSeam
	rebootstrapLaunchAgentsSeam = func(update.RebootstrapOptions) (update.RebootstrapResult, error) {
		called = true
		return update.RebootstrapResult{}, nil
	}
	t.Cleanup(func() { rebootstrapLaunchAgentsSeam = orig })

	out := captureStdout(t, func() {
		if err := rebootstrapLaunchAgentsOn("darwin", slog.Default()); err != nil {
			t.Errorf("rebootstrapLaunchAgentsOn: %v", err)
		}
	})
	if called {
		t.Fatal("launch agents were re-registered from a custom AGENT_DECK_HOME")
	}
	if !strings.Contains(out, "Skipped") || !strings.Contains(out, agentpaths.HomeEnv) {
		t.Fatalf("output %q does not explain the skip", out)
	}

	t.Setenv(agentpaths.HomeEnv, "")
	_ = captureStdout(t, func() { _ = rebootstrapLaunchAgentsOn("darwin", slog.Default()) })
	if !called {
		t.Fatal("default deck: launch agents were not re-registered")
	}
}
