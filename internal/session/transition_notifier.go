package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/events"
)

const (
	transitionDeliveryFailed  = "failed"
	transitionDeliveryDropped = "dropped_no_target"
	// transitionDeliveryCommitted marks an event durably committed to the
	// per-parent outbox (issue #1225) — the pull-model replacement for the
	// old push results. The parent drains it at its own turn boundary.
	transitionDeliveryCommitted = "committed_inbox"

	// defaultOutputHashDedupTTL caps the (child, to_status, output_hash)
	// suppression window from issue #1142. A dormant child that re-emits
	// the same transition with the same pane content is silenced for the
	// TTL, then re-emits once as a liveness ping so the operator still
	// sees the child is alive. 2h matches the worst-case 20.2-min mean
	// interval observed in the 2026-05-21 self-improvement report (47
	// fires over 15.5 hours) while still giving the operator periodic
	// confirmation a child hasn't died silently.
	defaultOutputHashDedupTTL = 2 * time.Hour

	// shortWindowDedupSeconds preserves the pre-#1142 90-second
	// idempotency window. It catches duplicate polls inside one daemon
	// tick (e.g. when a hook fires the same transition that the
	// status-poll also observes). Independent of output-hash dedup so
	// callers that haven't been wired to populate LastOutputHash still
	// get the legacy guarantee.
	shortWindowDedupSeconds = 90
)

type TransitionNotificationEvent struct {
	ChildSessionID string    `json:"child_session_id"`
	ChildTitle     string    `json:"child_title"`
	Profile        string    `json:"profile"`
	FromStatus     string    `json:"from_status"`
	ToStatus       string    `json:"to_status"`
	Timestamp      time.Time `json:"timestamp"`

	// Substate is the additive Honest-Status-v2 refinement of ToStatus
	// (model-unavailable, auth-401, idle-at-empty-prompt, running). It makes
	// each status-transition event structured and substate-bearing so fleet
	// telemetry (a future operational-KG sink) can distinguish a dead-model
	// no-op loop from a genuinely-running session. Empty when no refinement
	// applies. Observability hook only — does not affect delivery/dedup.
	Substate string `json:"substate,omitempty"`
	ExitCode *int   `json:"exit_code,omitempty"`

	// LastOutputHash is a stable per-turn signal used by the notifier's #1142
	// deduplication. Claude uses a transcript-derived signal; Codex uses its
	// persisted hook generation or sequence. Optional — an empty string disables
	// hash-based deduplication and falls back to the legacy 90-second short window.
	LastOutputHash string `json:"last_output_hash,omitempty"`

	// OutputHashStale marks an interactive transition whose LastOutputHash did
	// NOT advance since the child's last notified turn even though a new
	// transition was observed (issue #2184): the transcript signal is stale
	// (e.g. the resolved transcript path is no longer the one being written),
	// so it cannot identify this turn. TurnFingerprint falls through to the
	// flip + emit instant for a flagged record, so the new completion is
	// delivered once instead of colliding with the consumed turn. The flag is
	// persisted so the inconsistent signal stays visible on the record.
	OutputHashStale bool `json:"output_hash_stale,omitempty"`

	TargetSessionID string `json:"target_session_id,omitempty"`
	TargetKind      string `json:"target_kind,omitempty"` // parent | conductor
	DeliveryResult  string `json:"delivery_result,omitempty"`

	// Kind distinguishes a finished event (issue #1186) from the default
	// status-transition event. Empty means the legacy transition event
	// ("[EVENT] Child is waiting"); transitionKindFinished means a
	// worker-asserted completion ("[DONE] Child finished: status=…").
	Kind string `json:"kind,omitempty"`

	// DoneStatus/DoneSummary carry the parsed completion sentinel for a
	// finished event. Unused for transition events.
	DoneStatus  string `json:"done_status,omitempty"`
	DoneSummary string `json:"done_summary,omitempty"`

	// TurnFingerprint identifies a child's completed turn for exactly-once
	// consumer effects (issue #1225). Coarser than EventFingerprint (which
	// keys on emit-instant so retries collapse): two emits of the SAME turn
	// share a TurnFingerprint, so a parent that drains the durable outbox acts
	// on the turn exactly once even across a daemon restart that re-stamps
	// Timestamp. Format: "<child_id>@<turn-signal-hash>".
	TurnFingerprint string `json:"turn_fingerprint,omitempty"`

	// Attempts counts producer commit attempts against an unresolvable target
	// before the record is moved to the dead-letter store (issue #1225). Bounds
	// the old dropped_no_target ~1/sec runaway to a terminal state.
	Attempts int `json:"attempts,omitempty"`

	// SourceRemote names the configured remote a record was PULLED from by
	// `agent-deck remote drain` (issue #1948). Empty for every locally produced
	// record, so a conductor draining two hosts can still tell which machine a
	// child ran on.
	//
	// SourceRemote is part of every inbox identity rule. The visible
	// `<remote>:<child>` spelling alone is not disjoint from caller-chosen local
	// IDs, so structured provenance is the authoritative collision boundary.
	SourceRemote string `json:"source_remote,omitempty"`

	// DeadLetterReason records WHY a record was terminally undeliverable (audit
	// B5): orphan, child_removed, parent_removed (incl. cross-profile),
	// no_notify, self_conductor, or unresolvable. Empty for delivered records.
	// Flows to the dead-letter record and the operator-visible missed-log line so
	// a misconfiguration is distinguishable from a benign suppression.
	DeadLetterReason string `json:"dead_letter_reason,omitempty"`

	// Turn tiering (issue #2469). All omitempty: a record from an older
	// producer has none of them and is treated as urgent by consumers.
	//
	// Tier is urgent|info (noise never becomes a record). Trigger names what
	// started the child's turn (human|send|task|system|inbox|unknown). Text
	// is the child's new final assistant text, capped at [inbox]
	// max_text_bytes, so the parent acts on the record instead of re-reading
	// the child. TextHash identifies the text; TurnUUID the transcript record.
	// Question marks a parent-facing question. Seq is the child's turn-journal
	// sequence for this turn, FromID the sender of a tagged send.
	Tier     string `json:"tier,omitempty"`
	Trigger  string `json:"trigger,omitempty"`
	TurnUUID string `json:"turn_uuid,omitempty"`
	TextHash string `json:"text_hash,omitempty"`
	Text     string `json:"text,omitempty"`
	Question bool   `json:"question,omitempty"`
	Seq      int64  `json:"seq,omitempty"`
	FromID   string `json:"from_id,omitempty"`
	// TurnTextInterim marks a record built while the turn's final text was
	// not in the transcript yet (a tool call or result newer than Text,
	// TurnFacts.FinalTextPending): TurnUUID names interim text, so a read of
	// that uuid never withdraws the record.
	TurnTextInterim bool `json:"turn_text_interim,omitempty"`

	// OverflowTurns marks the child's overflow digest record (issue #2481
	// item 7): once the parent holds maxPendingTurnsPerChild undrained turns
	// from this child, later turns fold into this one record, which carries
	// the newest turn and counts the folded ones. Zero on every other record;
	// an older reader ignores it and sees the newest turn.
	OverflowTurns int `json:"overflow_turns,omitempty"`
	// OverflowFolded lists the turn fingerprints folded into the digest after
	// the first (whose fingerprint the digest keeps), newest last and capped
	// at maxPendingTurnsPerChild, so a re-observed turn is not counted twice.
	OverflowFolded []string `json:"overflow_folded,omitempty"`

	// restartJudged marks an event emitTurn already judged against the
	// child's restart token (#2792), so restartBootRecord leaves it alone.
	// Never serialized.
	restartJudged bool
}

