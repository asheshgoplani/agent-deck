package sessionstatus

import (
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// TestIssue3416_DeriveAntigravityMatchesClaude verifies that the shared
// sessionstatus.Derive hook->status derivation (used by web read-path and
// snapshot refresh) treats antigravity identically to claude and gemini.
func TestIssue3416_DeriveAntigravityMatchesClaude(t *testing.T) {
	if !IsHookEmittingTool("antigravity") {
		t.Fatalf("IsHookEmittingTool(%q) = false, want true", "antigravity")
	}

	now := time.Unix(1_796_274_500, 0).UTC()
	priors := []session.Status{session.StatusIdle, session.StatusWaiting, session.StatusRunning, session.StatusStopped}
	hooks := []*session.HookStatus{
		{Status: "running", Event: "UserPromptSubmit", UpdatedAt: now.Add(-5 * time.Second)},
		{Status: "running", Event: "PreInvocation", UpdatedAt: now.Add(-5 * time.Second)},
		{Status: "waiting", Event: "Stop", UpdatedAt: now.Add(-5 * time.Second)},
		{Status: "waiting", Event: "Stop", UpdatedAt: now.Add(-10 * time.Minute)}, // stale
		{Status: "dead", Event: "SessionEnd", UpdatedAt: now.Add(-5 * time.Second)},
	}

	for _, prior := range priors {
		for _, hook := range hooks {
			for _, ack := range []bool{false, true} {
				for _, allowStale := range []bool{false, true} {
					want := Derive(Input{
						Tool:              "claude",
						PriorStatus:       prior,
						Hook:              hook,
						Acknowledged:      ack,
						Now:               now,
						AllowStaleWaiting: allowStale,
					})
					got := Derive(Input{
						Tool:              "antigravity",
						PriorStatus:       prior,
						Hook:              hook,
						Acknowledged:      ack,
						Now:               now,
						AllowStaleWaiting: allowStale,
					})
					if got != want {
						t.Errorf("Derive(antigravity, prior=%s, hook=%s/%s, ack=%v, stale=%v) = %+v, want %+v (claude parity)",
							prior, hook.Status, hook.Event, ack, allowStale, got, want)
					}
				}
			}
		}
	}
}
