package main

import (
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Repeating a pending switch finishes it with the target the first run made.
func TestResumedCrossHarnessSwitchReportsSuccess(t *testing.T) {
	result := &session.CrossHarnessSwitchResult{TargetReady: true}
	if got := crossHarnessPresentationStatus(result); got != "success" {
		t.Fatalf("status = %q, want success", got)
	}
	if got := crossHarnessPresentationStatus(&session.CrossHarnessSwitchResult{}); got != "failed" {
		t.Fatalf("status without a target = %q, want failed", got)
	}
}
