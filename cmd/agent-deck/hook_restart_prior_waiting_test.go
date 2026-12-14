package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The hook file keeps one record, so a restart's SessionStart overwrites the
// Stop before it. If that turn ended unseen, a reload must still see it: the
// restart record carries the Stop's received time as prior_waiting_ns, and a
// second restart keeps it. A restart over a running turn carries nothing.
func TestHookRestartRecordKeepsReplacedTurnTime(t *testing.T) {
	preToolHookHome(t)
	id := "restart-prior-waiting"
	path := filepath.Join(getHooksDir(), id+".json")
	prior := func() int64 {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var rec struct {
			Prior int64 `json:"prior_waiting_ns"`
		}
		if err := json.Unmarshal(data, &rec); err != nil {
			t.Fatal(err)
		}
		return rec.Prior
	}

	stopAt := time.Now().Add(-time.Minute)
	writeHookStatusReceivedAt(id, "waiting", "native", "Stop", "", doneScanResult{}, stopAt)
	writeHookStatusReceivedAt(id, "waiting", "native", "SessionStart", "", doneScanResult{}, time.Now())
	if got := prior(); got != stopAt.UnixNano() {
		t.Fatalf("SessionStart over a Stop: prior_waiting_ns = %d, want %d", got, stopAt.UnixNano())
	}
	writeHookStatusReceivedAt(id, "waiting", "native", "SessionStart", "", doneScanResult{}, time.Now())
	if got := prior(); got != stopAt.UnixNano() {
		t.Fatalf("second SessionStart: prior_waiting_ns = %d, want %d", got, stopAt.UnixNano())
	}

	// The usual Claude restart: the kill writes SessionEnd ("dead") between
	// the Stop and the SessionStart. The Stop's time must survive it.
	stopAt = time.Now().Add(-30 * time.Second)
	writeHookStatusReceivedAt(id, "waiting", "native", "Stop", "", doneScanResult{}, stopAt)
	writeHookStatusReceivedAt(id, "dead", "native", "SessionEnd", "", doneScanResult{}, time.Now())
	writeHookStatusReceivedAt(id, "waiting", "native", "SessionStart", "", doneScanResult{}, time.Now())
	if got := prior(); got != stopAt.UnixNano() {
		t.Fatalf("SessionStart after Stop, SessionEnd: prior_waiting_ns = %d, want %d", got, stopAt.UnixNano())
	}

	// Both lifecycle hooks are async, so the old process's SessionEnd can
	// land after the new SessionStart. The "dead" record keeps the time too.
	stopAt = time.Now().Add(-20 * time.Second)
	writeHookStatusReceivedAt(id, "waiting", "native", "Stop", "", doneScanResult{}, stopAt)
	writeHookStatusReceivedAt(id, "waiting", "native", "SessionStart", "", doneScanResult{}, time.Now())
	writeHookStatusReceivedAt(id, "dead", "native", "SessionEnd", "", doneScanResult{}, time.Now())
	if got := prior(); got != stopAt.UnixNano() {
		t.Fatalf("late SessionEnd after Stop, SessionStart: prior_waiting_ns = %d, want %d", got, stopAt.UnixNano())
	}

	writeHookStatusReceivedAt(id, "running", "native", "UserPromptSubmit", "", doneScanResult{}, time.Now())
	writeHookStatusReceivedAt(id, "waiting", "native", "SessionStart", "", doneScanResult{}, time.Now())
	if got := prior(); got != 0 {
		t.Fatalf("SessionStart over a running turn: prior_waiting_ns = %d, want 0", got)
	}
}
