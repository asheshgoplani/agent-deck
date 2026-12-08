package session

import (
	"context"
	"log/slog"
	"os/exec"
	"strings"
	"time"
)

// Issue #1225 Tier-2 WIRING. inbox_nudge.go holds the platform-independent
// policy core (WakeNudger: debounced, idle-only, best-effort). This file wires
// it into the live producer commit path so an IDLE conductor is woken to drain
// the MOMENT a completion durably lands — instead of waiting up to ~14 min for
// its next heartbeat. The trigger is event-driven (fired synchronously from the
// commit chokepoint, commitEventToInbox), NOT a poll loop.
//
// Everything here is best-effort: a nil wiring, a busy/non-conductor parent, or
// a failed send is harmless because the durable record is still drained on the
// parent's next Stop/heartbeat. Wake ≠ deliver.

// defaultWakeNudgeDebounce bounds how often a single idle parent is woken by a
// write-triggered nudge. A burst of N children completing near-simultaneously
// collapses to ONE wake; the parent's Stop-hook drain then consumes every
// pending record in that single woken turn, so a suppressed nudge loses no
// delivery. The window NEVER delays the FIRST completion (Nudge sends the first
// and only debounces subsequent ones), so it adds zero latency to the common
// single-completion case. ~500ms is the audit-fleet sweet spot: long enough to
// kill a thundering-herd of send-keys, short enough to be imperceptible — and
// well under the ~100-300ms Claude pane-pickup cost that dominates real latency.
const defaultWakeNudgeDebounce = 500 * time.Millisecond

// wakeNudgeMessage is the prompt fired into an idle conductor's pane to wake it.
// The content does not affect delivery — taking ANY turn runs the conductor's
// Stop-hook drain, which is what actually consumes the durable inbox. The text
// only tells the conductor WHY it woke so it acts on the queue immediately.
const wakeNudgeMessage = "[INBOX] A child just committed a completion to your inbox — drain it and act on each item now."

// wakeNudgeWiring carries the platform hooks the Tier-2 wake-nudge needs. It is
// kept out of the WakeNudger policy core so the idle-only/debounced policy stays
// testable without tmux: tests inject spy probes, production wires the live
// status probe + a best-effort no-wait pane send.
type wakeNudgeWiring struct {
	nudger *WakeNudger
	now    func() time.Time
	isIdle func(target *Instance, targetKind string) bool
	send   func(parent *Instance, profile, message string) error
	// legs counts the wake doorbells (pi and typed) this wiring's dispatch has in flight.
	legs legTracker
}

// defaultWakeNudgeWiring is the production wiring: a debounced nudger, the wall
// clock, the conductor-scoped idle probe, and a best-effort non-blocking pane
// send.
func defaultWakeNudgeWiring() *wakeNudgeWiring {
	w := &wakeNudgeWiring{
		nudger: NewWakeNudger(defaultWakeNudgeDebounce),
		now:    time.Now,
		isIdle: parentIsNudgeableIdle,
	}
	w.send = w.dispatch
	return w
}

// nudge runs one debounced, idle-gated wake send of message to parent through
// the wiring's injected clock, idle probe and sender. targetKind is the
// record's TargetKind ("parent" or "reply"); the idle gate admits a
// non-conductor target only for a reply.
func (w *wakeNudgeWiring) nudge(parent *Instance, targetKind, profile, message string) (bool, error) {
	now := time.Now()
	if w.now != nil {
		now = w.now()
	}
	isIdle := func() bool { return w.isIdle != nil && w.isIdle(parent, targetKind) }
	send := func() error {
		if w.send == nil {
			return nil
		}
		return w.send(parent, profile, message)
	}
	return w.nudger.Nudge(parent.ID, now, isIdle, send)
}