// IsUrgent reports whether a consumer must wake for this record: an explicit
// urgent tier, or a legacy record with no tier at all.
func (e TransitionNotificationEvent) IsUrgent() bool {
	return e.Tier == "" || e.Tier == TurnTierUrgent
}

// transitionKindFinished marks a TransitionNotificationEvent as a worker-
// asserted task-completion signal rather than a status transition.
const transitionKindFinished = "finished"

type transitionNotifyRecord struct {
	From string `json:"from"`
	To   string `json:"to"`
	At   int64  `json:"at"`
	// OutputHash mirrors TransitionNotificationEvent.LastOutputHash at
	// the moment of the last accepted (non-deduped) emission. Used by
	// isDuplicate to suppress identical re-fires within the TTL.
	OutputHash string `json:"output_hash,omitempty"`
}

type transitionNotifyState struct {
	Records map[string]transitionNotifyRecord `json:"records"`
}

type TransitionNotifier struct {
	statePath  string
	logPath    string
	missedPath string
	orphanPath string

	mu    sync.Mutex
	state transitionNotifyState

	// orphanMu guards orphanWarned. The set tracks child session ids we have
	// already emitted a WARN for, so a long-lived orphan firing many
	// transitions does not flood notifier-orphans.log.
	orphanMu     sync.Mutex
	orphanWarned map[string]bool

	// missedMu guards missedSeen. The set tracks (fingerprint|reason) keys
	// already written to notifier-missed.log so the same exhausted event
	// firing repeatedly (issue #824) doesn't flood the log with identical
	// lines. Process-local — restart resets the dedup state, which is fine:
	// missed-log is operator signal, not durable replay.
	missedMu   sync.Mutex
	missedSeen map[string]bool

	// terminalMu guards terminalSeen, the (child|reason) set for synchronous
	// terminal drops (audit B5). Keyed per child+reason (not per event) so a
	// chatty child whose parent was removed logs ONCE per reason, not once per
	// transition — same anti-flood discipline as the orphan log.
	terminalMu   sync.Mutex
	terminalSeen map[string]bool

	// overflowMu guards overflowWarned, the set of children whose parent inbox
	// is saturated at maxPendingTurnsPerChild, so the saturation is logged once
	// when the child's turns start folding into its overflow digest. Cleared
	// once a regular commit for that child succeeds, so a second stall is
	// reported again.
	overflowMu     sync.Mutex
	overflowWarned map[string]bool

	// outputHashDedupTTLOverride lets tests shrink the issue #1142
	// output-hash dedup window without waiting hours of wall-clock time.
	// Zero means "use defaultOutputHashDedupTTL". Production never sets
	// it. Tests that need a deterministic boundary drive the TTL via
	// synthetic event.Timestamp values instead — this override exists
	// only for the rare suite that wants to assert TTL math directly.
	outputHashDedupTTLOverride time.Duration

	// dlSink is the bounded dead-letter sink (issue #1225) for terminally
	// undeliverable events (unresolvable parent / removed child). It replaces
	// the dropped_no_target ~1/sec runaway with a terminal state logged once.
	// Lazily initialized against missedPath via deadLetterSink().
	dlMu   sync.Mutex
	dlSink *DeadLetterSink

	// wake is the issue #1225 Tier-2 wake-nudge wiring: after a record durably
	// lands in a parent's inbox, commitEventToInbox fires a debounced, idle-only,
	// best-effort send-keys to wake that parent so it drains the MOMENT the
	// completion is committed instead of on its next ~14-min heartbeat. nil
	// disables nudging (correctness unaffected — the record still drains on the
	// next turn). Tests inject a spy wiring; production gets defaultWakeNudgeWiring.
	wake *wakeNudgeWiring
}

