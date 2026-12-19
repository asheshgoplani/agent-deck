// Issue #3625: an Antigravity -m kickoff that cannot be typed at start.
//
// `agent-deck launch <dir> -c antigravity -m "<task>"` into a folder agy has
// not trusted puts agy at its "Do you trust the contents of this project?"
// menu. The kickoff wait used to sit there for send.DefaultAgentReadyTimeout,
// then fail the launch and drop the message; answering the menu later left an
// empty composer, and the parent never heard of it.
//
// Now the kickoff wait refuses a setup menu at once (send.PromptGates
// RefuseOpenMenu), and a menu, or a timeout while the pane still runs, hands
// the kickoff to the durable send queue through the queued-start sink
// (deliverQueuedMessage, core.EnqueueQueuedStartMessage). The send worker, a
// separate process the sink starts, types it once agy shows its composer: the
// queued send is guarded, so at a menu its `session send` child refuses with
// "no keys typed" and the queue retries within its budget. The parent gets one
// urgent inbox record saying which menu blocks the child. A pane whose
// process exited fails the start as before, without the 10-minute wait.
package session

import (
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// WarningKickoffQueued is the launch warning code for a kickoff that went to
// the send queue instead of being typed at start.
const WarningKickoffQueued = "KICKOFF_QUEUED"

// KickoffQueued describes an Antigravity -m kickoff that StartWithMessage
// handed to the send queue instead of typing it.
type KickoffQueued struct {
	// Menu is the setup menu the pane was waiting at: send.AntigravityMenu*
	// ("workspace-trust", "sign-in", "setup"), or "" when the composer did
	// not appear in time without a menu Agent Deck recognizes.
	Menu string
}

// KickoffQueued reports whether the last StartWithMessage queued its kickoff
// rather than typing it, and why. nil means it was typed (or there was none).
func (i *Instance) KickoffQueued() *KickoffQueued {
	return i.kickoffQueued
}

// Blocker is a short, fixed description of what holds the kickoff back.
func (kq *KickoffQueued) Blocker() string {
	switch kq.Menu {
	case send.AntigravityMenuWorkspaceTrust:
		return "Antigravity's workspace-trust prompt"
	case send.AntigravityMenuSignIn:
		return "Antigravity's sign-in prompt"
	case send.AntigravityMenuSetup:
		return "Antigravity's first-run setup prompt"
	}
	return "Antigravity's composer, which did not appear in time"
}

// Hint says what the operator does next.
func (kq *KickoffQueued) Hint() string {
	if kq.Menu == "" {
		return "the -m message is queued; check the session for a sign-in, workspace-trust or setup prompt; it is typed once the composer is ready"
	}
	return fmt.Sprintf("the -m message is queued; answer the %s prompt in the session and it is typed once the composer is ready", kq.Menu)
}

// LaunchWarning is the KICKOFF_QUEUED warning for launch --json.
func (kq *KickoffQueued) LaunchWarning() *LaunchWarning {
	return &LaunchWarning{Code: WarningKickoffQueued, Hint: kq.Hint()}
}

// agentReadyWait is the readiness wait sendMessageWhenReady uses; tests
// replace it to play a pane that never shows the composer.
var agentReadyWait = send.WaitForAgentReady

// newKickoffNotifier builds the notifier for the parent's record; tests
// replace its wake wiring.
var newKickoffNotifier = NewTransitionNotifier

// notifyKickoffBlocked tells the parent that a child's kickoff is queued
// behind a setup menu; tests replace it to observe the call.
var notifyKickoffBlocked = notifyParentKickoffBlocked

// kickoffRunToken reads the run in the instance's pane (tmux.Session.RunToken);
// tests replace it.
var kickoffRunToken = func(i *Instance) (string, error) {
	if i.tmuxSession == nil {
		return "", fmt.Errorf("tmux session not initialized")
	}
	return i.tmuxSession.RunToken()
}

// KickoffRunToken is the run a kickoff being queued belongs to: set only while
// the queued-message sink runs for an Antigravity kickoff, "" for any other
// queued message (a group-queued start's -m waits for its spawn as before).
func (i *Instance) KickoffRunToken() string {
	return i.kickoffRunToken
}

// queueAntigravityKickoff handles a failed Antigravity kickoff wait. A pane
// whose process exited fails the start. Otherwise (a setup menu, or no
// composer in time while the pane runs) the exact message goes to the send
// queue bound to this run (runToken, read before the wait), the parent is
// told, and the start succeeds with KickoffQueued set. The queued send is
// typed only into this run: a stop, restart, exit or new start drops it
// untyped and tells the parent. If it cannot be queued the start fails as
// before.
func (i *Instance) queueAntigravityKickoff(message, runToken string, waitErr error) error {
	if errors.Is(waitErr, send.ErrPaneExited) {
		return fmt.Errorf("Antigravity exited before its composer was ready (for example after \"No, exit\" at its workspace-trust prompt); the -m message was not sent: %w", waitErr)
	}
	// The run must still be the one the kickoff waited on: a kickoff is
	// never queued for a run it was not started with.
	current, err := kickoffRunToken(i)
	switch {
	case errors.Is(err, tmux.ErrRunGone):
		return fmt.Errorf("Antigravity exited before its composer was ready; the -m message was not sent: %v (%w)", err, waitErr)
	case err != nil:
		return fmt.Errorf("waiting for agent to be ready: %w; the -m message was not sent: cannot identify the session's run to queue it for: %v", waitErr, err)
	case runToken != "" && current != runToken:
		return fmt.Errorf("waiting for agent to be ready: %w; the -m message was not sent: the session was restarted while it waited", waitErr)
	}
	kq := &KickoffQueued{}
	var menuErr *send.AntigravityMenuError
	if errors.As(waitErr, &menuErr) {
		kq.Menu = menuErr.Menu
	}
	profile, dir := i.owningStore()
	if dir == "" {
		return fmt.Errorf("waiting for agent to be ready: %w; the -m message was not sent: the session has no store to queue it in", waitErr)
	}
	i.kickoffRunToken = current
	queued, warning := deliverQueuedMessage(profile, dir, i, message)
	i.kickoffRunToken = ""
	if !queued {
		return fmt.Errorf("waiting for agent to be ready: %w; %s", waitErr, warning)
	}
	i.kickoffQueued = kq
	sessionLog.Warn("antigravity_kickoff_queued",
		slog.String("instance_id", i.ID),
		slog.String("blocked_by", kq.Menu))
	notifyKickoffBlocked(profile, i, kq)
	return nil
}

// kickoffBlockedParentText is the parent's record for a queued kickoff. It is
// fixed text: neither pane content nor the kickoff itself.
func kickoffBlockedParentText(kq *KickoffQueued) string {
	return fmt.Sprintf("The session is waiting at %s; its -m kickoff is queued and is typed once the composer is ready, only into this run of the session. Answer the prompt in the session (agent-deck session attach).", kq.Blocker())
}

// Why a queued kickoff ended without being typed (KickoffNotTypedText).
const (
	KickoffEndRunEnded = "run_ended" // the run it was queued for was stopped, restarted or exited
	KickoffEndBudget   = "budget"    // the composer never came up within the retry budget
	KickoffEndCancel   = "cancelled" // cancelled with `session queue cancel`
	KickoffEndFailed   = "failed"    // any other untyped failure
	KickoffEndUnknown  = "unknown"   // the send ended with no proof whether it was typed
)

// KickoffNotTypedText is the parent's record for a queued kickoff that ended
// without a confirmed typing. It is fixed text: neither pane content, the
// kickoff itself nor a child error.
func KickoffNotTypedText(why string) string {
	switch why {
	case KickoffEndRunEnded:
		return "The session's queued -m kickoff was dropped and NOT typed: the run it was queued for ended (the session was stopped, restarted or exited). Send the task again if it is still wanted."
	case KickoffEndBudget:
		return "The session's queued -m kickoff was NOT typed: Antigravity's composer did not come up within the queue's retry budget (an unanswered sign-in, workspace-trust or setup prompt?). Check the session and send the task again."
	case KickoffEndCancel:
		return "The session's queued -m kickoff was cancelled and NOT typed."
	case KickoffEndUnknown:
		return "The session's queued -m kickoff may or may not have been typed: its delivery ended without proof either way. Check the session before sending the task again."
	}
	return "The session's queued -m kickoff failed and was NOT typed. Check the session and send the task again."
}

// NotifyParentKickoffNotTyped commits one urgent record to inst's report
// target saying its queued -m kickoff ended without a confirmed typing (why
// is a KickoffEnd* constant), on the same inbox path as the blocked record.
// It reports whether a record was committed. A session with no parent, one
// that opted out of transition events, or a top-level conductor gets none.
func NotifyParentKickoffNotTyped(profile string, inst *Instance, sendID, why string) bool {
	if inst == nil || profile == "" {
		return false
	}
	if target := inst.ReportTargetID(); target == "" || target == inst.ID || !instanceAcceptsTransitionEvents(inst) || isSelfSuppressedConductor(inst) {
		return false
	}
	event := TransitionNotificationEvent{
		ChildSessionID: inst.ID, ChildTitle: inst.Title, Profile: profile,
		FromStatus: "kickoff_queued", ToStatus: "kickoff_not_typed", Timestamp: time.Now(),
		Tier: TurnTierUrgent, Trigger: TurnTriggerSystem,
		LastOutputHash: "kickoff-not-typed:" + sendID,
		Text:           KickoffNotTypedText(why),
	}
	n := newKickoffNotifier()
	defer n.Close()
	defer n.Flush()
	committed, transient, reason := n.commitEventToInbox(event)
	if !committed {
		sessionLog.Warn("antigravity_kickoff_not_typed_parent_not_told",
			slog.String("instance_id", inst.ID),
			slog.Bool("transient", transient),
			slog.String("reason", reason))
	}
	return committed
}

// notifyParentKickoffBlocked commits one urgent record to the child's report
// target, on the same inbox path as the idle-exit record. A session with no
// parent, one that opted out of transition events, or a top-level conductor
// gets none. The notifier's wake doorbells are joined (Flush) before return.
func notifyParentKickoffBlocked(profile string, inst *Instance, kq *KickoffQueued) {
	if inst == nil || kq == nil || profile == "" {
		return
	}
	if target := inst.ReportTargetID(); target == "" || target == inst.ID || !instanceAcceptsTransitionEvents(inst) || isSelfSuppressedConductor(inst) {
		return
	}
	now := time.Now()
	event := TransitionNotificationEvent{
		ChildSessionID: inst.ID, ChildTitle: inst.Title, Profile: profile,
		FromStatus: string(StatusStarting), ToStatus: string(StatusWaiting), Timestamp: now,
		Tier: TurnTierUrgent, Trigger: TurnTriggerSystem,
		LastOutputHash: "kickoff-queued:" + now.UTC().Format(time.RFC3339Nano),
		Text:           kickoffBlockedParentText(kq),
	}
	n := newKickoffNotifier()
	defer n.Close()
	defer n.Flush()
	committed, transient, reason := n.commitEventToInbox(event)
	if !committed {
		sessionLog.Warn("antigravity_kickoff_queued_parent_not_told",
			slog.String("instance_id", inst.ID),
			slog.Bool("transient", transient),
			slog.String("reason", reason))
	}
}
