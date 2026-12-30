package update

import "testing"

func TestAgentDeckHomeDisablesUpdates(t *testing.T) {
	t.Setenv("AGENT_DECK_HOME", t.TempDir())
	if AutomaticUpdatesOff(true) == "" {
		t.Fatal("automatic updates allowed with custom home")
	}
}