// deadLetterSink returns the notifier's bounded dead-letter sink, initialized
// lazily against the notifier-missed.log path.
func (n *TransitionNotifier) deadLetterSink() *DeadLetterSink {
	n.dlMu.Lock()
	defer n.dlMu.Unlock()
	if n.dlSink == nil {
		n.dlSink = NewDeadLetterSink(n.missedPath)
	}
	return n.dlSink
}

func NewTransitionNotifier() *TransitionNotifier {
	n := &TransitionNotifier{
		statePath:  transitionNotifyStatePath(),
		logPath:    transitionNotifyLogPath(),
		missedPath: transitionNotifierMissedPath(),
		orphanPath: transitionNotifierOrphanLogPath(),
		state: transitionNotifyState{
			Records: map[string]transitionNotifyRecord{},
		},
		orphanWarned: map[string]bool{},
		missedSeen:   map[string]bool{},
		terminalSeen: map[string]bool{},
		wake:         defaultWakeNudgeWiring(),
	}
	n.loadState()
	return n
}

// terminalDrop records a synchronously-determined terminal-undeliverable event
// (audit B5/B9). Intentional suppressions (no_notify, self_conductor) are silent
// and orphan is already logged once at resolve time, so those return early.
// child_removed (the conductor removed the worker between observe and resolve)
// is log-only: the operator sees a missed-log line, but no dead-letter record
// is parked because nothing can ack one and the record has no recipient
// (messaging audit P1-4, #2101). Every other reason (parent_removed /
// cross-profile, unresolvable) gets an operator-visible missed-log line AND a
// dead-letter record, deduped once per (child|reason) so a chatty child can't
// flood. This is what makes a dropped completion visible instead of silent.
func (n *TransitionNotifier) terminalDrop(event TransitionNotificationEvent, reason string) {
	switch reason {
	case "", deadLetterReasonNoNotify, deadLetterReasonSelfConductor, deadLetterReasonOrphan:
		return
	case deadLetterReasonChildMissing:
		n.logMissed(event, reason)
		return
	}
	key := strings.TrimSpace(event.ChildSessionID) + "|" + reason
	n.terminalMu.Lock()
	if n.terminalSeen == nil {
		n.terminalSeen = map[string]bool{}
	}
	if n.terminalSeen[key] {
		n.terminalMu.Unlock()
		return
	}
	n.terminalSeen[key] = true
	n.terminalMu.Unlock()

	event.DeadLetterReason = reason
	event.Attempts = MaxUnresolvedAttempts // terminal: not a transient retry
	// The durable dead-letter file, not terminalSeen, is the cross-process
	// source of truth. Only the process that appends the stable fingerprint may
	// append the corresponding missed-log line.
	if appended, err := writeDeadLetter(event); err == nil && appended {
		n.logMissed(event, reason)
	}
}

// Close is retained for API compatibility with callers that defer cleanup of a
// notifier. Issue #1225 made delivery a synchronous commit to the durable
// outbox, so there are no background goroutines to cancel; Close is a no-op.
// Idempotent.
func (n *TransitionNotifier) Close() {}

// Flush serves the bounded-lifetime callers (`notify-daemon --once`, graceful
// shutdown, deterministic tests). Issue #1225 made delivery a synchronous commit
// to the durable outbox; what is still in flight is a wake doorbell: a pi
// parent's socket I/O and typed fallback, and the typed wake of any other
// parent, whose `session send` child is started from a goroutine in this
// process, so a one-shot pass would exit under them. Flush waits for the
// doorbells of this notifier's wiring (and any dispatched without one), bounded.
func (n *TransitionNotifier) Flush() {
	if n != nil && n.wake != nil {
		n.wake.legs.Wait(wakeLegBound)
	}
	strayLegs.Wait(wakeLegBound)
}

func ShouldNotifyTransition(fromStatus, toStatus string) bool {
	from := strings.ToLower(strings.TrimSpace(fromStatus))
	to := strings.ToLower(strings.TrimSpace(toStatus))
	if from == "" || to == "" || from == to {
		return false
	}
	if from != string(StatusRunning) {
		return false
	}
	return isTerminalAttentionStatus(to)
}

func isTerminalAttentionStatus(status string) bool {
	s := strings.ToLower(strings.TrimSpace(status))
	return s == string(StatusWaiting) || s == string(StatusError) || s == string(StatusIdle)
}

