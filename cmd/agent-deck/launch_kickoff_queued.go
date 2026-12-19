package main

import "github.com/asheshgoplani/agent-deck/internal/session"

// Issue #3625: an Antigravity start whose -m kickoff was queued (agy waiting
// at a sign-in or workspace-trust menu) is a started session with a pending
// message, not a failure and not "(message sent)". Launch exits 0, like a
// --no-wait launch or a group-queued launch whose message is also pending, and
// says what blocks the message.

// launchKickoffSuffix is what the human launch line says about the -m message.
func launchKickoffSuffix(noWait bool, kq *session.KickoffQueued) string {
	if kq != nil {
		return " (message queued: waiting at " + kq.Blocker() + "; answer it in the session and the message is typed once the composer is ready)"
	}
	if noWait {
		return " (message sent with --no-wait)"
	}
	return " (message sent)"
}

// addKickoffQueuedJSON records a queued kickoff in a --json result:
// message_pending and message_queued true, message_blocked_by the menu
// ("" when the composer simply did not appear in time), and a
// KICKOFF_QUEUED entry appended to warnings. A nil kq changes nothing.
func addKickoffQueuedJSON(jsonData map[string]interface{}, kq *session.KickoffQueued) {
	if kq == nil {
		return
	}
	jsonData["message_pending"] = true
	jsonData["message_queued"] = true
	jsonData["message_blocked_by"] = kq.Menu
	warnings, _ := jsonData["warnings"].([]*session.LaunchWarning)
	jsonData["warnings"] = append(warnings, kq.LaunchWarning())
}