// fireWakeNudge invokes the Tier-2 wake-nudge for a parent that just had a
// completion durably committed. It is best-effort and MUST NOT affect the commit
// result: a nil wiring, a non-conductor/busy parent, or a send error are all
// swallowed (the durable record still drains on the next turn/heartbeat). A
// panic in the injected probe/send is recovered so a wake bug can never take
// down the producer. It reports whether a wake line was actually sent.
func (n *TransitionNotifier) fireWakeNudge(parent *Instance, event TransitionNotificationEvent) (woke bool) {
	w := n.wake
	if w == nil || w.nudger == nil || parent == nil {
		return false
	}
	defer func() {
		if r := recover(); r != nil {
			woke = false
			commsLog.Warn("wake_nudge_panic_recovered",
				slog.String("parent", parent.ID), slog.Any("panic", r))
		}
	}()

	// Issue #2469: the wake line names the record it is for; the record
	// itself (text included) is injected by the parent's prompt-time drain
	// into the turn this line starts.
	line := NudgeHeadline(event)
	sent, err := w.nudge(parent, event.TargetKind, event.Profile, line)
	if err != nil {
		// Best-effort: a failed wake is harmless. Log once at debug-ish level so
		// the operator can see WHY a pane wasn't woken without it being an error.
		commsLog.Warn("wake_nudge_send_failed",
			slog.String("parent", parent.ID), slog.String("error", err.Error()))
		return false
	}
	if sent && !ridesPiSocket(parent) {
		// Comms Ledger measurement: one wake record per machine wake, so
		// `msg stats` compares this path with the ledger's own. A pi parent's
		// record comes from the send leg, with the outcome it saw.
		SpoolCommsWake(parent.ID, "inbox", "tmux", line, "")
	}
	return sent
}

// parentIsNudgeableIdle reports whether parent is safe to wake with a send-keys
// nudge: it must be a wake target (a conductor, or a Claude or Codex parent that
// opted in with [inbox] wake_parents; see isWakeTarget) AND currently idle/waiting,
// NOT mid-turn. A "reply" target (comms redesign PR5) is the session whose
// tagged send the child just answered (a sibling sender, or the child's own
// parent when it asked; see parentWakeEvent): it asked, so it is woken
// whatever its title, but only when it is Claude-compatible (its prompt-time
// drain injects the reply). A send-keys into a RUNNING pane only queues the
// keystroke (issue #36326) — the exact failure the pull model was built to avoid — so a
// busy conductor is left to drain at its own turn boundary.
//
// The status is re-probed here, under the daemon's probe budget, through the
// same source the sync pass uses (hook-driven state first, pane fallback).
// Review round 2 (P2-D): the liveness gate that used to UpdateStatus() the
// parent on the commit path is gone, so without this probe the gate read the
// registry row as last persisted: a stale `running` withheld the wake and the
// completion waited for the next heartbeat. A probe that overruns the budget
// counts as not idle (the record still drains on the parent's next turn).
func parentIsNudgeableIdle(parent *Instance, targetKind string) bool {
	if parent == nil || !isWakeTarget(parent, targetKind) {
		return false
	}
	return parentPaneIdle(parent)
}

// parentPaneIdle re-probes parent's status under the probe budget and
// reports whether it is idle or waiting (not mid-turn). A probe that
// overruns the budget counts as not idle.
func parentPaneIdle(parent *Instance) bool {
	if parent == nil || refreshStatusBounded(parent, statusProbeBudget) {
		return false
	}
	switch parent.Status {
	case StatusIdle, StatusWaiting:
		return true
	default:
		return false
	}
}

// inboxWakeKindDigest is the wake kind of the info digest (issue #2469). It
// wakes only a conductor: [inbox] wake_parents covers urgent records, not
// the digest, so an opted-in ordinary session is never woken for info.
const inboxWakeKindDigest = "digest"

// isWakeTarget reports whether target may be woken at all for a record of
// targetKind. A reply wake is typed into the pane and carries the child's
// text: only a Claude-compatible pane drains it at prompt time, and a shell
// would execute it. Any other record wakes a conductor, and (issue #3131)
// an idle Claude-compatible parent whose [inbox] wake_parents is on (off by
// default). The digest wakes only a conductor. Issue #3165 (second ask):
// wake_parents also covers an idle parent running the codex tool itself
// (isWakeableCodexTool, not a custom compatible_with = "codex" tool); its wake line
// names the drain (wakeLineFor) and is always typed through the input-prompt
// guard (wakeNeedsInputPrompt), so an open Codex approval is never answered.
func isWakeTarget(target *Instance, targetKind string) bool {
	switch targetKind {
	case InboxTargetKindReply:
		return IsClaudeCompatible(target.Tool)
	case inboxWakeKindDigest:
		return isConductorSession(target)
	}
	if isConductorSession(target) {
		return true
	}
	return wakeParentsHarness(target.Tool) && ResolveInboxConfigForInstance(target).GetWakeParents()
}

// wakeParentsHarness reports whether [inbox] wake_parents may wake a parent
// running tool: a Claude-compatible one (its prompt-time drain injects the
// records) or the codex tool itself (the wake line tells it to drain). A
// shell or an unknown harness could run a typed line as a command.
func wakeParentsHarness(tool string) bool {
	return IsClaudeCompatible(tool) || isWakeableCodexTool(tool)
}

