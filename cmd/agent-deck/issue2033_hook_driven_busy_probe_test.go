package main

import (
	"testing"
)

// Regression for #2033: the send verification loop only knows a target is
// mid-turn (message queued, no interrupt) through hookDrivenBusy, the probe
// handleSessionSend wires into targetBusyByHook. The loop tests use a fake
// probe, so nothing pinned the real one: it must re-read the hook file from
// disk (a fresh CLI process has no watcher), report busy for a running turn,
// idle-but-known for a finished one, and "unknown" (never idle) when there is
// no hook signal at all.
func TestRegression_Issue2033_HookDrivenBusyProbe(t *testing.T) {
	cases := []struct {
		name      string
		event     string // "" = write no hook file
		status    string
		wantBusy  bool
		wantKnown bool
	}{
		{"turn_running_is_busy", "UserPromptSubmit", "running", true, true},
		{"turn_finished_is_known_idle", "Stop", "waiting", false, true},
		{"no_hook_file_is_unknown_not_idle", "", "", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inst := setupDeferTest(t, "_test_2033_probe")
			if tc.event != "" {
				seedDeferHookFile(t, inst.ID, tc.event, inst.ClaudeSessionID, tc.status)
			}
			busy, known := hookDrivenBusy(inst)
			if busy != tc.wantBusy || known != tc.wantKnown {
				t.Fatalf("hookDrivenBusy = (busy=%v, known=%v), want (busy=%v, known=%v)", busy, known, tc.wantBusy, tc.wantKnown)
			}
		})
	}

	if busy, known := hookDrivenBusy(nil); busy || known {
		t.Fatalf("hookDrivenBusy(nil) = (%v, %v), want (false, false)", busy, known)
	}
}
