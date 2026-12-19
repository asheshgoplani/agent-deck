package main

import (
	"encoding/json"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3603: the SessionEnd reason mapping is keyed on the event name, not
// on the harness, so Gemini CLI and Kimi Code CLI payloads go through it too.
//
// Gemini CLI (packages/core/src/hooks/types.ts) declares the reasons exit,
// clear, logout, prompt_input_exit and other. Its /clear fires SessionEnd
// "clear" and then SessionStart "clear" in the same, still running process,
// so "waiting" is right. Its "exit" is fired by the exit cleanup, which runs
// for /quit but also after a fatal error and on SIGINT/SIGTERM/SIGHUP, so it
// cannot tell a user quit from a crash: it deliberately stays "dead".
//
// Kimi Code CLI documents no SessionEnd reason (its matcher is "exit" or
// "archive"); neither value is a Claude reason, so Kimi stays "dead".
func TestMapHookEventToStatus_SessionEndReasonOtherHarnesses(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload string
		want    string
	}{
		// Gemini CLI: hook_event_name "SessionEnd", no client_type.
		{"gemini prompt_input_exit", `{"hook_event_name":"SessionEnd","session_id":"g-1","cwd":"/p","reason":"prompt_input_exit"}`, "exited"},
		{"gemini logout", `{"hook_event_name":"SessionEnd","session_id":"g-1","cwd":"/p","reason":"logout"}`, "exited"},
		{"gemini clear keeps the live process at its prompt", `{"hook_event_name":"SessionEnd","session_id":"g-1","cwd":"/p","reason":"clear"}`, "waiting"},
		{"gemini exit is deliberately not mapped (also fired after a fatal error or signal)", `{"hook_event_name":"SessionEnd","session_id":"g-1","cwd":"/p","reason":"exit"}`, "dead"},
		{"gemini other", `{"hook_event_name":"SessionEnd","session_id":"g-1","cwd":"/p","reason":"other"}`, "dead"},
		{"gemini no reason", `{"hook_event_name":"SessionEnd","session_id":"g-1","cwd":"/p"}`, "dead"},
		{"gemini reason on SessionStart is ignored", `{"hook_event_name":"SessionStart","session_id":"g-1","source":"clear","reason":"prompt_input_exit"}`, "waiting"},

		// Kimi Code CLI: client_type "kimi_code_cli".
		{"kimi prompt_input_exit", `{"hook_event_name":"SessionEnd","session_id":"k-1","client_type":"kimi_code_cli","reason":"prompt_input_exit"}`, "exited"},
		{"kimi logout", `{"hook_event_name":"SessionEnd","session_id":"k-1","client_type":"kimi_code_cli","reason":"logout"}`, "exited"},
		{"kimi clear", `{"hook_event_name":"SessionEnd","session_id":"k-1","client_type":"kimi_code_cli","reason":"clear"}`, "waiting"},
		{"kimi exit is not a Claude reason", `{"hook_event_name":"SessionEnd","session_id":"k-1","client_type":"kimi_code_cli","reason":"exit"}`, "dead"},
		{"kimi archive is not a Claude reason", `{"hook_event_name":"SessionEnd","session_id":"k-1","client_type":"kimi_code_cli","reason":"archive"}`, "dead"},
		{"kimi other", `{"hook_event_name":"SessionEnd","session_id":"k-1","client_type":"kimi_code_cli","reason":"other"}`, "dead"},
		{"kimi no reason (as documented today)", `{"hook_event_name":"SessionEnd","session_id":"k-1","client_type":"kimi_code_cli"}`, "dead"},
		{"kimi interrupt reason is not a SessionEnd reason", `{"hook_event_name":"Interrupt","session_id":"k-1","client_type":"kimi_code_cli","reason":"prompt_input_exit"}`, "waiting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var p hookPayload
			if err := json.Unmarshal([]byte(tc.payload), &p); err != nil {
				t.Fatalf("payload must decode: %v", err)
			}
			if got := mapHookEventToStatus(p); got != tc.want {
				t.Fatalf("mapHookEventToStatus(%s) = %q, want %q", tc.payload, got, tc.want)
			}
		})
	}
}

// What a Gemini SessionEnd leaves in the hook file: the status an older
// agent-deck already understands, plus the optional exit_disposition.
func TestHookRecordOnDisk_GeminiSessionEnd(t *testing.T) {
	for _, tc := range []struct {
		name            string
		reason          string
		wantStatus      string
		wantDisposition string
	}{
		{"gemini clear is written as dead with a conversation switch", "clear", "dead", session.HookExitDispositionSwitch},
		{"gemini exit is written as plain dead", "exit", "dead", ""},
		{"gemini prompt_input_exit is written as waiting with exited", "prompt_input_exit", "waiting", session.HookExitDispositionExited},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := hookPayload{HookEventName: "SessionEnd", Reason: json.RawMessage(`"` + tc.reason + `"`)}
			status := mapHookEventToStatus(p)
			gotStatus, gotDisposition := hookRecordOnDisk(status, p.HookEventName)
			if gotStatus != tc.wantStatus || gotDisposition != tc.wantDisposition {
				t.Fatalf("hookRecordOnDisk(%q, SessionEnd) = (%q, %q), want (%q, %q)",
					status, gotStatus, gotDisposition, tc.wantStatus, tc.wantDisposition)
			}
			// Read back, the pair gives the in-memory status again.
			if back := session.HookRecordStatus(gotStatus, gotDisposition); back != status {
				t.Fatalf("HookRecordStatus(%q, %q) = %q, want %q", gotStatus, gotDisposition, back, status)
			}
		})
	}
}
