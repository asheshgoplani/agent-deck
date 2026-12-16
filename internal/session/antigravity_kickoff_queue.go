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

// queueAntigravityKickoff handles a failed Antigravity kickoff wait. A pane
// whose process exited fails the start. Otherwise (a setup menu, or no
// composer in time while the pane runs) the exact message goes to the send
// queue, the parent is told, and the start succeeds with KickoffQueued set.
// If it cannot be queued the start fails as before.
func (i *Instance) queueAntigravityKickoff(message string, waitErr error) error {
	if errors.Is(waitErr, send.ErrPaneExited) {
		return fmt.Errorf("Antigravity exited before its composer was ready (for example after \"No, exit\" at its workspace-trust prompt); the -m message was not sent: %w", waitErr)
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
	if queued, warning := deliverQueuedMessage(profile, dir, i, message); !queued {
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
	return fmt.Sprintf("The session is waiting at %s; its -m kickoff is queued and is typed once the composer is ready. Answer the prompt in the session (agent-deck session attach).", kq.Blocker())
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
