package main

import (
	"os"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/sendqueue"
)

// A send with a deadline is retried until that deadline, not only five times.
// This file uses only names that exist before the fix, so it fails there.
func TestNotReady_DeadlineAllowsMoreThanFiveAttempts(t *testing.T) {
	t.Setenv("AGENTDECK_EVENTS_BUS", "off")
	t.Setenv("AGENTDECK_SEND_WORKER_POLL", "10ms")
	t.Setenv("AGENTDECK_SEND_RETRY_BACKOFF_MAX", "20ms")
	f := newRetryFixture(t, "_test_not_ready_many_attempts")
	calls, pastes := 0, 0
	old := sendChild
	t.Cleanup(func() { sendChild = old })
	sendChild = func(_, _, _, path string) (int, func() int, error) {
		calls++
		body, code := `{"success":false,"delivery":"not_ready","submitted":false}`, 1
		if calls > 6 {
			pastes++
			body, code = `{"success":true,"submitted":true,"delivery":"submitted"}`, 0
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return 4242, func() int { return code }, nil
	}
	r := f.queue(t, sendqueue.DefaultRetryBudget, "cli")
	deliverQueuedAsync(f.profile, f.dir, r)
	if calls != 7 || pastes != 1 || r.NotReadyRefusals != 6 || r.State != sendqueue.StateSubmitted {
		t.Fatalf("calls=%d pastes=%d record=%+v", calls, pastes, r)
	}
}
