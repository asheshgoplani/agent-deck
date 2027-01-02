package main

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/sendqueue"
)

// waitForIdleTarget waits until the fixture's target reads idle, so that only
// the deadline stands between a send and the pane.
func waitForIdleTarget(t *testing.T, f retryFixture) {
	t.Helper()
	for limit := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		status, _ := fetchHookDrivenStatus(f.profile, f.target.ID)
		if !shouldWaitForIdle(f.target.Tool, status) {
			return
		}
		if time.Now().After(limit) {
			t.Fatalf("the target never read idle (status %q)", status)
		}
	}
}

// stubSendChildren replaces the worker's normal child and its release child.
// Both type and submit, except the normal child of the send busyID, which is
// refused before typing (a blocked composer) every time. It returns the
// number of children, of both kinds, started for a send.
func stubSendChildren(t *testing.T, dir, busyID string) func(sendID string) int {
	t.Helper()
	var mu sync.Mutex
	started := map[string]int{}
	child := func(release bool) func(profile, id, message, resultPath string) (int, func() int, error) {
		return func(_, _, _, resultPath string) (int, func() int, error) {
			mu.Lock()
			started[resultPath]++
			mu.Unlock()
			result, code := `{"success":true,"submitted":true,"delivery":"submitted","confirmation":"confirmed"}`, 0
			if !release && busyID != "" && resultPath == sendqueue.ResultPath(dir, busyID) {
				result, code = `{"success":false,"delivery":"composer_blocked","error":"composer not safe"}`, 1
			}
			_ = os.WriteFile(resultPath, []byte(result), 0o600)
			return 4242, func() int { return code }, nil
		}
	}
	prevChild, prevRelease := sendChild, sendChildRelease
	sendChild, sendChildRelease = child(false), child(true)
	t.Cleanup(func() { sendChild, sendChildRelease = prevChild, prevRelease })
	return func(sendID string) int {
		mu.Lock()
		defer mu.Unlock()
		return started[sendqueue.ResultPath(dir, sendID)]
	}
}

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
	waitForIdleTarget(t, f)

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

// `session queue release` skips the queue's wait and backoff, not the
// deadline: an entry past it is not typed for a person either. That holds at
// the front of the queue, where the worker answers for its own entry, and
// behind an entry that keeps the worker busy, where it answers for a later
// one. Either way no child is started for the entry, and it fails with the
// reason. Cancelling such an entry works as before, in both places.
func TestQueueControlOfASendPastItsDeadline(t *testing.T) {
	t.Setenv("AGENTDECK_SEND_WORKER_POLL", "3s") // the entry in front stays in its backoff
	t.Setenv("AGENTDECK_SEND_LAND_WINDOW", "300ms")
	for i, tc := range []struct {
		name, op       string
		behind         bool
		outcome, state string
	}{
		{"release at the front", "release", false, "refused", sendqueue.StateFailed},
		{"release behind a busy entry", "release", true, "refused", sendqueue.StateFailed},
		{"cancel at the front", "cancel", false, "cancelled", sendqueue.StateCancelled},
		{"cancel behind a busy entry", "cancel", true, "cancelled", sendqueue.StateCancelled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRetryFixture(t, fmt.Sprintf("_test_queue_control_past_deadline_%d", i)) // an idle shell
			waitForIdleTarget(t, f)
			busyID := ""
			if tc.behind {
				busyID = f.queue(t, time.Hour, "cli").SendID
				time.Sleep(5 * time.Millisecond) // ids sort by the millisecond: the expired entry is the later one
			}
			expired := f.queue(t, -sendqueue.DefaultRetryBudget, "cli")
			expiredID := expired.SendID // the worker owns the record it is given
			children := stubSendChildren(t, f.dir, busyID)

			worker := make(chan struct{})
			if tc.behind {
				busy, err := sendqueue.Load(f.dir, busyID)
				if err != nil {
					t.Fatal(err)
				}
				go func() { deliverQueuedAsync(f.profile, f.dir, busy); close(worker) }()
				t.Cleanup(func() {
					// Stop the worker before the temp dirs go: cancel the entry
					// it is busy with, which is inside its deadline.
					_ = requestQueueControl(f.dir, busyID, "cancel")
					select {
					case <-worker:
					case <-time.After(20 * time.Second):
						t.Error("the worker did not stop after its busy entry was cancelled")
					}
				})
				// The worker is busy once the entry in front was refused: it
				// then waits out a backoff of 3 s or more.
				for limit := time.Now().Add(30 * time.Second); children(busyID) == 0; time.Sleep(20 * time.Millisecond) {
					if time.Now().After(limit) {
						t.Fatal("the worker never attempted the entry in front")
					}
				}
			}
			if err := requestQueueControl(f.dir, expiredID, tc.op); err != nil {
				t.Fatal(err)
			}
			if !tc.behind {
				// The request is there before the worker first looks.
				go func() { deliverQueuedAsync(f.profile, f.dir, expired); close(worker) }()
			}
			result := waitQueueControlResult(t, f.dir, expiredID, 15*time.Second)
			if !tc.behind {
				select {
				case <-worker:
				case <-time.After(20 * time.Second):
					t.Fatal("the worker kept going after it answered for its only entry")
				}
			}

			got, err := sendqueue.Load(f.dir, expiredID)
			if err != nil {
				t.Fatal(err)
			}
			if n := children(expiredID); n != 0 || got.Attempts != 0 {
				t.Fatalf("%s of a send past its deadline typed it: %d child starts, attempts %d, state %q, outcome %q", tc.op, n, got.Attempts, got.State, result.Outcome)
			}
			if result.Outcome != tc.outcome || got.State != tc.state || !got.Final() {
				t.Fatalf("%s of a send past its deadline: outcome %q (%s), state %q; want outcome %q and the final state %q", tc.op, result.Outcome, result.Reason, got.State, tc.outcome, tc.state)
			}
			if tc.op == "release" && (!strings.Contains(result.Reason, "retry budget ran out") || !strings.Contains(got.Reason, "retry budget ran out")) {
				t.Fatalf("release answered %q and left the reason %q; want both to say that the retry budget ran out", result.Reason, got.Reason)
			}
			if tc.behind {
				if front, err := sendqueue.Load(f.dir, busyID); err != nil || front.State != sendqueue.StateQueued {
					t.Fatalf("the entry in front changed with the %s of the one behind it: %+v %v", tc.op, front, err)
				}
			}
		})
	}
}
