package main

import (
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/sendqueue"
)

// A queued send whose deadline has passed is not typed, whatever the target's
// tool: a worker started long after the send was queued (after a reboot, or
// by the notify daemon) finds the target idle and must not deliver a message
// nobody expects any more. The record fails with nothing typed.
func TestQueuedSendPastItsDeadlineIsNotTyped(t *testing.T) {
	t.Setenv("AGENTDECK_SEND_WORKER_POLL", "20ms")
	t.Setenv("AGENTDECK_SEND_LAND_WINDOW", "300ms")
	f := newRetryFixture(t, "_test_send_past_deadline") // an idle shell: no rule of its own holds a send
	starts := stubChild(t, 0)                           // a child, if one is started, types and submits
	rec := f.queue(t, -sendqueue.DefaultRetryBudget, "cli")
	// The target is idle before the worker looks, so only the deadline
	// stands between the send and the pane.
	for limit := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		status, _ := fetchHookDrivenStatus(f.profile, f.target.ID)
		if !shouldWaitForIdle(f.target.Tool, status) {
			break
		}
		if time.Now().After(limit) {
			t.Fatalf("the target never read idle (status %q)", status)
		}
	}

	deliverQueued(f.profile, f.dir, rec)

	got, err := sendqueue.Load(f.dir, rec.SendID)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(starts()); n != 0 || got.Attempts != 0 {
		t.Fatalf("a send past its deadline was typed: %d child starts, attempts %d, state %q", n, got.Attempts, got.State)
	}
	if got.State != sendqueue.StateFailed || !got.Final() || !strings.Contains(got.Reason, "retry budget ran out") {
		t.Fatalf("record = state %q reason %q; want failed because the retry budget ran out", got.State, got.Reason)
	}
}
