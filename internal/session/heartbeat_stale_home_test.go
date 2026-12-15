package session

import (
	"os"
	"path/filepath"
	"testing"
)

// The heartbeat units belong to the default deck, and 'conductor setup' is
// refused under AGENT_DECK_HOME, so a custom deck must not report an
// installed heartbeat unit as stale: the hint would send the user to a
// command that refuses to run.
func TestHeartbeatDaemonStale_FalseUnderHomeOverride(t *testing.T) {
	home, _ := customDeckHost(t)
	const name = "alpha"
	svcPath, err := SystemdHeartbeatServicePath(name)
	if err != nil {
		t.Fatalf("SystemdHeartbeatServicePath: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(svcPath), 0o700); err != nil {
		t.Fatal(err)
	}
	stale := `ExecStart=/bin/bash "` + filepath.Join(home, "old", name, "heartbeat.sh") + `"` + "\n"
	if err := os.WriteFile(svcPath, []byte(stale), 0o600); err != nil {
		t.Fatal(err)
	}
	if HeartbeatDaemonStale(name) {
		t.Errorf("HeartbeatDaemonStale = true under AGENT_DECK_HOME; the default deck's unit is not this deck's to repair")
	}

	// The same unit is stale for the default deck.
	t.Setenv("AGENT_DECK_HOME", "")
	ClearUserConfigCache()
	if !HeartbeatDaemonStale(name) {
		t.Errorf("HeartbeatDaemonStale = false without AGENT_DECK_HOME for a unit naming another script")
	}
}
