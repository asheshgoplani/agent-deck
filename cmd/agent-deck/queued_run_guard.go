package main

// Issue #3625: an Antigravity -m kickoff its start could not type goes to the
// send queue bound to the run that started it (sendqueue.Record.RunToken, a
// tmux.Session.RunToken). It is typed only into that run, at most once:
//
//   - the worker checks the run before every attempt and fails the send
//     untyped once the run is gone or replaced (a stop, a restart, an exited
//     process such as "No, exit" at agy's trust menu, a new start with or
//     without a new -m);
//   - the delivering child rechecks at each guarded batch, including Enter.
//     A refusal after a paste must never trigger a retry.
//   - whenever such a send ends without a confirmed typing, the session's
//     parent gets one urgent record saying so.

import (
	"errors"
	"os"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/sendqueue"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// kickoffDroppedReason starts the reason of a run-bound send the worker
// dropped because its run ended.
const kickoffDroppedReason = "dropped, not typed: the run it was queued for ended"

// queuedRunToken reads the run in a session's pane; tests replace it.
var queuedRunToken = func(inst *session.Instance) (string, error) {
	ts := inst.GetTmuxSession()
	if ts == nil {
		return "", tmux.ErrRunGone
	}
	return ts.RunToken()
}

// Run checks of a run-bound send (queuedRunCheck).
const (
	runSame    = iota // the run that queued it is still up
	runEnded          // gone or replaced: drop the send untyped
	runUnknown        // tmux could not be read: do not type this round
)

// queuedRunCheck reports whether the run a send is bound to (token) is still
// up, gone or replaced (and how), or cannot be read now.
func queuedRunCheck(inst *session.Instance, token string) (int, string) {
	current, err := queuedRunToken(inst)
	switch {
	case errors.Is(err, tmux.ErrRunGone):
		return runEnded, "the session was stopped or its process exited"
	case err != nil:
		return runUnknown, ""
	case current != token:
		return runEnded, "the session was restarted or started again"
	}
	return runSame, ""
}

// queuedRunEnded is queuedRunCheck for callers that only refuse an ended run.
func queuedRunEnded(inst *session.Instance, token string) (bool, string) {
	check, how := queuedRunCheck(inst, token)
	return check == runEnded, how
}

// queuedRunRefusal returns why the child cannot type. A legacy worker
// without a send ID has no run binding. Once given an ID we must be able
// to read its record to distinguish an ordinary send from a kickoff.
func queuedRunRefusal(storage *session.Storage, ts *tmux.Session) string {
	sendID := os.Getenv(queueSendIDEnv)
	if sendID == "" {
		return ""
	}
	if storage == nil {
		return "cannot verify the queued send without storage"
	}
	rec, err := sendqueue.Load(sendQueueDir(storage), sendID)
	if err != nil || rec.SendID != sendID {
		return "cannot verify the queued send record"
	}
	if rec.RunToken == "" {
		return ""
	}
	current, err := ts.RunToken()
	switch {
	case errors.Is(err, tmux.ErrRunGone):
		return "the run it was queued for ended (the session was stopped or its process exited)"
	case err != nil:
		return "cannot confirm the run it was queued for: " + err.Error()
	case current != rec.RunToken:
		return "the run it was queued for ended (the session was restarted or started again)"
	}
	return ""
}

// kickoffEndReason maps a final run-bound send to why its parent is told,
// or "" when it was typed (no notice).
func kickoffEndReason(r *sendqueue.Record) string {
	switch {
	case r.State == sendqueue.StateCancelled:
		return session.KickoffEndCancel
	case r.State == sendqueue.StateFailed && strings.HasPrefix(r.Reason, kickoffDroppedReason):
		return session.KickoffEndRunEnded
	case r.State == sendqueue.StateFailed && (strings.Contains(r.Reason, "retry budget") || strings.Contains(r.Reason, "deadline passed")):
		return session.KickoffEndBudget
	case r.State == sendqueue.StateFailed:
		return session.KickoffEndFailed
	case r.State == sendqueue.StateUncertain,
		r.State == sendqueue.StateTyped && strings.HasPrefix(r.Reason, "outcome unknown"):
		return session.KickoffEndUnknown
	}
	return ""
}

// notifyKickoffNotTyped tells the session's parent that its run-bound queued
// kickoff ended without a confirmed typing; tests replace it.
var notifyKickoffNotTyped = func(profile string, r *sendqueue.Record, why string) {
	instances, release, err := openSessionInstances(profile)
	defer release()
	if err != nil {
		return
	}
	if inst := instanceByID(instances, r.SessionID); inst != nil {
		session.NotifyParentKickoffNotTyped(profile, inst, r.SendID, why)
	}
}

// finishRunBoundSend runs once when a run-bound send becomes final.
func finishRunBoundSend(profile string, r *sendqueue.Record) {
	if r.RunToken == "" {
		return
	}
	if why := kickoffEndReason(r); why != "" {
		notifyKickoffNotTyped(profile, r, why)
	}
}
