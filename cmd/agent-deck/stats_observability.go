package main

import (
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/retention"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// observabilityRetentionPolicy maps [observability] onto the retention
// windows. (red stub)
func observabilityRetentionPolicy(o session.ObservabilitySettings) retention.Policy {
	return retention.Policy{}
}

// pruneObservability is the startup retention run. (red stub)
func pruneObservability(state *statedb.StateDB, profileDir string, o session.ObservabilitySettings, now time.Time) (retention.Result, error) {
	return retention.Result{}, nil
}
