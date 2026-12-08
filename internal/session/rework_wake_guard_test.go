package session

import (
	"context"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Rework round 1 of PR 3487: a refused conductor wake is retried (bounded
// backoff) until delivered or drained; heartbeat sends are input-prompt guarded.

func reworkRetryFixture(t *testing.T, failures int) (*atomic.Int32, *[]time.Duration) {
	t.Helper()
	origExec, origSleep, origPend, origReady, origBackoff := wakeNudgeExec, wakeRetrySleep, wakeRetryPending, wakeRetryReady, wakeRetryBackoff
	t.Cleanup(func() {
		// Restore the seams even when the wait fails, so a stuck loop does
		// not leak its stubs into later tests.
		defer func() {
			wakeNudgeExec, wakeRetrySleep, wakeRetryPending, wakeRetryReady, wakeRetryBackoff = origExec, origSleep, origPend, origReady, origBackoff
		}()
		reworkWaitFor(t, func() bool { return !wakeRetryActive() })
	})
	var execs atomic.Int32
	var sleeps []time.Duration
	wakeNudgeExec = func(_ context.Context, _ string, _ ...string) error {
		if int(execs.Add(1)) <= failures {
			return wakeRefusalErr(3) // refused before typing: session.WakeRefusedExitCode
		}
		return nil
	}
	wakeRetrySleep = func(d time.Duration) { sleeps = append(sleeps, d) }
	wakeRetryPending = func(string) bool { return true }
	wakeRetryReady = func(*Instance) bool { return true }
	wakeRetryBackoff = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}
	return &execs, &sleeps
}

func dispatchAndWait(t *testing.T, conductor *Instance) {
	t.Helper()
	var legs legTracker
	if err := wakeDispatch(&legs, conductor, "work", wakeNudgeMessage); err != nil {
		t.Fatal(err)
	}
	legs.Wait(5 * time.Second)
}

// settle waits for a conductor's retry loop (if any) to end.
func settle(t *testing.T) {
	t.Helper()
	reworkWaitFor(t, func() bool { return !wakeRetryActive() })
}

func reworkWaitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestReworkRefusedConductorWakeIsRetriedUntilDelivered(t *testing.T) {
	conductor := &Instance{ID: "c", Title: "conductor-ops", Tool: "claude", Status: StatusIdle}
	execs, _ := reworkRetryFixture(t, 2)
	dispatchAndWait(t, conductor)
	settle(t)
	if got := execs.Load(); got != 3 {
		t.Fatalf("sends = %d, want 3 (two refusals, then delivered, then stop)", got)
	}
}

func TestReworkWakeRetryIsBounded(t *testing.T) {
	conductor := &Instance{ID: "c", Title: "conductor-ops", Tool: "claude", Status: StatusIdle}
	execs, _ := reworkRetryFixture(t, 1000)
	dispatchAndWait(t, conductor)
	settle(t)
	if got := execs.Load(); got != 4 {
		t.Fatalf("sends = %d, want 1 + 3 retries", got)
	}
}

// wakeRefusalErr is the error of a `session send` child that exited with a
// status, as *exec.ExitError reports it.
type wakeRefusalErr int

func (e wakeRefusalErr) Error() string { return "exit status " + strconv.Itoa(int(e)) }
func (e wakeRefusalErr) ExitCode() int { return int(e) }

func TestReworkWakeRetryStopsWhenDrained(t *testing.T) {
	conductor := &Instance{ID: "c", Title: "conductor-ops", Tool: "claude", Status: StatusIdle}
	execs, _ := reworkRetryFixture(t, 1000)
	wakeRetryPending = func(string) bool { return false }
	dispatchAndWait(t, conductor)
	settle(t)
	if got := execs.Load(); got != 1 {
		t.Fatalf("drained record: sends = %d, want 1 (no retry)", got)
	}
}

// A step that finds the pane busy types nothing; the loop goes on to the
// next step and types there once the pane is idle again.
func TestReworkWakeRetrySkipsABusyStep(t *testing.T) {
	conductor := &Instance{ID: "c", Title: "conductor-ops", Tool: "claude", Status: StatusIdle}
	execs, _ := reworkRetryFixture(t, 1)
	var probes atomic.Int32
	wakeRetryReady = func(*Instance) bool { return probes.Add(1) > 1 }
	dispatchAndWait(t, conductor)
	settle(t)
	if got := execs.Load(); got != 2 {
		t.Fatalf("sends = %d, want 2 (refused, busy step skipped, then delivered)", got)
	}
	if got := probes.Load(); got != 2 {
		t.Fatalf("probes = %d, want 2 (one busy step, one idle step)", got)
	}
}

// The retry must not hold a one-shot process: the first refusal releases the
// counted leg.
func TestReworkWakeRetryDoesNotHoldTheLeg(t *testing.T) {
	conductor := &Instance{ID: "c", Title: "conductor-ops", Tool: "claude", Status: StatusIdle}
	reworkRetryFixture(t, 1000)
	block := make(chan struct{})
	wakeRetrySleep = func(time.Duration) { <-block }
	t.Cleanup(func() { close(block) }) // runs before the fixture cleanup (LIFO)
	var legs legTracker
	_ = wakeDispatch(&legs, conductor, "work", wakeNudgeMessage)
	done := make(chan struct{})
	go func() { legs.Wait(3 * time.Second); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Flush would wait on the retry backoff")
	}
	if legs.n.Load() != 0 {
		t.Fatal("leg still counted while retrying")
	}
}

func TestReworkHeartbeatScriptSendIsInputPromptGuarded(t *testing.T) {
	home, conductorDir, run := heartbeatScriptHarness(t, `#!/bin/bash
while [ "$1" = "-p" ]; do shift 2; done
case "$1 $2" in
  "conductor status") echo '{"conductors": [{"heartbeat": true}]}' ;;
  "session show") echo '{"status": "waiting"}' ;;
  "conductor heartbeat-tick")
    if [[ "$5" != --commit-message=* ]]; then echo '[HEARTBEAT] x'; fi ;;
  "session send") printf '%s\n' "$*" >> "$HOME/sendargs" ;;
esac
`)
	_ = conductorDir
	if err := run(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(home, "sendargs"))
	if err != nil {
		t.Fatalf("heartbeat never sent: %v", err)
	}
	if !slices.Contains(strings.Fields(string(data)), "--require-input-prompt") {
		t.Fatalf("heartbeat send lacks --require-input-prompt: %s", data)
	}
}

func TestReworkBridgeHeartbeatSendIsInputPromptGuarded(t *testing.T) {
	py := findPython3()
	if py == "" {
		t.Skip("python3 not found")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bridge.py"), []byte(conductorBridgePy), 0o644); err != nil {
		t.Fatal(err)
	}
	script := `
import sys, types
sys.modules.setdefault("toml", types.SimpleNamespace(load=lambda *a, **k: {}))
sys.path.insert(0, sys.argv[1])
import bridge
calls = []
class FakePopen:
    pid = 0
    returncode = 0
    def __init__(self, cmd, **kwargs):
        calls.append(list(cmd))
    def communicate(self, input=None, timeout=None):
        return '{"success": true, "completion": "complete", "content": "ok"}', ""
bridge.subprocess.Popen = FakePopen
bridge.get_session_status = lambda *a, **k: "idle"
for wait in (False, True):
    calls.clear()
    try:
        bridge.send_to_conductor("c", "m", profile="p", wait_for_reply=wait, response_timeout=5, source="heartbeat:c", require_input_prompt=True)
    except Exception:
        pass
    sends = [c for c in calls if "send" in c]
    assert sends and all("--require-input-prompt" in c for c in sends), (wait, calls)
    calls.clear()
    try:
        bridge.send_to_conductor("c", "m", profile="p", wait_for_reply=wait, response_timeout=5)
    except Exception:
        pass
    assert all("--require-input-prompt" not in c for c in calls), "chat sends stay unguarded"
print("OK")
`
	if out, err := osexec.Command(py, "-c", script, dir).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// Two refusals for one parent start one retry loop, not two: one idle
// conductor must not get several wake lines.
func TestReworkWakeRetryRunsOncePerParent(t *testing.T) {
	conductor := &Instance{ID: "c", Title: "conductor-ops", Tool: "claude", Status: StatusIdle}
	execs, _ := reworkRetryFixture(t, 3) // 2 first sends refused + 1 retry refused, then delivered
	gate := make(chan struct{})
	wakeRetrySleep = func(time.Duration) { <-gate }
	dispatchAndWait(t, conductor)
	dispatchAndWait(t, conductor)
	reworkWaitFor(t, func() bool { return execs.Load() == 2 })
	close(gate)
	reworkWaitFor(t, func() bool { return !wakeRetryActive() })
	if got := execs.Load(); got > 4 {
		t.Fatalf("sends = %d: a second retry loop ran for the same parent", got)
	}
}
