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

// The same rule through the real hook handler. The file keeps a status an
// older agent-deck understands, with the new meaning in exit_disposition
// (issue #3603 downgrade rule): a /exit is "waiting" + "exited", a /clear is
// "dead" + "conversation_switch", a SessionEnd with no reason stays "dead".
// The session package reads them back (TestIssue3603_HookFileReadBack).
func TestHookHandler_ClaudeExitWritesExitedRecord(t *testing.T) {
	for _, tc := range []struct {
		name, reason, wantStatus, wantDisposition string
	}{
		{"exit", `,"reason":"prompt_input_exit"`, "waiting", "exited"},
		{"clear", `,"reason":"clear"`, "dead", "conversation_switch"},
		{"no-reason", ``, "dead", ""},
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
				Status          string `json:"status"`
				ExitDisposition string `json:"exit_disposition"`
				Event           string `json:"event"`
			}
			if err := json.Unmarshal(data, &rec); err != nil {
				t.Fatal(err)
			}
			if rec.Status != tc.wantStatus || rec.ExitDisposition != tc.wantDisposition || rec.Event != "SessionEnd" {
				t.Fatalf("hook record = %+v, want status %q exit_disposition %q event SessionEnd",
					rec, tc.wantStatus, tc.wantDisposition)
			}
		})
	}
}

// mergeBaseClassifyTerminatedPane is the dead-pane rule of agent-deck before
// issue #3603 (internal/session/instance_status.go at 5d5bce3, Claude, no
// exit code): what an older binary makes of the hook file a newer one wrote.
func mergeBaseClassifyTerminatedPane(hookStatus string) string {
	switch hookStatus {
	case "waiting", "idle":
		return "stopped"
	case "":
		return "error" // unknown-exit
	}
	return "error"
}

// New writer, old reader: after a downgrade, the file a /exit wrote must
// still read as a clean stop, and the file a /clear or a crash wrote must
// still read as before (error once the pane is gone).
func TestHookHandler_Issue3603FileReadsCleanToOldReader(t *testing.T) {
	for _, tc := range []struct {
		name, reason, want string
	}{
		{"exit", `,"reason":"prompt_input_exit"`, "stopped"},
		{"logout", `,"reason":"logout"`, "stopped"},
		{"clear", `,"reason":"clear"`, "error"},
		{"resume", `,"reason":"resume"`, "error"},
		{"other", `,"reason":"other"`, "error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			preToolHookHome(t)
			notABackgroundWorker(t)
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			id := "issue3603-old-reader-" + tc.name
			t.Setenv("AGENTDECK_INSTANCE_ID", id)

			runHookHandlerWith(t, `{"hook_event_name":"SessionEnd","session_id":"s-3603"`+tc.reason+`}`)

			data, err := os.ReadFile(filepath.Join(getHooksDir(), id+".json"))
			if err != nil {
				t.Fatalf("hook file not written: %v", err)
			}
			var old struct { // the fields a merge-base reader decodes
				Status string `json:"status"`
			}
			if err := json.Unmarshal(data, &old); err != nil {
				t.Fatal(err)
			}
			if got := mergeBaseClassifyTerminatedPane(old.Status); got != tc.want {
				t.Fatalf("old reader: status %q -> %q, want %q", old.Status, got, tc.want)
			}
		})
	}
}