// isWakeableCodexTool reports whether tool is the Codex harness this wake
// path types into: exactly "codex". A custom compatible_with = "codex" tool
// is not woken by wake_parents (nor given the drain hint or recorded as a
// report target). Its input box is now read by the composer-draft guard
// (composerDraftReaderFor in cmd/agent-deck), so a typed wake into it, such
// as a custom Codex conductor's, is held and refused over a half-written
// message; widening wake_parents to it is a separate decision.
func isWakeableCodexTool(tool string) bool {
	return tool == "codex"
}

// wakeNeedsDrainHint reports whether target has no prompt-time inbox drain
// and is a harness that can run one when told: the codex tool.
func wakeNeedsDrainHint(target *Instance) bool {
	return target != nil && isWakeableCodexTool(target.Tool)
}

// wakeLineFor is the line typed into target's pane for message. A Codex
// session has no prompt-time drain, so the headline's "details are in this
// turn's context" would be false: its line ends with the drain command for
// its own inbox instead (full id: it resolves across profiles). The records
// reach it only through that drain, which consumes them, so a repeated wake
// or a second drain never delivers a record twice.
func wakeLineFor(target *Instance, message string) string {
	if !wakeNeedsDrainHint(target) {
		return message
	}
	line := strings.TrimSuffix(strings.TrimSpace(message), nudgeContextSuffix)
	return line + " · run `agent-deck inbox drain --json " + target.ID + "` for the details"
}

// sendWakeNudge fires one best-effort wake into the parent conductor's pane and
// returns immediately. The actual `session send --no-wait` runs detached so a
// slow/stuck send never blocks the producer commit path; the gate that this is
// only reached for an IDLE pane means the send won't sit in tmux's busy-queue.
// A failed send is harmless (the record still drains on the next turn).
func sendWakeNudge(parent *Instance, profile, message string) error {
	return wakeDispatch(&strayLegs, parent, profile, message)
}

// dispatch is the wiring's own sendWakeNudge: its doorbells are counted on
// this wiring, so its notifier's Flush waits for them and for no one else's.
func (w *wakeNudgeWiring) dispatch(parent *Instance, profile, message string) error {
	return wakeDispatchVia(&w.legs, w.nudger, parent, profile, message)
}

// wakeNeedsInputPrompt reports whether a typed wake into target is sent with
// --require-input-prompt: every Claude- or Codex-compatible session, a
// conductor included (issues #3131, #3165). The idle gate admits
// StatusWaiting, which also covers a pane sitting at a permission dialog or a
// picker, and the Enter of an unguarded wake line answers it. The guard
// refuses an open menu or approval, and a pane without an input prompt,
// before any key is typed; the record stays in the inbox for a later drain.
// It is deliberately wider than isWakeableCodexTool: a custom Codex-compatible
// conductor is woken as a conductor and still gets the guard. A half-written
// message in an input box is protected by the composer-draft guard
// (composerDraftReaderFor). Any other harness (a pi doorbell fallback with no
// extension listening, a Hermes or other non-Claude, non-Codex conductor)
// keeps an unguarded send: the guard cannot read their prompts, so a wake's
// Enter can reach a dialog there. A refused wake is retried (retryRefusedWake).
func wakeNeedsInputPrompt(target *Instance) bool {
	if target == nil {
		return false
	}
	return IsClaudeCompatible(target.Tool) || IsCodexCompatible(target.Tool)
}

// sendWakeNudgeTyped types one wake line into target's pane through the
// guarded `session send` pipeline, adding --require-input-prompt when
// wakeNeedsInputPrompt says so. Every typed wake leg goes through here
// (wake_send.go), so the guard holds whichever route reaches the pane.
func sendWakeNudgeTyped(target *Instance, profile, message string) error {
	return sendWakeNudgeCmd(profile, target.ID, wakeLineFor(target, message), wakeNeedsInputPrompt(target))
}

// fireDigestNudge wakes an idle parent once for info that waited past the
// digest window (issue #2469). Same gate and debounce as the urgent wake;
// the records themselves arrive through the prompt-time drain.
func (n *TransitionNotifier) fireDigestNudge(parent *Instance, profile, message string) bool {
	w := n.wake
	if w == nil || w.nudger == nil || parent == nil {
		return false
	}
	sent, err := w.nudge(parent, inboxWakeKindDigest, profile, message)
	if err != nil {
		commsLog.Warn("digest_nudge_send_failed",
			slog.String("parent", parent.ID), slog.String("error", err.Error()))
		return false
	}
	if sent && !ridesPiSocket(parent) {
		SpoolCommsWake(parent.ID, "inbox", "tmux", message, "")
	}
	return sent
}