// isConductorSession reports whether inst is a conductor by its resolved
// identity (stored name, else a possibly decorated conductor-* title), or by
// the historical case-insensitive conductor-* title check this predicate has
// always applied (legacyConductorNameFold), so "Conductor-Ops" keeps counting.
func isConductorSession(inst *Instance) bool {
	if inst.ResolveConductorName() != "" {
		return true
	}
	if inst == nil {
		return false
	}
	_, ok := legacyConductorNameFold(inst.Title)
	return ok
}

// isSelfSuppressedConductor reports whether inst is a top-level conductor: no
// parent (or itself as parent) and a conductor-* title. The producer drops its
// transitions on purpose (self_conductor, issue #824 cause B), so they reach
// no inbox and no export may ship them. A parentless session without a
// conductor title is an orphan, not this.
func isSelfSuppressedConductor(inst *Instance) bool {
	if inst == nil {
		return false
	}
	parent := inst.ReportTargetID()
	return (parent == "" || parent == inst.ID) && isConductorSession(inst)
}

// instanceAcceptsTransitionEvents is the centralized per-session predicate used
// at NEW-emission (transition_daemon.go) to decide whether a session is
// currently accepting transition events. All "is this session currently
// accepting transition events?" logic lives here so future per-session bypass
// conditions (paused, stopped, etc.) extend this predicate, not its callers.
func instanceAcceptsTransitionEvents(inst *Instance) bool {
	if inst == nil {
		return false
	}
	if inst.NoTransitionNotify {
		return false
	}
	return true
}

// NotifyTransition validates the event and commits it to the parent's durable
// outbox (issue #1225: PULL, not push). A busy conductor drains it at its own
// turn boundary, so delivery no longer depends on an idle window that never
// opens. Synchronous returns: committed_inbox / dropped_no_target / failed.
func (n *TransitionNotifier) NotifyTransition(event TransitionNotificationEvent) (result TransitionNotificationEvent) {
	// Slice 4 (CORE-PLAN): additive tap onto the event bus, independent of
	// (and never gating) the durable outbox commit below.
	defer func() { publishTransitionEvent("session.transition", result) }()

	event.FromStatus = strings.ToLower(strings.TrimSpace(event.FromStatus))
	event.ToStatus = strings.ToLower(strings.TrimSpace(event.ToStatus))
	event.Profile = strings.TrimSpace(event.Profile)
	event.ChildTitle = strings.TrimSpace(event.ChildTitle)
	event.ChildSessionID = strings.TrimSpace(event.ChildSessionID)
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now()
	}

	if !ShouldNotifyTransition(event.FromStatus, event.ToStatus) {
		event.DeliveryResult = transitionDeliveryDropped
		return event
	}
	if event.ChildSessionID == "" || event.Profile == "" {
		event.DeliveryResult = transitionDeliveryDropped
		return event
	}
	// Conductor self-suppression is applied DOWNSTREAM in resolveParentIDForInbox
	// (inbox_outbox.go), which keys on the child's actual report target (ReportTargetID): only a
	// TOP-LEVEL/self-pointing conductor (empty/self parent) is dropped silently
	// (deadLetterReasonSelfConductor). A conductor-TITLED child that has a real
	// parent (e.g. a conductor-named worker) is a legitimate delivery and MUST NOT
	// be dropped on its title alone. The previous isConductorSessionTitle
	// pre-filter here did exactly that — it could only see the title, not the
	// parent linkage, so it silently dropped completions for parented children
	// whose title merely started with "conductor-".
	if restartBootRecord(event) {
		event.DeliveryResult = transitionDeliveryDropped
		return event
	}
	if n.isDuplicate(event) {
		event.DeliveryResult = transitionDeliveryDropped
		return event
	}
	event.OutputHashStale = n.outputHashIsStale(event)

	// Issue #1225: commit the transition to the parent's durable outbox instead
	// of gating delivery on the parent being idle.
	committed, transient, reason := n.commitEventToInbox(event)
	if committed {
		n.markNotified(event)
		event.DeliveryResult = transitionDeliveryCommitted
		return event
	}
	if transient {
		// Storage/fs hiccup — leave undelivered; the next poll re-observes the
		// transition (lastStatus is only advanced after this returns) and the
		// daemon's completion replay covers the one-shot path.
		event.DeliveryResult = transitionDeliveryFailed
		return event
	}
	// Terminally undeliverable: surface WHY (audit B5) — child_removed,
	// parent_removed/cross-profile, etc. get an operator-visible log + dead-letter
	// once; orphan/no_notify/self_conductor are handled silently/at resolve time.
	n.terminalDrop(event, reason)
	event.DeliveryResult = transitionDeliveryDropped
	event.DeadLetterReason = reason
	return event
}

