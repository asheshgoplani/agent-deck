package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// pi sends no hook while one tool call runs, so a long call (a Gradle build, a
// remote shell, a sleep) leaves the turn_start "running" record to age out of
// the 2 minute hook window, and the session reads "waiting" mid-work. The
// extension's tool_heartbeat refreshes that record. It is no status edge: it
// only renews a "running" record of the same run, so a heartbeat that arrives
// late can never turn a finished turn back into running.

func piHeartbeat(run string) string {
	return piEdge("tool_heartbeat", run)
}

// backdatePiHookStatus makes the status file look secs seconds old, as it does
// when a tool call has run that long since the last hook.
func backdatePiHookStatus(t *testing.T, instanceID string, secs int64) {
	t.Helper()
	path := filepath.Join(session.GetHooksDir(), instanceID+".json")
	m := piHookStatusFile(t, instanceID)
	m["ts"] = time.Now().Unix() - secs
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func hookTS(t *testing.T, m map[string]any) int64 {
	t.Helper()
	ts, ok := m["ts"].(float64)
	if !ok {
		t.Fatalf("status file has no ts: %v", m)
	}
	return int64(ts)
}

func TestHookHandler_PiToolHeartbeatRefreshesARunningRecordOfTheSameRun(t *testing.T) {
	piHookEnv(t, "inst-pi-hb")
	runHookHandlerWith(t, piEdge("turn_start", "run-A"))
	backdatePiHookStatus(t, "inst-pi-hb", 300)
	before := piHookStatusFile(t, "inst-pi-hb")

	runHookHandlerWith(t, piHeartbeat("run-A"))

	after := piHookStatusFile(t, "inst-pi-hb")
	if age := time.Now().Unix() - hookTS(t, after); age > 5 {
		t.Errorf("heartbeat left the record %ds old, want it renewed", age)
	}
	for _, k := range []string{"status", "event", "pi_run_id", "turn_seq", "received_at_ns", "settles"} {
		if !reflect.DeepEqual(before[k], after[k]) {
			t.Errorf("heartbeat changed %s: %v -> %v (it must only renew the time)", k, before[k], after[k])
		}
	}
	if after["status"] != "running" || after["event"] != "turn_start" {
		t.Errorf("status/event = %v/%v, want running/turn_start", after["status"], after["event"])
	}
}

func TestHookHandler_PiToolHeartbeatNeverRevivesAFinishedTurn(t *testing.T) {
	piHookEnv(t, "inst-pi-hb-late")
	runHookHandlerWith(t, piEdge("turn_start", "run-A"))
	runHookHandlerWith(t, piEdge("turn_end", "run-A"))
	backdatePiHookStatus(t, "inst-pi-hb-late", 300)
	before := piHookStatusFile(t, "inst-pi-hb-late")

	runHookHandlerWith(t, piHeartbeat("run-A"))

	after := piHookStatusFile(t, "inst-pi-hb-late")
	if !reflect.DeepEqual(before, after) {
		t.Errorf("a heartbeat after turn_end changed the record:\nbefore %v\nafter  %v", before, after)
	}
	if after["status"] != "waiting" {
		t.Errorf("status = %v, want waiting", after["status"])
	}
}

func TestHookHandler_PiToolHeartbeatOfAnotherRunIsIgnored(t *testing.T) {
	piHookEnv(t, "inst-pi-hb-other")
	runHookHandlerWith(t, piEdge("turn_start", "run-B"))
	backdatePiHookStatus(t, "inst-pi-hb-other", 300)
	before := piHookStatusFile(t, "inst-pi-hb-other")

	runHookHandlerWith(t, piHeartbeat("run-A"))

	if after := piHookStatusFile(t, "inst-pi-hb-other"); !reflect.DeepEqual(before, after) {
		t.Errorf("a heartbeat of run-A renewed run-B's record:\nbefore %v\nafter  %v", before, after)
	}
}

func TestHookHandler_PiToolHeartbeatWithoutAStatusFileWritesNothing(t *testing.T) {
	piHookEnv(t, "inst-pi-hb-none")

	runHookHandlerWith(t, piHeartbeat("run-A"))

	if _, err := os.Stat(filepath.Join(session.GetHooksDir(), "inst-pi-hb-none.json")); err == nil {
		t.Error("a heartbeat with no record created a status file")
	}
}
