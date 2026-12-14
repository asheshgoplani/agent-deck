package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Issue #3603: Claude Code's SessionEnd carries a reason. A user who quits
// (/exit, Ctrl-D: prompt_input_exit; logout) ends the session cleanly, so the
// hook must not record it as "dead" (which the dead pane turns into error).
// /clear and /resume end the conversation but the process keeps running at its
// prompt. Anything else, including an unknown or non-string reason, keeps the
// crash-capable "dead".
func TestMapHookEventToStatus_ClaudeSessionEndReason(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload string
		want    string
	}{
		{"exit", `{"hook_event_name":"SessionEnd","reason":"prompt_input_exit"}`, "exited"},
		{"logout", `{"hook_event_name":"SessionEnd","reason":"logout"}`, "exited"},
		{"clear keeps the live process at its prompt", `{"hook_event_name":"SessionEnd","reason":"clear"}`, "waiting"},
		{"resume keeps the live process at its prompt", `{"hook_event_name":"SessionEnd","reason":"resume"}`, "waiting"},
		{"other", `{"hook_event_name":"SessionEnd","reason":"other"}`, "dead"},
		{"no reason", `{"hook_event_name":"SessionEnd"}`, "dead"},
		{"empty reason", `{"hook_event_name":"SessionEnd","reason":""}`, "dead"},
		{"unknown reason", `{"hook_event_name":"SessionEnd","reason":"bypass_permissions_disabled"}`, "dead"},
		{"reason only matches exactly", `{"hook_event_name":"SessionEnd","reason":"Prompt_Input_Exit "}`, "dead"},
		{"non-string reason", `{"hook_event_name":"SessionEnd","reason":{"x":"prompt_input_exit"}}`, "dead"},
		{"array reason", `{"hook_event_name":"SessionEnd","reason":["logout"]}`, "dead"},
		{"reason on another event is ignored", `{"hook_event_name":"Stop","reason":"prompt_input_exit"}`, "waiting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var p hookPayload
			if err := json.Unmarshal([]byte(tc.payload), &p); err != nil {
				t.Fatalf("payload must decode (a bad reason must never break the status path): %v", err)
			}
			if got := mapHookEventToStatus(p); got != tc.want {
				t.Fatalf("mapHookEventToStatus(%s) = %q, want %q", tc.payload, got, tc.want)
			}
		})
	}
}

// The same rule through the real hook handler: a /exit writes "exited" to the
// instance's hook file, a SessionEnd with no reason still writes "dead".
func TestHookHandler_ClaudeExitWritesExitedRecord(t *testing.T) {
	for _, tc := range []struct {
		name, reason, want string
	}{
		{"exit", `,"reason":"prompt_input_exit"`, "exited"},
		{"no-reason", ``, "dead"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			preToolHookHome(t)
			notABackgroundWorker(t)
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			id := "issue3603-" + tc.name
			t.Setenv("AGENTDECK_INSTANCE_ID", id)

			runHookHandlerWith(t, `{"hook_event_name":"SessionEnd","session_id":"s-3603"`+tc.reason+`}`)

			data, err := os.ReadFile(filepath.Join(getHooksDir(), id+".json"))
			if err != nil {
				t.Fatalf("hook file not written: %v", err)
			}
			var rec struct {
				Status string `json:"status"`
				Event  string `json:"event"`
			}
			if err := json.Unmarshal(data, &rec); err != nil {
				t.Fatal(err)
			}
			if rec.Status != tc.want || rec.Event != "SessionEnd" {
				t.Fatalf("hook record = %+v, want status %q event SessionEnd", rec, tc.want)
			}
		})
	}
}
