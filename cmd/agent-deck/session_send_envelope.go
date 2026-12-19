package main

import (
	"os"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/comms"
	"github.com/asheshgoplani/agent-deck/internal/health"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// sendTagInputs is everything tagSendMessage decides on. Kept a plain value
// so the decision is table-testable without tmux or a registry.
type sendTagInputs struct {
	senderID   string // the caller's AGENTDECK_INSTANCE_ID; "" for a human shell
	senderTool string // the sender's tool in the target's registry; "" when not found
	targetID   string
	targetTool string
	enabled    bool // [send] tag_sends, minus --no-tag and the queue worker
	draft      bool
}

// tagSendMessage prepends the sender envelope to ordinary agent-to-agent
// messages. Claude sends to Claude or Codex route replies automatically. Pi sends
// carry source attribution so the receiver can explicitly send a result back.
// The tag is applied before transport and length guards.
//
// Human shells, opt-outs, drafts, self-sends, commands, heartbeats are unchanged.
// Codex must see the actual caller first even when the body quotes another
// envelope. A queue worker delivers the already tagged message with enabled=false.
func tagSendMessage(message string, in sendTagInputs) (string, bool) {
	sender := strings.TrimSpace(in.senderID)
	switch {
	case !in.enabled, in.draft, sender == "", sender == in.targetID,
		!supportsSendAttribution(in.senderTool, in.targetTool),
		isBareSlashCommand(message),
		in.targetTool == "pi" && strings.HasPrefix(strings.TrimSpace(message), "!"),
		session.IsConductorHeartbeatMessage(message):
		return message, false
	}
	if session.IsCodexCompatible(in.targetTool) {
		if !validCodexSender(sender) {
			return message, false
		}
	} else if session.HasSendEnvelope(message) {
		return message, false
	}
	return session.SendEnvelope(sender) + "\n" + message, true
}

// supportsSendAttribution keeps the existing Claude routing contract separate
// from Pi's source-only attribution. It does not opt Pi into Claude transport,
// transcript parsing, or automatic reply delivery.
func supportsSendAttribution(senderTool, targetTool string) bool {
	if senderTool == "pi" {
		return targetTool == "pi" || session.IsClaudeCompatible(targetTool)
	}
	return session.IsClaudeCompatible(senderTool) && (session.IsClaudeCompatible(targetTool) || session.IsCodexCompatible(targetTool))
}

// sendTagsEnabled resolves [send] tag_sends for one send; an unreadable
// config keeps the default (true), like every other [send] read.
func sendTagsEnabled() bool {
	cfg, _ := loadUserConfigForSend()
	return cfg.GetTagSends()
}

// sendSenderID is the calling session's id, "" outside an agent-deck session.
func sendSenderID() string {
	return strings.TrimSpace(os.Getenv("AGENTDECK_INSTANCE_ID"))
}

// sendSenderTool is the tool of the calling session as the target's registry
// knows it; "" when the sender is not in it (another profile, removed).
func sendSenderTool(senderID string, instances []*session.Instance) string {
	if senderID == "" {
		return ""
	}
	for _, inst := range instances {
		if inst != nil && inst.ID == senderID {
			return inst.Tool
		}
	}
	return ""
}

// ledgerSendVia is the transport a send record names before delivery.
func ledgerSendVia(inst *session.Instance) string {
	if inst != nil && inst.IsSSH() {
		return "ssh"
	}
	return "tmux"
}

// ledgerDeliveryState maps a send's delivery classification onto the
// ledger's delivery states: landed (submission confirmed), typed (sent,
// landing not observed), failed.
func ledgerDeliveryState(delivery string, sendErr error) string {
	switch journalSendOutcome(delivery, sendErr) {
	case health.SendConfirmed:
		return comms.StateLanded
	case health.SendUnconfirmed:
		return comms.StateTyped
	}
	return comms.StateFailed
}

func ledgerDeliveryReason(sendErr error) string {
	if sendErr == nil {
		return ""
	}
	return firstLineOf(sendErr.Error())
}

// ledgerSendAllowed reports whether this send is a message to record as a
// send: not a machine wake line (the daemon's nudges carry
// session.MachineSendEnv, and are wake records already).
func ledgerSendAllowed() bool {
	return !machineWakeSend()
}

// unattendedSend reports whether this `session send` is one agent-deck runs
// on a timer with nobody watching (the conductor heartbeat, the bridge
// heartbeat, a standing order; session.UnattendedSendEnv). Its
// --require-input-prompt guard covers only the typed leg, as a wake's does:
// with send_transport = "auto" it takes the messaging socket, which joins
// Claude's own queue and never reaches the input box or a dialog. Unlike a
// wake it is still recorded as a send.
func unattendedSend() bool {
	return os.Getenv(session.UnattendedSendEnv) == "1"
}

// machineWakeSend reports whether this `session send` is a wake line
// agent-deck itself runs (the daemon's nudges carry session.MachineSendEnv).
func machineWakeSend() bool {
	return os.Getenv(session.MachineSendEnv) == "1"
}

// launchKickoffTagInputs is what tagLaunchKickoff decides on.
type launchKickoffTagInputs struct {
	senderID  string            // the caller's AGENTDECK_INSTANCE_ID; "" for a human shell
	parent    *session.Instance // the session the child reports to (launcher, else tree parent); nil for none
	childTool string
	enabled   bool // [send] tag_sends, minus launch --no-tag
	// childReportsTurns is false for a child launched with
	// --no-transition-notify or with [notifications] transition events off.
	childReportsTurns bool
}

// tagLaunchKickoff prepends the send envelope to a launch's initial message
// when the session running `launch` is the session the child reports to: its
// linked parent (issue #3131), or the sub-session that launched it (issue
// #3165). That kickoff is the parent asking its own child, exactly
// what a tagged `session send` from the parent is, so the child's first turn
// (often its whole job) is classified as a send from the parent, and an
// urgent result wakes an idle Claude parent under the existing rule for a
// parent that asked. It is never tagged when the caller is not that session
// (a human shell, --parent naming another session), the parent has no
// prompt-time drain,
// or the child's turns are not reported to its parent (--no-transition-notify
// or transition events off: its identity block tells it to answer an
// enveloped message with `session send`, which would type its whole answer
// into the parent, and no record is sent that a tag could make a wake);
// every other exclusion is tagSendMessage's.
func tagLaunchKickoff(message string, in launchKickoffTagInputs) (string, bool) {
	sender := strings.TrimSpace(in.senderID)
	if strings.TrimSpace(message) == "" || in.parent == nil || sender == "" || sender != in.parent.ID || !in.childReportsTurns ||
		!session.IsClaudeCompatible(in.parent.Tool) || !session.IsClaudeCompatible(in.childTool) {
		return message, false
	}
	return tagSendMessage(message, sendTagInputs{
		senderID:   sender,
		senderTool: in.parent.Tool,
		targetTool: in.childTool,
		enabled:    in.enabled,
	})
}
