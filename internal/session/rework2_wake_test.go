package session

import (
	"context"
	"errors"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Rework round 2 of PR 3487 (sealed review of cc454f93): unattended sends keep
// the messaging socket, and the wake retry is joined, narrowed to untyped
// refusals, debounced and open to reply targets.

// F1: the heartbeat script's send runs with AGENTDECK_SEND_UNATTENDED=1, so
// under send_transport = "auto" its --require-input-prompt guard covers only a
// typed fallback and the beat takes the socket.
func TestRework2HeartbeatScriptSendRunsUnattended(t *testing.T) {
	home, _, run := heartbeatScriptHarness(t, `#!/bin/bash
while [ "$1" = "-p" ]; do shift 2; done
case "$1 $2" in
  "conductor status") echo '{"conductors": [{"heartbeat": true}]}' ;;
  "session show") echo '{"status": "waiting"}' ;;
  "conductor heartbeat-tick")
    if [[ "$5" != --commit-message=* ]]; then echo '[HEARTBEAT] x'; fi ;;
  "session send") printf '%s\n' "${AGENTDECK_SEND_UNATTENDED:-unset}" >> "$HOME/sendenv" ;;
esac
`)
	if err := run(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(home, "sendenv"))
	if err != nil {
		t.Fatalf("heartbeat never sent: %v", err)
	}
	if got := strings.TrimSpace(string(data)); got != "1" {
		t.Fatalf("heartbeat send AGENTDECK_SEND_UNATTENDED = %q, want 1", got)
	}
}

// F1: the bridge heartbeat (both CLI call shapes) runs unattended; a chat
// send does not.
func TestRework2BridgeHeartbeatSendRunsUnattended(t *testing.T) {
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
        calls.append((list(cmd), kwargs.get("env")))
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
    sends = [env for cmd, env in calls if "send" in cmd]
    assert sends and all(env and env.get("AGENTDECK_SEND_UNATTENDED") == "1" for env in sends), (wait, calls)
    assert all(env.get("PATH") == bridge.os.environ.get("PATH") for env in sends), "inherited env kept"
    calls.clear()
    try:
        bridge.send_to_conductor("c", "m", profile="p", wait_for_reply=wait, response_timeout=5)
    except Exception:
        pass
    assert all(not env or "AGENTDECK_SEND_UNATTENDED" not in env for cmd, env in calls), ("chat sends are not unattended", calls)
print("OK")
`
	if out, err := osexec.Command(py, "-c", script, dir).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// F2: the daemon's shutdown stops and joins a wake retry loop that is
// sleeping out its backoff.
func TestRework2DaemonShutdownJoinsWakeRetry(t *testing.T) {
	conductor := &Instance{ID: "c", Title: "conductor-ops", Tool: "claude", Status: StatusIdle}
	prodSleep := wakeRetrySleep // the production sleep, before the fixture swaps it
	execs, _ := reworkRetryFixture(t, 1000)
	wakeRetrySleep = prodSleep
	wakeRetryBackoff = []time.Duration{time.Hour}
	dispatchAndWait(t, conductor)
	reworkWaitFor(t, wakeRetryActive)

	done := make(chan struct{})
	go func() { (&TransitionDaemon{}).shutdown(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("daemon shutdown did not return")
	}
	if wakeRetryActive() {
		t.Fatal("a wake retry loop outlived the daemon's shutdown")
	}
	if got := execs.Load(); got != 1 {
		t.Fatalf("sends = %d, want 1 (the stopped loop typed nothing)", got)
	}
}

// F3: only a refusal that typed nothing starts the retry. A timeout, a killed
// child or a send that may have typed is not retried.
func TestRework2WakeNotRetriedAfterSendThatMayHaveTyped(t *testing.T) {
	conductor := &Instance{ID: "c", Title: "conductor-ops", Tool: "claude", Status: StatusIdle}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"timeout", context.DeadlineExceeded},
		{"typed not submitted", wakeRefusalErr(1)},
		{"killed", wakeRefusalErr(-1)},
		{"plain error", errors.New("boom")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			execs, _ := reworkRetryFixture(t, 0)
			wakeNudgeExec = func(context.Context, string, ...string) error {
				execs.Add(1)
				return tc.err
			}
			dispatchAndWait(t, conductor)
			settle(t)
			if got := execs.Load(); got != 1 {
				t.Fatalf("sends = %d, want 1 (no retry after a send that may have typed)", got)
			}
		})
	}
}

// F3: a retry step that comes up later than a fresh retry-able failure stops
// the loop: only untyped refusals continue it.
func TestRework2WakeRetryStopsAfterATypedFailure(t *testing.T) {
	conductor := &Instance{ID: "c", Title: "conductor-ops", Tool: "claude", Status: StatusIdle}
	execs, _ := reworkRetryFixture(t, 0)
	wakeNudgeExec = func(context.Context, string, ...string) error {
		if execs.Add(1) == 1 {
			return wakeRefusalErr(3)
		}
		return wakeRefusalErr(1)
	}
	dispatchAndWait(t, conductor)
	settle(t)
	if got := execs.Load(); got != 2 {
		t.Fatalf("sends = %d, want 2 (refused, then one retry that may have typed, then stop)", got)
	}
}

// F3: a retry goes through the wiring nudger's debounce, so it never types a
// second wake line next to a fresh one.
func TestRework2WakeRetryGoesThroughNudgerDebounce(t *testing.T) {
	conductor := &Instance{ID: "c", Title: "conductor-ops", Tool: "claude", Status: StatusIdle}
	execs, _ := reworkRetryFixture(t, 1000)
	w := defaultWakeNudgeWiring()
	w.nudger = NewWakeNudger(time.Hour) // the fresh wake's window covers every retry step
	w.isIdle = func(*Instance, string) bool { return true }
	if sent, err := w.nudge(conductor, "", "work", wakeNudgeMessage); !sent || err != nil {
		t.Fatalf("sent=%v err=%v, want the first wake dispatched", sent, err)
	}
	w.legs.Wait(5 * time.Second)
	settle(t)
	if got := execs.Load(); got != 1 {
		t.Fatalf("sends = %d, want 1 (every retry step falls in the debounce window)", got)
	}
}

// F4: a refused reply wake to an ordinary Claude session (not a conductor,
// no wake_parents) is retried: the retry re-probes only the pane's state.
func TestRework2ReplyTargetWakeRetryProbesIdle(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, "data"))
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	orig := updateInstanceStatus.Load()
	t.Cleanup(func() { updateInstanceStatus.Store(orig) })
	updateInstanceStatus.Store(statusProbeFunc(func(*Instance) error { return nil }))

	worker := &Instance{ID: "w", Title: "worker", Tool: "claude", Status: StatusIdle}
	if isWakeTarget(worker, "") {
		t.Fatal("fixture: an ordinary session must not be a wake target without a kind")
	}
	if !wakeRetryReady(worker) {
		t.Fatal("an idle reply target is never retried")
	}
	worker.Status = StatusRunning
	if wakeRetryReady(worker) {
		t.Fatal("a retry must not type into a running turn")
	}
}

// N2 (review of 45e071b9): a refused wake's retry loop is claimed before its
// counted leg is released. Otherwise a Flush could return while the loop was
// not yet claimed, stopWakeRetries would find nothing to stop, and the loop
// would start on the fresh stop channel, unjoined. The test holds the retry
// lock, so a claim cannot happen: the leg must not be released meanwhile.
func TestRework3WakeRetryClaimedBeforeLegReleased(t *testing.T) {
	conductor := &Instance{ID: "c", Title: "conductor-ops", Tool: "claude", Status: StatusIdle}
	execs, _ := reworkRetryFixture(t, 1000)
	var legs legTracker
	wakeRetryMu.Lock()
	locked := true
	unlock := func() {
		if locked {
			locked = false
			wakeRetryMu.Unlock()
		}
	}
	defer unlock()
	if err := wakeDispatch(&legs, conductor, "work", wakeNudgeMessage); err != nil {
		t.Fatal(err)
	}
	reworkWaitFor(t, func() bool { return execs.Load() >= 1 })
	legs.Wait(300 * time.Millisecond)
	drained := legs.n.Load() == 0
	unlock()
	if drained {
		t.Fatal("the leg was released before the retry loop was claimed: a shutdown in that gap leaves the loop unjoined")
	}
	legs.Wait(5 * time.Second)
	stopWakeRetries(5 * time.Second)
	if wakeRetryActive() {
		t.Fatal("the retry loop outlived stopWakeRetries")
	}
}