// NotifyFinished commits a worker-asserted completion event (issue #1186) to
// the child's parent's durable outbox. Unlike NotifyTransition it is not gated
// by ShouldNotifyTransition (a finished event has no from→to transition);
// per-task idempotency is the daemon's responsibility (it only calls this when
// the detected sentinel actually changed).
func (n *TransitionNotifier) NotifyFinished(event TransitionNotificationEvent) (result TransitionNotificationEvent) {
	defer func() { publishTransitionEvent("session.finished", result) }()

	event.Kind = transitionKindFinished
	event.Profile = strings.TrimSpace(event.Profile)
	event.ChildTitle = strings.TrimSpace(event.ChildTitle)
	event.ChildSessionID = strings.TrimSpace(event.ChildSessionID)
	event.DoneStatus = strings.ToLower(strings.TrimSpace(event.DoneStatus))
	event.DoneSummary = strings.TrimSpace(event.DoneSummary)
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now()
	}

	if event.ChildSessionID == "" || event.Profile == "" {
		event.DeliveryResult = transitionDeliveryDropped
		return event
	}

	// Conductor self-suppression is applied DOWNSTREAM in resolveParentIDForInbox
	// (keyed on the child's real report target): a TOP-LEVEL/self conductor is
	// dropped silently; a conductor-TITLED child with a real parent is delivered.
	// The title alone (the only data available here) cannot distinguish the two —
	// the removed pre-filter dropped both, silently killing legitimate parented
	// completions.
	// Issue #1225: commit the finished event to the parent's durable outbox.
	committed, transient, reason := n.commitEventToInbox(event)
	if committed {
		event.DeliveryResult = transitionDeliveryCommitted
		return event
	}
	if transient {
		event.DeliveryResult = transitionDeliveryFailed
		return event
	}
	n.terminalDrop(event, reason)
	event.DeliveryResult = transitionDeliveryDropped
	event.DeadLetterReason = reason
	return event
}

// publishTransitionEvent is the slice-4 (CORE-PLAN) tap onto the event bus.
// It never affects delivery: NotifyTransition/NotifyFinished's outbox commit
// is unchanged by this call, win or lose. The process owner flushes at exit.
func publishTransitionEvent(kind string, event TransitionNotificationEvent) {
	events.PublishProfile(event.Profile, kind, event.ChildSessionID, event)
}

func resolveParentNotificationTarget(child *Instance, byID map[string]*Instance) *Instance {
	if child == nil {
		return nil
	}
	parentID := child.reportTargetIDIn(byID)
	if parentID == "" || parentID == child.ID {
		return nil
	}
	parent := byID[parentID]
	if parent == nil {
		return nil
	}
	if parent.ID == child.ID {
		return nil
	}
	// Messaging audit P1-4 (#2101, #2062): there is deliberately no
	// conductor-liveness gate here. A registered parent that is not
	// running|waiting|idle at this instant (restarting, stopped, mid-switch)
	// is exactly what the durable inbox is for — it drains the record at its
	// next turn. Gating on liveness diverted such completions to _unowned +
	// dead-letter, where nothing could ever re-attach or ack them.
	return parent
}

func isLiveSessionStatus(status Status) bool {
	switch status {
	case StatusRunning, StatusWaiting, StatusIdle:
		return true
	default:
		return false
	}
}

// isDuplicate reports whether the event should be suppressed because the
// parent has already seen an equivalent [EVENT] line. Two layered checks:
//
//  1. Short-window (legacy): identical (from→to) within shortWindowDedupSeconds.
//     Catches duplicate polls inside one daemon tick and back-compat callers
//     that don't populate LastOutputHash.
//
//  2. Output-hash (issue #1142): identical to_status AND identical
//     LastOutputHash within outputHashDedupTTL. Suppresses a dormant child
//     re-emitting the same transition with no new pane content. After the
//     TTL elapses, the event re-emits once as a liveness ping and the
//     stored record resets via markNotified.
//
// Either layer matching is enough to dedup. From-status is intentionally
// ignored in layer 2 since ShouldNotifyTransition already pins from=running.
func (n *TransitionNotifier) isDuplicate(event TransitionNotificationEvent) bool {
	n.mu.Lock()
	defer n.mu.Unlock()

	record, ok := n.state.Records[event.ChildSessionID]
	if !ok {
		return false
	}

	elapsed := event.Timestamp.Unix() - record.At

	// A supplied turn signal is authoritative, but only when BOTH sides carry
	// one — otherwise there is nothing to compare and the legacy window is the
	// floor. Requiring both sides to be empty would let a child whose signal is
	// momentarily unavailable re-emit the identical transition (issue #1187).
	//
	// A pi run identity is not collapsed against a record with none: that
	// record is a session_start (or legacy) wake, and the first real run after a
	// restart must not be swallowed by it.
	//
	// Likewise a Codex run signal (issue #2900): the daemon mints one only for
	// a run it saw start after the child's last decided turn, so a record
	// without a signal before it is an earlier turn, never this one.
	// A verified Codex send also proves the first reply after a signal-less boot.
	distinctRun := strings.HasPrefix(event.LastOutputHash, "pi-run:") || strings.HasPrefix(event.LastOutputHash, "codex-run:") ||
		(eventAnswersSend(event) && strings.HasPrefix(event.LastOutputHash, "codex-"))
	if (event.LastOutputHash == "" || record.OutputHash == "") && !(record.OutputHash == "" && distinctRun) &&
		record.From == event.FromStatus && record.To == event.ToStatus && elapsed <= shortWindowDedupSeconds {
		return true
	}

	// Issue #2469: waiting and idle are one attention class. A turn signal
	// that identifies the turn (turn:<uuid> / text:<hash>) already proves the
	// child said nothing new, so a waiting→idle flip with the same signal is
	// the same turn, not a second record.
	if event.LastOutputHash != "" &&
		attentionClass(record.To) == attentionClass(event.ToStatus) &&
		record.OutputHash == event.LastOutputHash &&
		elapsed <= int64(n.outputHashTTL().Seconds()) {
		return true
	}

	return false
}

