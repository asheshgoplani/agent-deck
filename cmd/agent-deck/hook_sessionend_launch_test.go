package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

type issue3603Record struct {
	Status          string `json:"status"`
	ExitDisposition string `json:"exit_disposition"`
	Event           string `json:"event"`
	TurnSeq         uint64 `json:"turn_seq"`
	ReceivedAtNS    int64  `json:"received_at_ns"`
	LaunchToken     string `json:"launch_token"`
}

func readIssue3603Record(t *testing.T, id string) issue3603Record {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(getHooksDir(), id+".json"))
	if err != nil {
		t.Fatalf("hook file not written: %v", err)
	}
	var rec issue3603Record
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// Review round 2 (finding 3), writer side: the handler copies the launch's
// AGENTDECK_LAUNCH_TOKEN into the record, so a reader binds the /exit to the
// launch that wrote it. A later launch's token makes the same record a
// previous process's, and a malformed value is never written.
func TestHookHandler_Issue3603RecordCarriesLaunchToken(t *testing.T) {
	preToolHookHome(t)
	notABackgroundWorker(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	id := "issue3603-launch-writer"
	t.Setenv("AGENTDECK_INSTANCE_ID", id)
	token := session.IssueLaunchTokenForTest(id)
	t.Setenv(session.LaunchTokenEnv, token)

	runHookHandlerWith(t, `{"hook_event_name":"SessionEnd","session_id":"s-3603","reason":"prompt_input_exit"}`)
	if rec := readIssue3603Record(t, id); rec.LaunchToken != token {
		t.Fatalf("launch_token = %q, want %q", rec.LaunchToken, token)
	}
	if !session.HookCleanExitOfCurrentLaunch(id, session.ReadHookStatusFile(id)) {
		t.Fatal("the current launch's /exit was not read as its clean exit")
	}
	session.IssueLaunchTokenForTest(id) // the next spawn
	if session.HookCleanExitOfCurrentLaunch(id, session.ReadHookStatusFile(id)) {
		t.Fatal("a previous launch's /exit was read as the new launch's clean exit")
	}

	t.Setenv(session.LaunchTokenEnv, "not-a-token; rm -rf /")
	runHookHandlerWith(t, `{"hook_event_name":"SessionEnd","session_id":"s-3603","reason":"prompt_input_exit"}`)
	if rec := readIssue3603Record(t, id); rec.LaunchToken != "" {
		t.Fatalf("malformed launch token written: %q", rec.LaunchToken)
	}
}

// Review round 2 (finding 6): Stop -> SessionEnd -> SessionStart on our
// side, for a quit, a conversation switch and a crash. The Stop's completed
// turn is counted once (turn_seq) and carried unchanged through the
// SessionEnd and the next SessionStart: a SessionEnd, the decoded
// conversation switch included, never counts as a completed turn. Each
// SessionEnd reads back as its disposition: exited, a switch (waiting from
// SessionEnd), or dead.
func TestHookHandler_Issue3603StopSessionEndSessionStart(t *testing.T) {
	for _, tc := range []struct {
		name, reason, wantStatus, wantDisposition, wantRead string
		wantSwitch                                          bool
	}{
		{"quit", "prompt_input_exit", "waiting", "exited", session.HookStatusExited, false},
		{"switch", "clear", "dead", "conversation_switch", "waiting", true},
		{"crash", "other", "dead", "", "dead", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			preToolHookHome(t)
			notABackgroundWorker(t)
			t.Setenv("CLAUDE_CONFIG_DIR", "")
			id := "issue3603-sequence-" + tc.name
			t.Setenv("AGENTDECK_INSTANCE_ID", id)
			t.Setenv(session.LaunchTokenEnv, session.IssueLaunchTokenForTest(id))

			runHookHandlerWith(t, `{"hook_event_name":"Stop","session_id":"s-3603"}`)
			stop := readIssue3603Record(t, id)
			if stop.Status != "waiting" || stop.TurnSeq == 0 || stop.ExitDisposition != "" {
				t.Fatalf("Stop record = %+v, want a counted waiting turn", stop)
			}

			runHookHandlerWith(t, `{"hook_event_name":"SessionEnd","session_id":"s-3603","reason":"`+tc.reason+`"}`)
			end := readIssue3603Record(t, id)
			if end.Status != tc.wantStatus || end.ExitDisposition != tc.wantDisposition || end.Event != "SessionEnd" {
				t.Fatalf("SessionEnd record = %+v, want status %q exit_disposition %q", end, tc.wantStatus, tc.wantDisposition)
			}
			if end.TurnSeq != stop.TurnSeq {
				t.Fatalf("SessionEnd turn_seq = %d, want the Stop's %d (not a completed turn)", end.TurnSeq, stop.TurnSeq)
			}
			hs := session.ReadHookStatusFile(id)
			if hs == nil || hs.Status != tc.wantRead || session.HookConversationSwitch(hs.Status, hs.Event) != tc.wantSwitch {
				t.Fatalf("SessionEnd read back as %+v, want %q (switch %v)", hs, tc.wantRead, tc.wantSwitch)
			}

			runHookHandlerWith(t, `{"hook_event_name":"SessionStart","session_id":"s-3603-next","source":"`+tc.reason+`"}`)
			start := readIssue3603Record(t, id)
			if start.TurnSeq != stop.TurnSeq || start.ExitDisposition != "" {
				t.Fatalf("SessionStart record = %+v, want turn_seq %d carried and no disposition", start, stop.TurnSeq)
			}
		})
	}
}
