package main

import (
	"testing"
	"time"
)

// A remote attach runs `agent-deck session attach <id>` over SSH on the
// remote, so that command is the only place the remote learns the user looked
// at the session. It must persist the visit like the TUI's own attach does, or
// the session stays waiting however often the user enters and leaves it.
//
// The test has no terminal, so tmux refuses the attach itself; the visit is
// recorded before the attach starts, which is what the test checks.
func TestSessionAttach_AcknowledgesWaitingSession(t *testing.T) {
	home, id := seedWaitingClaudeSession(t, noVisit, 30*time.Second)
	if got := listJSONStatus(t, home, id); got != "waiting" {
		t.Fatalf("before attach: list --json status = %q, want waiting", got)
	}

	runAgentDeck(t, home, "session", "attach", id)

	if got := listJSONStatus(t, home, id); got != "idle" {
		t.Fatalf("after attach: list --json status = %q, want idle: session attach did not record the visit", got)
	}
}
