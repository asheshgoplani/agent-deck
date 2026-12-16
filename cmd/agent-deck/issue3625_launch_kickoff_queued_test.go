package main

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3625: when an Antigravity launch queues its -m kickoff (agy waiting
// at its workspace-trust menu), launch must not claim "(message sent)" and
// its --json must say the message is pending, queued, and why — a warning,
// not a failure: the session started and the kickoff is durably queued.

func TestIssue3625_LaunchLineSaysKickoffQueued(t *testing.T) {
	kq := &session.KickoffQueued{Menu: send.AntigravityMenuWorkspaceTrust}
	got := launchKickoffSuffix(false, kq)
	if strings.Contains(got, "message sent") || !strings.Contains(got, "queued") || !strings.Contains(got, "workspace-trust") {
		t.Fatalf("launch line suffix = %q, want it to say the message is queued behind the workspace-trust prompt", got)
	}
}

func TestIssue3625_LaunchJSONReportsQueuedKickoff(t *testing.T) {
	trust := &session.LaunchWarning{Code: session.WarningFolderNotTrusted, Hint: "h"}
	jsonData := map[string]interface{}{
		"success":         true,
		"message":         "task",
		"message_pending": false,
		"warnings":        []*session.LaunchWarning{trust},
	}
	addKickoffQueuedJSON(jsonData, &session.KickoffQueued{Menu: send.AntigravityMenuWorkspaceTrust})

	if jsonData["success"] != true {
		t.Fatalf("success = %v; the session started, the kickoff is queued", jsonData["success"])
	}
	if jsonData["message_pending"] != true || jsonData["message_queued"] != true {
		t.Fatalf("message_pending=%v message_queued=%v, want both true", jsonData["message_pending"], jsonData["message_queued"])
	}
	if jsonData["message_blocked_by"] != send.AntigravityMenuWorkspaceTrust {
		t.Fatalf("message_blocked_by = %v, want %q", jsonData["message_blocked_by"], send.AntigravityMenuWorkspaceTrust)
	}
	ws, _ := jsonData["warnings"].([]*session.LaunchWarning)
	if len(ws) != 2 || ws[0] != trust || ws[1].Code != session.WarningKickoffQueued {
		t.Fatalf("warnings = %+v, want the trust warning kept and a %s warning added", ws, "KICKOFF_QUEUED")
	}
}

// A kickoff that was typed reads exactly as before.
func TestIssue3625_LaunchOutputUnchangedWhenTyped(t *testing.T) {
	if got := launchKickoffSuffix(false, nil); got != " (message sent)" {
		t.Fatalf("suffix = %q", got)
	}
	if got := launchKickoffSuffix(true, nil); got != " (message sent with --no-wait)" {
		t.Fatalf("suffix = %q", got)
	}
	jsonData := map[string]interface{}{"message_pending": false}
	addKickoffQueuedJSON(jsonData, nil)
	if len(jsonData) != 1 || jsonData["message_pending"] != false {
		t.Fatalf("json = %+v, want unchanged", jsonData)
	}
}