// outputHashIsStale reports whether a NEW (non-duplicate) transition carries
// the same LastOutputHash the child was last notified with (issue #2184). The
// transcript signal is supposed to advance on every real turn; when a fresh
// flip arrives with an unchanged signal, the signal is stale (typically the
// resolved transcript path is no longer the file being written) and must not
// be used as the turn's identity. Call after isDuplicate: a same-hash re-fire
// inside the dedup TTL is a duplicate, not a stale signal.
func (n *TransitionNotifier) outputHashIsStale(event TransitionNotificationEvent) bool {
	hash := strings.TrimSpace(event.LastOutputHash)
	if hash == "" {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	record, ok := n.state.Records[event.ChildSessionID]
	return ok && strings.TrimSpace(record.OutputHash) == hash
}

// outputHashTTL returns the active TTL for the output-hash dedup layer. The
// override field is reserved for tests; production callers get the default.
func (n *TransitionNotifier) outputHashTTL() time.Duration {
	if n.outputHashDedupTTLOverride > 0 {
		return n.outputHashDedupTTLOverride
	}
	return defaultOutputHashDedupTTL
}

// transitionEventOutputHash derives the stable content signal used by the
// issue #1142 output-hash dedup. The key must be IDENTICAL across polls while
// the child's logical state is unchanged, and MUST change on a genuine new
// turn.
//
// issue #1187: the previous implementation keyed on
// inst.GetLastActivityTime().UnixNano(), but that timestamp is re-stamped to
// time.Now() on every tmux window_activity tick (tmux.go:2956/3102/3303). A
// live Claude pane sitting at the prompt animates its footer/token-counter/
// cursor/hint lines, so window_activity bumped every poll → the key moved
// every poll → layer-2 dedup could never match → the same [EVENT] re-fired
// 10-40x. The signal was clock-derived, structurally incapable of matching a
// live pane.
//
// The fix derives the key from session CONTENT (the transcript), which the
// animated chrome never touches. See transitionContentSignal. Empty string for
// nil/missing/non-transcript tools — falls back to the legacy 90s dedup window,
// exactly as before.
func transitionEventOutputHash(inst *Instance) string {
	if inst == nil {
		return ""
	}
	return transitionContentSignal(inst)
}

// transitionContentSignal returns a stable signal for the child's logical turn.
// Claude uses the append-only transcript size; Codex uses its persisted hook
// generation or sequence. Returns "" when neither source is available, which
// routes the caller to the legacy 90-second window.
func transitionContentSignal(inst *Instance) string {
	if signal := codexTurnSignal(inst); signal != "" {
		return signal
	}
	if signal := piTurnSignal(inst); signal != "" {
		return signal
	}
	// Issue #2469: identify the TURN (the assistant record that finished it),
	// not the file size, so background task notifications and hook re-fires
	// that grow the transcript without a new reply do not look like new turns.
	// Falls through to the size signal when the tail cannot be classified.
	if facts, ok := instanceTurnFacts(inst); ok && !facts.Pending {
		if signal := facts.Signal(); signal != "" {
			return signal
		}
	}
	path := inst.GetJSONLPath()
	if path == "" {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("jsonl:%d", info.Size())
}

// piSettleGrace is how long a settles-capable pi turn_end waits for its run's
// agent_settled. The extension emits the settle within its 2 s emit bound, so a
// run that has not settled after this never will (its emit timed out, or pi died
// first).
const piSettleGrace = 10 * time.Second

// piRunFreshness is how long a turn_start that has not reached a turn_end is held:
// the hook freshness window plus the grace. Past it the run was aborted.
const piRunFreshness = hookFreshWindow + piSettleGrace

// piTurnVerdict is what a hook status snapshot says about a pi child's turn.
type piTurnVerdict struct {
	// Signal is the run's identity: "pi-run:" plus a hash of the run token the
	// extension minted at agent_start. The settle path and the bounded fallback
	// use this one key, so a run is one inbox record whichever arrives first and a
	// late settle finds the key seen. Empty for a writer without the capability bit
	// and run token (main's legacy behaviour), and before any run token exists.
	Signal string
	// Awaiting: the run is still inside its bound: a turn_end within the grace of
	// its write, or a turn_start younger than the freshness bound, with no settle.
	// Nothing is committed yet (the emitTurn retry contract).
	Awaiting bool
}

// piVerdict derives the verdict from one snapshot of a pi child's status file; the
// key, the pending decision and the signal all come from that one read. Errors, a
// restart's session_start waiting and a writer without the capability bit are
// never held and carry no run key.
func piVerdict(inst *Instance, hs *HookStatus, to string, now time.Time) piTurnVerdict {
	var v piTurnVerdict
	if inst == nil || hs == nil || !strings.EqualFold(strings.TrimSpace(inst.Tool), "pi") {
		return v
	}
	if !hs.Settles || hs.PiRunID == "" {
		return v // an older writer: origin/main's behaviour exactly, nothing held
	}
	v.Signal = piRunSignal(hs.PiRunID)
	if hs.PiSettleTurnID != "" || hs.PiSettledAt > 0 || (to != string(StatusWaiting) && to != string(StatusIdle)) {
		return v // settled, or not a waiting edge
	}
	received := hs.ReceivedAt
	if received.IsZero() {
		received = hs.UpdatedAt
	}
	bound := piSettleGrace
	if hs.Event != "turn_end" {
		bound = piRunFreshness // a turn_start waiting for a turn_end that may never come
	}
	v.Awaiting = now.Sub(received) < bound
	return v
}

// piRunSignal is the content signal of one settles-capable pi run.
func piRunSignal(runID string) string {
	sum := sha256.Sum256([]byte(runID))
	return "pi-run:" + hex.EncodeToString(sum[:])[:16]
}

// piTurnSignal is the run key of the child's current status file, for callers
// outside the daemon's pass; it reads through readHookStatusForPass.
func piTurnSignal(inst *Instance) string {
	if inst == nil || !strings.EqualFold(strings.TrimSpace(inst.Tool), "pi") {
		return ""
	}
	return piVerdict(inst, readHookStatusForPass(inst.ID), "", time.Now()).Signal
}

// readHookStatusForPass reads the status file once for a candidate in the
// daemon's pass; a test replaces it to change the file between reads.
var readHookStatusForPass = readHookStatusFile

// codexTurnSignal returns a durable per-turn signal from the Codex hook state.
// Codex does not expose a Claude-compatible JSONL transcript, but its hook
// watcher persists a completed generation and a monotonic sequence. Both are
// stable across notifier polls and process restarts.
func codexTurnSignal(inst *Instance) string {
	// Issue #2900: any Codex-compatible tool (a custom tool wrapping Codex)
	// has the same hook generation; without it its turns fell back to the
	// 90-second window.
	if inst == nil || !IsCodexCompatible(inst.Tool) {
		return ""
	}
	return codexSignalForHook(inst, readHookStatusFile(inst.ID))
}

func codexSignalForHook(inst *Instance, hs *HookStatus) string {
	if hs == nil || inst.codexHookFromForeignThread(hs) {
		return ""
	}
	// The generic hook sequence advances for noise as well as completions.  Only
	// the Codex writer's start/completion-bound sequence is a turn identity.
	if hs.CodexCompletedSequence > 0 && hs.CodexStartedSequence == hs.CodexCompletedSequence {
		generation := strings.TrimSpace(hs.CodexCompletedGeneration)
		if generation != "" {
			sum := sha256.Sum256([]byte(generation))
			return fmt.Sprintf("codex-completion:%d:%s", hs.CodexCompletedSequence, hex.EncodeToString(sum[:]))
		}
		return fmt.Sprintf("codex-completion:%d", hs.CodexCompletedSequence)
	}
	if generation := strings.TrimSpace(hs.CodexCompletedGeneration); generation != "" {
		sum := sha256.Sum256([]byte(generation))
		return "codex-generation-sha256:" + hex.EncodeToString(sum[:])
	}
	return ""
}

func (n *TransitionNotifier) markNotified(event TransitionNotificationEvent) {
	n.mu.Lock()
	defer n.mu.Unlock()

	if n.state.Records == nil {
		n.state.Records = map[string]transitionNotifyRecord{}
	}
	n.state.Records[event.ChildSessionID] = transitionNotifyRecord{
		From:       event.FromStatus,
		To:         event.ToStatus,
		At:         event.Timestamp.Unix(),
		OutputHash: event.LastOutputHash,
	}
	_ = n.saveStateLocked()
}

// lastNotifiedTurn reports the persisted last-notified (to_status, output
// hash) for a child, or ok=false when this child has never been notified. The
// daemon's restart seed compares it against the child's current status so a
// recycle re-notifies only a turn that actually happened while it was down.
func (n *TransitionNotifier) lastNotifiedTurn(childID string) (to, outputHash string, ok bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	rec, ok := n.state.Records[strings.TrimSpace(childID)]
	if !ok {
		return "", "", false
	}
	return rec.To, rec.OutputHash, true
}

// markAttentionClear replaces the boot attention childID's parent was last told
// of by the clear pane seen at at, after it, for restoreAttentionClear.
func (n *TransitionNotifier) markAttentionClear(childID string, since, at time.Time) {
	n.mu.Lock()
	defer n.mu.Unlock()
	rec := n.state.Records[childID]
	kind, toldAt, ok := splitBootAttentionID(rec.OutputHash)
	if !ok || strings.HasSuffix(kind, ":clear") || !at.After(toldAt) {
		return
	}
	rec.OutputHash = bootAttentionID(since, "clear", at)
	n.state.Records[childID] = rec
	_ = n.saveStateLocked()
}

// lastNotifiedRecord is lastNotifiedTurn plus the record's time.
func (n *TransitionNotifier) lastNotifiedRecord(childID string) (to, outputHash string, at time.Time, ok bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	rec, ok := n.state.Records[strings.TrimSpace(childID)]
	if !ok {
		return "", "", time.Time{}, false
	}
	return rec.To, rec.OutputHash, time.Unix(rec.At, 0), true
}

// loadState reads the persisted last-notified records. A missing file is the
// first-ever start; an unreadable or corrupt file is logged and treated the same
// way (fresh, empty state) so the daemon still comes up — the restart seed then
// takes the registry as the baseline instead of replaying history.
func (n *TransitionNotifier) loadState() {
	n.mu.Lock()
	defer n.mu.Unlock()

	data, err := os.ReadFile(n.statePath)
	if err != nil {
		if !os.IsNotExist(err) {
			commsLog.Warn("transition_notify_state_unreadable",
				slog.String("path", n.statePath), slog.String("error", err.Error()))
		}
		return
	}
	var state transitionNotifyState
	if err := json.Unmarshal(data, &state); err != nil {
		commsLog.Warn("transition_notify_state_corrupt",
			slog.String("path", n.statePath), slog.String("error", err.Error()))
		return
	}
	if state.Records == nil {
		state.Records = map[string]transitionNotifyRecord{}
	}
	n.state = state
}

func (n *TransitionNotifier) saveStateLocked() error {
	if err := os.MkdirAll(filepath.Dir(n.statePath), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(n.state, "", "  ")
	if err != nil {
		return err
	}
	tmp := n.statePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, n.statePath)
}

func (n *TransitionNotifier) logEvent(event TransitionNotificationEvent) {
	if err := os.MkdirAll(filepath.Dir(n.logPath), 0o700); err != nil {
		return
	}
	line, err := json.Marshal(event)
	if err != nil {
		return
	}
	if err := appendRotatingLogLine(n.logPath, line, transitionLogRotation); err != nil {
		commsLog.Debug("transition_notify_log_write_failed", slog.String("path", n.logPath), slog.String("error", err.Error()))
	}
}

// appendLogLine appends line plus a newline to the log at path, reporting
// open, write and close failures alike.
func appendLogLine(path string, line []byte) (err error) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer closeFile(f, &err)
	_, err = f.Write(append(line, '\n'))
	return err
}

func (n *TransitionNotifier) logMissed(event TransitionNotificationEvent, reason string) {
	// Dedup by (fingerprint|reason) so repeated exhaust calls for the same
	// logical event don't flood the log. A different reason for the same
	// event still records — operators want to see e.g. timeout AND expired
	// for the same transition, but not seven exhaust lines in a row.
	key := EventFingerprint(event) + "|" + reason
	n.missedMu.Lock()
	if n.missedSeen == nil {
		n.missedSeen = map[string]bool{}
	}
	if n.missedSeen[key] {
		n.missedMu.Unlock()
		return
	}
	n.missedSeen[key] = true
	n.missedMu.Unlock()

	if err := os.MkdirAll(filepath.Dir(n.missedPath), 0o700); err != nil {
		return
	}
	entry := map[string]any{
		"ts":     time.Now().Format(time.RFC3339Nano),
		"target": event.TargetSessionID,
		"event":  fmt.Sprintf("%s→%s", event.FromStatus, event.ToStatus),
		"child":  event.ChildSessionID,
		"reason": reason,
		"fp":     EventFingerprint(event),
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return
	}
	if err := appendRotatingLogLine(n.missedPath, line, transitionLogRotation); err != nil {
		commsLog.Debug("transition_notify_missed_log_write_failed", slog.String("path", n.missedPath), slog.String("error", err.Error()))
	}
}

// --- paths -------------------------------------------------------------------

func transitionNotifyStatePath() string {
	path, err := runtimeDataPath("transition-notify-state.json")
	if err != nil {
		return tempAgentDeckPath("runtime", "transition-notify-state.json")
	}
	return path
}

func transitionNotifyLogPath() string {
	path, err := logDataPath("transition-notifier.log")
	if err != nil {
		return tempAgentDeckPath("logs", "transition-notifier.log")
	}
	return path
}

func transitionNotifierMissedPath() string {
	path, err := logDataPath("notifier-missed.log")
	if err != nil {
		return tempAgentDeckPath("logs", "notifier-missed.log")
	}
	return path
}

func transitionNotifierOrphanLogPath() string {
	path, err := logDataPath("notifier-orphans.log")
	if err != nil {
		return tempAgentDeckPath("logs", "notifier-orphans.log")
	}
	return path
}

// --- orphan WARN -------------------------------------------------------------

// logOrphanOnce writes a single WARN line per child id to
// notifier-orphans.log. Subsequent transitions for the same child are
// silently dropped from this stream so a long-lived orphan does not flood
// logs. The hint string is stable so operators can grep + redirect to the
// documented `agent-deck session set-parent` workflow.
func (n *TransitionNotifier) logOrphanOnce(event TransitionNotificationEvent, childID string) {
	n.orphanMu.Lock()
	if n.orphanWarned == nil {
		n.orphanWarned = map[string]bool{}
	}
	if n.orphanWarned[childID] {
		n.orphanMu.Unlock()
		return
	}
	n.orphanWarned[childID] = true
	n.orphanMu.Unlock()

	path := n.orphanPath
	if path == "" {
		path = transitionNotifierOrphanLogPath()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	entry := map[string]any{
		"ts":      time.Now().Format(time.RFC3339Nano),
		"level":   "WARN",
		"child":   childID,
		"title":   event.ChildTitle,
		"profile": event.Profile,
		"event":   fmt.Sprintf("%s→%s", event.FromStatus, event.ToStatus),
		"message": "orphan child detected; run orphan sweep: agent-deck session set-parent <child> <conductor>",
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return
	}
	if err := appendRotatingLogLine(path, line, transitionLogRotation); err != nil {
		commsLog.Debug("transition_notify_orphan_log_write_failed", slog.String("path", path), slog.String("error", err.Error()))
	}
}