// wakeNudgeDeliveryBudget is the time the nudge subprocess gets for the send
// itself once it holds the target's send lock: the --no-wait pipeline's
// composer preflight, settle, guard hold, paste and verification add up to
// well under this.
const wakeNudgeDeliveryBudget = 15 * time.Second

// wakeNudgeSendTimeout bounds the detached wake-nudge subprocess. The bound
// exists so a wedged agent-deck binary (e.g. stuck on SQLite/tmux) is reaped
// instead of leaking the dispatch goroutine indefinitely (PR #1230 audit). It
// must cover the per-target send lock wait (review round 2, P3): the nudge
// queues behind a heartbeat or sibling send holding the target, and a shorter
// timeout killed it while it was still waiting on the flock, so the nudge was
// silently dropped. A timed-out send is still harmless like any dropped nudge:
// the record drains on the next turn/heartbeat.
const wakeNudgeSendTimeout = SendTargetLockWait + wakeNudgeDeliveryBudget

// wakeNudgeExec runs the resolved command under ctx. It is a package var so a
// test can substitute a spy and assert the deadline/args without spawning a real
// process; production runs the real bounded subprocess.
var wakeNudgeExec = func(ctx context.Context, bin string, args ...string) error {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = append(cmd.Environ(), MachineSendEnv+"=1")
	return cmd.Run()
}

// MachineSendEnv marks a `session send` agent-deck itself runs to type a
// wake line: the Comms Ledger records it as a wake, never as a send. An
// environment variable, not a flag, so an older binary simply ignores it.
const MachineSendEnv = "AGENTDECK_SEND_MACHINE"

// UnattendedSendEnv marks a `session send` agent-deck runs on a timer with
// nobody watching: the conductor heartbeat (script and bridge) and the
// standing-order timer. Their --require-input-prompt guard then covers only
// the typed leg, as a wake's does (#3389): with send_transport = "auto" they
// take Claude's messaging socket, which never reaches the input box or a
// dialog, and only a typed fallback is guarded. They are still recorded as
// sends. An environment variable, so an older binary simply ignores it.
const UnattendedSendEnv = "AGENTDECK_SEND_UNATTENDED"

// WakeRefusedExitCode is the exit status of a wake send (MachineSendEnv)
// refused before any key reached the pane: an open menu or dialog, no input
// prompt, a draft in the input box, or another sender holding the target.
// Only this status starts the wake retry (retryRefusedWake); a send that may
// have typed (a timeout, typed-not-submitted, no evidence) is not retried,
// so a submitted line is never typed twice.
const WakeRefusedExitCode = 3

// sendWakeNudgeNoWait shells out to `agent-deck [-p profile] session send <ref>
// <msg> --no-wait -q`. --no-wait keeps it fire-and-forget: it neither blocks for
// the agent's ready state nor waits for a reply, so it returns fast even if the
// pane is wedged. The context deadline is a belt-and-suspenders backstop for the
// case where even the subprocess itself hangs.
func sendWakeNudgeNoWait(profile, ref, message string) error {
	return sendWakeNudgeCmd(profile, ref, message, false)
}

// sendWakeNudgeCmd is sendWakeNudgeNoWait with the input-prompt guard
// chosen by the caller (wakeNeedsInputPrompt).
func sendWakeNudgeCmd(profile, ref, message string, guardPrompt bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), wakeNudgeSendTimeout)
	defer cancel()
	return wakeNudgeExec(ctx, agentDeckBinaryPath(), wakeNudgeSendArgs(profile, ref, message, guardPrompt)...)
}

// wakeNudgeSendArgs is the argv of the wake send. It is always the guarded
// `session send` pipeline: its composer-draft guard never types over text a
// person left in the input box (it waits, then refuses). guardPrompt adds
// --require-input-prompt, which also refuses an open menu (wakeNeedsInputPrompt).
func wakeNudgeSendArgs(profile, ref, message string, guardPrompt bool) []string {
	args := []string{}
	if profile != "" {
		args = append(args, "-p", profile)
	}
	// --no-tag: the daemon may have inherited a session's AGENTDECK_INSTANCE_ID;
	// a wake line is never a send from that session.
	args = append(args, "session", "send", ref, message, "--no-wait", "--no-tag")
	if guardPrompt {
		args = append(args, "--require-input-prompt")
	}
	return append(args, "-q")
}
