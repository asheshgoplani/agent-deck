package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/asheshgoplani/agent-deck/internal/atomicfile"
	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/sandboxguard"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

const codexNotifyMarkerBegin = "# BEGIN AGENTDECK CODEX NOTIFY"
const codexNotifyMarkerEnd = "# END AGENTDECK CODEX NOTIFY"
const codexNotifyLine = `notify = ["agent-deck", "codex-notify"]`

var codexNotifyLog = logging.ForComponent(logging.CompSession)

// codexWriterLockBudget bounds how long a notify writer waits for the
// per-instance writer lock before it gives up on the event (issue #2900).
const (
	codexWriterLockBudget = 3 * time.Second
	codexWriterLockRetry  = 5 * time.Millisecond
)

// acquireCodexWriterLock retries tryLock until budget expires only on lock
// contention (EWOULDBLOCK/EAGAIN) or EINTR; any other flock error (such as
// ENOLCK) breaks immediately instead of waiting out the full budget.
func acquireCodexWriterLock(tryLock func() error, budget, retry time.Duration) bool {
	deadline := time.Now().Add(budget)
	for {
		err := tryLock()
		if err == nil {
			return true
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EINTR) {
			return false
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(retry)
	}
}

var codexNotifyTableRe = regexp.MustCompile(`(?m)^\s*\[notify\]\s*$`)

// A [table] or [[array]] header: dotted bare or quoted keys (TOML v1.0).
var codexTableHeaderRe = regexp.MustCompile(`(?m)^\s*\[\[?\s*` + codexTOMLKey + `(?:\s*\.\s*` + codexTOMLKey + `)*\s*\]\]?\s*(#.*)?$`)

const codexTOMLKey = `(?:[A-Za-z0-9_-]+|"(?:[^"\\]|\\.)*"|'[^']*')`

var codexNotifyKeyRe = regexp.MustCompile(`(?m)^\s*notify\s*=`)
var codexNotifyExactRe = regexp.MustCompile(`(?m)^\s*notify\s*=\s*\[\s*["']agent-deck["']\s*,\s*["']codex-notify["']\s*\]\s*$`)
var codexNotifyExactLineRe = regexp.MustCompile(`^\s*notify\s*=\s*\[\s*["']agent-deck["']\s*,\s*["']codex-notify["']\s*\]\s*$`)
var codexLegacyNotifyProgramLineRe = regexp.MustCompile(`(?i)^\s*program\s*=\s*\[\s*["']agent-deck["']\s*,\s*["']codex-notify["']\s*\]\s*$`)

type codexNotifyPayload struct {
	Type         string `json:"type"`
	Event        string `json:"event"`
	Method       string `json:"method"`
	SessionID    string `json:"session_id"`
	ThreadID     string `json:"thread_id"`
	ThreadIDDash string `json:"thread-id"`
	TurnID       string `json:"turn_id"`
	TurnIDDash   string `json:"turn-id"`
	Params       map[string]json.RawMessage
	Payload      map[string]json.RawMessage
}

func mapCodexNotifyToStatus(event string) string {
	e := strings.ToLower(strings.TrimSpace(event))
	if e == "" {
		return ""
	}

	switch e {
	case "thread.started", "thread/started", "thread-started",
		"session.configured", "session/configured", "session-configured":
		return "waiting"
	case "agent-turn-complete", "agent-turn-completed", "turn/completed", "turn-completed", "turn.completed",
		"turn/complete", "turn-complete", "turn.complete", "turn/failed", "turn-failed", "turn.failed",
		"turn/aborted", "turn-aborted", "turn.aborted", "turn/cancelled", "turn-cancelled", "turn.cancelled",
		"turn/canceled", "turn-canceled", "turn.canceled":
		return "waiting"
	case "agent-turn-start", "agent-turn-started", "turn/started", "turn-started", "turn.started":
		return "running"
	default:
		canon := strings.NewReplacer(".", "/", "-", "/", "_", "/").Replace(e)
		if strings.Contains(canon, "thread/started") || strings.Contains(canon, "session/configured") {
			return "waiting"
		}
		if strings.Contains(canon, "turn") && (strings.Contains(canon, "complete") ||
			strings.Contains(canon, "fail") ||
			strings.Contains(canon, "abort") ||
			strings.Contains(canon, "cancel")) {
			return "waiting"
		}
		if strings.Contains(e, "turn") && strings.Contains(e, "complete") {
			return "waiting"
		}
		if strings.Contains(canon, "turn") && strings.Contains(canon, "start") {
			return "running"
		}
		return ""
	}
}

func decodeStringField(raw map[string]json.RawMessage, keys ...string) string {
	if len(raw) == 0 {
		return ""
	}
	for _, key := range keys {
		value, ok := raw[key]
		if !ok || len(value) == 0 {
			continue
		}
		var str string
		if err := json.Unmarshal(value, &str); err == nil {
			str = strings.TrimSpace(str)
			if str != "" {
				return str
			}
		}
	}
	return ""
}

func parseCodexNotifyPayload(data []byte) (event, sessionID, turnID string) {
	var payload codexNotifyPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		return "", "", ""
	}

	event = strings.TrimSpace(payload.Type)
	if event == "" {
		event = strings.TrimSpace(payload.Event)
	}
	if event == "" {
		event = strings.TrimSpace(payload.Method)
	}
	if event == "" {
		event = decodeStringField(payload.Params, "type", "event", "method")
	}
	if event == "" {
		event = decodeStringField(payload.Payload, "type", "event", "method")
	}

	sessionID = strings.TrimSpace(payload.SessionID)
	if sessionID == "" {
		sessionID = strings.TrimSpace(payload.ThreadID)
	}
	if sessionID == "" {
		sessionID = strings.TrimSpace(payload.ThreadIDDash)
	}
	if sessionID == "" {
		sessionID = decodeStringField(payload.Params, "session_id", "thread_id", "thread-id", "id")
	}
	if sessionID == "" {
		sessionID = decodeStringField(payload.Payload, "session_id", "thread_id", "thread-id", "id")
	}
	turnID = strings.TrimSpace(payload.TurnID)
	if turnID == "" {
		turnID = strings.TrimSpace(payload.TurnIDDash)
	}
	if turnID == "" {
		turnID = decodeStringField(payload.Params, "turn_id", "turn-id")
	}
	if turnID == "" {
		turnID = decodeStringField(payload.Payload, "turn_id", "turn-id")
	}

	return event, sessionID, turnID
}

// handleCodexNotify processes Codex notify payloads.
func handleCodexNotify() {
	instanceID := os.Getenv("AGENTDECK_INSTANCE_ID")
	if instanceID == "" {
		return
	}

	eventArg := ""
	var data []byte
	// Codex notify may pass payload in argv and/or stdin.
	if len(os.Args) > 2 {
		for _, arg := range os.Args[2:] {
			arg = strings.TrimSpace(arg)
			if arg == "" {
				continue
			}
			if strings.HasPrefix(arg, "{") && strings.HasSuffix(arg, "}") {
				data = []byte(arg)
				break
			}
			if eventArg == "" {
				eventArg = arg
			}
		}
	}

	if len(data) == 0 {
		readData, err := io.ReadAll(os.Stdin)
		if err != nil || len(readData) == 0 {
			readData = nil
		}
		if len(readData) > 0 {
			data = readData
		}
	}

	event := ""
	sessionID := ""
	turnID := ""
	if len(data) > 0 {
		event, sessionID, turnID = parseCodexNotifyPayload(data)
		if event == "" {
			trimmed := strings.TrimSpace(string(data))
			if !strings.HasPrefix(trimmed, "{") {
				event = trimmed
			}
		}
	}
	if event == "" {
		event = eventArg
	}
	status := mapCodexNotifyToStatus(event)
	if status == "" {
		return
	}

	if sessionID == "" {
		sessionID = strings.TrimSpace(os.Getenv("CODEX_SESSION_ID"))
	}
	// Codex's thread-title helper fires the same turn-end notify under its own
	// thread id, often while the main turn still runs. It never writes a
	// rollout, so its event must not replace the anchor or the main thread's
	// hook status: its "waiting" would read as the turn-finished edge.
	// Subagent threads (thread_source=subagent) do write a rollout and fire
	// agent-turn-complete each time a spawned child finishes, while the parent
	// turn keeps working; their events are not the pane's either.
	if home := codexNotifyHome(); home != "" {
		reason := ""
		switch {
		case session.CodexUnbackedTurnEnd(sessionID, event, home):
			reason = "unbacked_turn_end"
		case session.CodexSubagentThread(sessionID, home):
			reason = "subagent_thread"
		}
		if reason != "" {
			logCodexNotifyDropped(reason, instanceID, sessionID, turnID, event, home)
			return
		}
	}

	var turn codexNotifyText
	var completedTurn *codexNotifyText
	if _, completed := codexTurnEdge(event); completed && json.Unmarshal(data, &turn) == nil {
		completedTurn = &turn
		if n := len(turn.InputMessages); n > 0 {
			turn.prompt = turn.InputMessages[n-1]
		}
	}
	writeCodexHookStatusDone(instanceID, status, sessionID, event, turnID, completedTurn)
	if completedTurn != nil && !turn.skipSpool {
		// The ledger classifies prompts too. Only the published reply can
		// authorize routing from an envelope in the input.
		if turn.sender == "" && session.PromptSender(turn.prompt) != "" {
			turn.prompt = "> " + turn.prompt
		}
		spoolCommsFromCodexNotify(instanceID, sessionID, turnID, event, turn)
	}
	spoolTraceFromCodexNotify(instanceID, event, sessionID, turnID)
}

// logCodexNotifyDropped records why a notify payload never reached the hook
// status (issue #2900): one debug line with the reason and the payload's
// identity, never its text. codex-notify is a short-lived child of Codex, so
// like `ask` it opens the debug.log only when AGENTDECK_DEBUG is set.
func logCodexNotifyDropped(reason, instanceID, threadID, turnID, event, codexHome string) {
	defer initAskDebugLogging()()
	codexNotifyLog.Debug("codex_notify_dropped",
		slog.String("reason", reason),
		slog.String("instance", instanceID),
		slog.String("thread_id", threadID),
		slog.String("turn_id", turnID),
		slog.String("event", event),
		slog.String("codex_home", codexHome))
}

// codexNotifyText is the text Codex's notify payload already carries
// (https://learn.chatgpt.com/docs/config-file/config-advanced): the final
// assistant message and the user messages of the turn.
type codexNotifyText struct {
	LastAssistantMessage string   `json:"last-assistant-message"`
	InputMessages        []string `json:"input-messages"`
	Cwd                  string   `json:"cwd"`
	prompt, sender       string   // derived locally, never decoded from notify fields
	skipSpool            bool
}

// spoolCommsFromCodexNotify forwards a completed turn's text to the daemon's
// spool when the ledger is on. Codex has one producer line (notify) and it
// is enough: the text is in the payload. The last input message is the
// prompt that started the turn, which gives the daemon the trigger.
func spoolCommsFromCodexNotify(instanceID, sessionID, turnID, event string, t codexNotifyText) {
	if !session.CommsLedgerEnabled() || strings.TrimSpace(t.LastAssistantMessage) == "" {
		return
	}
	// Same guard as hook-handler: the id names a directory under the spool.
	// The status file path above keeps its historical filepath.Base rule.
	if !validInstanceID.MatchString(instanceID) || strings.Contains(instanceID, "..") {
		return
	}
	if err := session.WriteCommsSpool(session.CommsSpoolEntry{
		Harness: "codex", Event: event, Edge: session.CommsEdgeTurnEnd, Instance: instanceID,
		SessionID: sessionID, TurnID: turnID, Text: t.LastAssistantMessage, Prompt: t.prompt,
		Cwd: strings.TrimSpace(t.Cwd), TSignal: time.Now().UnixMilli(),
	}); err != nil {
		slog.Warn("comms_spool_write_failed", slog.String("instance", instanceID), slog.String("event", event), slog.String("error", err.Error()))
	}
}

// codexNotifyHome is the Codex home of the Codex process that spawned this
// notify, resolved by Codex's own rule: CODEX_HOME, else ~/.codex.
func codexNotifyHome() string {
	if home := strings.TrimSpace(os.Getenv("CODEX_HOME")); home != "" {
		return session.ExpandPath(home)
	}
	dir, err := sandboxguard.HomeJoin("Codex home (~/.codex)", ".codex")
	if err != nil {
		return ""
	}
	return dir
}

func codexTurnEdge(event string) (started, completed bool) {
	canon := strings.NewReplacer(".", "/", "-", "/", "_", "/").Replace(strings.ToLower(strings.TrimSpace(event)))
	if !strings.Contains(canon, "turn") {
		return false, false
	}
	return strings.Contains(canon, "start"), strings.Contains(canon, "complete") ||
		strings.Contains(canon, "fail") || strings.Contains(canon, "abort") || strings.Contains(canon, "cancel")
}

// Persist the sentinel (#2899) and verified reply (#3569) atomically
// with their completion. A new turn must never inherit either.
func writeCodexHookStatusDone(instanceID, status, sessionID, event, turnID string, turn *codexNotifyText) {
	if instanceID == "" || status == "" {
		return
	}
	hooksDir := getHooksDir()
	if err := os.MkdirAll(hooksDir, 0700); err != nil {
		return
	}
	// A fast completion can arrive while the sender is still verifying
	// submission. Wait for publication before inspecting any receipt.
	var acceptance *session.CodexAcceptanceLock
	// Only a sender-tagged prompt can carry a receipt. An untagged
	// completion with no held reply takes main's path under the writer
	// lock: no receipt, marker or record I/O.
	tagged := turn != nil && session.PromptSender(turn.prompt) != ""
	if tagged && sessionID != "" && turnID != "" {
		acceptance, _ = session.AcquireCodexAcceptanceLock(sessionID, codexAcceptanceLockTimeout)
		defer acceptance.Release()
	}
	base := filepath.Base(instanceID)
	// This lock serializes notify writers only. It is intentionally distinct
	// from the host-owned consumption lock: a sandbox may control this scoped
	// directory, so host lifecycle code must never wait on it.
	lock, err := os.OpenFile(filepath.Join(hooksDir, base+".codex-writer.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return
	}
	defer closeChecked(lock)
	// Issue #2900: a turn end that gives up on the lock is a lost turn. The
	// old 100 ms budget lost one whenever overlapping notify processes (the
	// title helper, a subagent, the main thread) or a slow disk held it that
	// long. codex-notify runs detached from Codex, so waiting longer costs
	// nobody anything; the budget stays bounded so a wedged writer cannot
	// pile up notify processes.
	locked := acquireCodexWriterLock(func() error {
		return syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}, codexWriterLockBudget, codexWriterLockRetry)
	if !locked {
		logCodexNotifyDropped("writer_lock_timeout", instanceID, sessionID, turnID, event, codexNotifyHome())
		return
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) //nolint:errcheck

	path := filepath.Join(hooksDir, base+".json")
	var prior hookStatusFile
	if data, err := os.ReadFile(path); err == nil {
		// An empty file holds no counter to protect. atomicHookWrite renames
		// without fsync, so a crash leaves exactly this — failing closed on it
		// would freeze the session's status for good.
		if len(bytes.TrimSpace(data)) > 0 && json.Unmarshal(data, &prior) != nil {
			// Ambiguous/partial prior state: never reset the durable counter,
			// or two turns can share one identity. Say so, since the session's
			// status stops advancing until the file is repaired.
			slog.Warn("codex_hook_status_unreadable",
				slog.String("instance", instanceID),
				slog.String("path", path),
				slog.Int("bytes", len(data)))
			logCodexNotifyDropped("status_unreadable", instanceID, sessionID, turnID, event, codexNotifyHome())
			return
		}
	} else if !os.IsNotExist(err) {
		slog.Warn("codex_hook_status_unreadable",
			slog.String("instance", instanceID),
			slog.String("path", path),
			slog.String("error", err.Error()))
		logCodexNotifyDropped("status_unreadable", instanceID, sessionID, turnID, event, codexNotifyHome())
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID != "" {
		session.WriteHookSessionAnchor(instanceID, sessionID)
	}
	evidenceSessionID := sessionID
	if evidenceSessionID == "" {
		evidenceSessionID = session.ReadHookSessionAnchor(instanceID)
	}
	started, completed := codexTurnEdge(event)
	turnID = strings.TrimSpace(turnID)
	held := prior // the snapshot as published, before this event edits it
	if started {
		prior.CodexCompletedGeneration = ""
		prior.CodexCompletedSessionID = ""
		prior.CodexTurnSequence++
		prior.CodexStartedSequence = prior.CodexTurnSequence
		prior.CodexCompletedSequence = 0
		if evidenceSessionID != "" && turnID != "" {
			prior.CodexStartedGeneration = fmt.Sprintf("%s:%s", evidenceSessionID, turnID)
			prior.CodexStartedSessionID = evidenceSessionID
		} else {
			prior.CodexStartedGeneration = ""
			prior.CodexStartedSessionID = ""
		}
	}
	completionGeneration := ""
	if evidenceSessionID != "" && turnID != "" {
		completionGeneration = fmt.Sprintf("%s:%s", evidenceSessionID, turnID)
	}
	// The first verified answer is authoritative. Replayed notifications can
	// lack text or carry a different answer. Leave the entire snapshot intact.
	// A late completion of an earlier turn is the same replay: a turn
	// completes once, so a generation with a completion record is older than
	// the snapshot's and must never replace its verified reply. The record
	// is written before the snapshot and has no cap or expiry; the
	// published marker is only a fast path.
	if completed && completionGeneration != "" &&
		((prior.CodexCompletedGeneration == completionGeneration && prior.CodexReplyFrom != "") ||
			(prior.CodexReplyFrom != "" && codexGenerationCompleted(instanceID, completionGeneration)) ||
			((tagged || prior.CodexReplyFrom != "") && codexGenerationPublished(instanceID, evidenceSessionID, completionGeneration))) {
		if turn != nil {
			turn.skipSpool = true
		}
		return
	}
	// Codex's legacy notify contract emits only agent-turn-complete. A complete
	// thread/turn identity therefore supplies both sides of the generation
	// proof; waiting must not depend on a start notification that never occurs.
	if completed && completionGeneration != "" &&
		(prior.Status != "running" || prior.CodexStartedGeneration == "" || completionGeneration == prior.CodexStartedGeneration) {
		prior.CodexStartedGeneration = completionGeneration
		prior.CodexStartedSessionID = evidenceSessionID
		prior.CodexCompletedGeneration = completionGeneration
		prior.CodexCompletedSessionID = evidenceSessionID
		if prior.CodexStartedSequence > 0 && prior.CodexCompletedSequence == 0 {
			prior.CodexCompletedSequence = prior.CodexStartedSequence
		}
	}
	// Identity-less completion is usable only when it closes a retained start
	// edge. Completion-only legacy payloads are ambiguous and fail closed.
	if completed && completionGeneration == "" && prior.Status == "running" &&
		prior.CodexStartedSequence > 0 && prior.CodexCompletedSequence == 0 {
		prior.CodexCompletedSequence = prior.CodexStartedSequence
	}
	prior.Status, prior.SessionID, prior.Event = status, sessionID, event
	prior.Timestamp = time.Now().Unix()
	prior.DoneStatus, prior.DoneSummary, prior.TranscriptPath, prior.Cwd = "", "", "", ""
	prior.CodexReplyFrom, prior.CodexReplyText = "", ""
	var consume func()
	if turn != nil && completed {
		if done, ok := session.ScanDoneSentinel(turn.LastAssistantMessage); ok {
			prior.DoneStatus, prior.DoneSummary = done.Status, done.Summary
		}
		if acceptance != nil && prior.CodexCompletedGeneration == completionGeneration && strings.TrimSpace(turn.LastAssistantMessage) != "" {
			prior.CodexReplyFrom, consume = matchCodexSend(instanceID, sessionID, completionGeneration, turn.prompt)
			if consume != nil {
				prior.CodexReplyText = session.CapTurnText(strings.TrimSpace(turn.LastAssistantMessage), session.MaxTurnTextBytes)
				// The daemon reads a bounded prefix of the snapshot. A reply
				// it cannot decode is lost, so publish without one instead
				// and leave the receipt in place.
				if !fitCodexReplySnapshot(&prior) {
					prior.CodexReplyFrom, prior.CodexReplyText, consume = "", "", nil
				}
			}
		}
	}
	// A completion the snapshot cannot place keeps a verified reply it holds.
	// Turn order is decided from the snapshot alone; a completion of another
	// thread:turn publishes, as every completion did before replies existed.
	if completed && heldCodexReplyIsNewer(held, completionGeneration) {
		if turn != nil {
			turn.skipSpool = true
		}
		logCodexNotifyDropped("older_than_held_reply", instanceID, sessionID, turnID, event, codexNotifyHome())
		return
	}
	// Record the completion before publishing it, but only when a verified
	// reply is involved: this one carries a receipt, or the snapshot holds
	// one. A replay of a recorded turn cannot erase a newer verified reply,
	// so a failed record leaves the snapshot untouched and the receipt in
	// place for a retry. A verified reply also records the turn it
	// replaces, the one completion the snapshot proves is older. Ordinary
	// completions publish as on main.
	var records []string
	if completed && completionGeneration != "" && (consume != nil || held.CodexReplyFrom != "") {
		records = append(records, completionGeneration)
		if consume != nil && held.CodexCompletedGeneration != "" && held.CodexCompletedGeneration != completionGeneration {
			records = append(records, held.CodexCompletedGeneration)
		}
	}
	var recorded []string
	for _, generation := range records {
		created, ok := rememberCodexCompletion(instanceID, generation)
		if !ok {
			for _, made := range recorded {
				forgetCodexCompletion(instanceID, made)
			}
			if turn != nil {
				turn.skipSpool = true
			}
			logCodexNotifyDropped("completion_record_failed", instanceID, sessionID, turnID, event, codexNotifyHome())
			return
		}
		if created {
			recorded = append(recorded, generation)
		}
	}
	published := writeHookStatusFile(instanceID, prior, false)
	if !published {
		for _, made := range recorded {
			forgetCodexCompletion(instanceID, made)
		}
	}
	if consume != nil {
		if !published {
			// Leave the receipt for retry. An unverified ledger entry here
			// would occupy the verified answer's turn key.
			turn.skipSpool = true
			return
		}
		turn.sender = prior.CodexReplyFrom
		consume()
	}
}

// codexStatusReadLimit is the most the daemon reads of a status snapshot
// (maxHookStatusFileSize in internal/session). A longer snapshot does not
// decode there.
const codexStatusReadLimit = 64 << 10

// codexSnapshotSize is the encoded size of s once writeHookStatusFile has
// added its counters, taking each at its widest.
func codexSnapshotSize(s hookStatusFile) int {
	s.TurnSeq, s.PromptTurnSeq = math.MaxUint64, math.MaxUint64
	if generation := strings.TrimSpace(os.Getenv("AGENTDECK_HOOK_GENERATION")); generation != "" {
		s.HookGeneration, s.Sequence, s.InitialMessagePending = generation, math.MaxUint64, true
	}
	data, err := json.Marshal(s)
	if err != nil {
		return math.MaxInt
	}
	return len(data)
}

// fitCodexReplySnapshot bounds a snapshot carrying a verified reply to the
// daemon's read limit. The reply text keeps priority over the done summary;
// whichever is clipped ends in a marker. It reports false when not even a
// clipped reply fits, leaving the summary as it was.
func fitCodexReplySnapshot(s *hookStatusFile) bool {
	if codexSnapshotSize(*s) <= codexStatusReadLimit {
		return true
	}
	summary, reply := s.DoneSummary, s.CodexReplyText
	s.DoneSummary = ""
	s.CodexReplyText = clipCodexSnapshotText(reply, func(v string) bool {
		t := *s
		t.CodexReplyText = v
		return codexSnapshotSize(t) <= codexStatusReadLimit
	})
	if s.CodexReplyText == "" {
		s.DoneSummary, s.CodexReplyText = summary, reply
		return false
	}
	s.DoneSummary = clipCodexSnapshotText(summary, func(v string) bool {
		t := *s
		t.DoneSummary = v
		return codexSnapshotSize(t) <= codexStatusReadLimit
	})
	return true
}

// clipCodexSnapshotText returns text whole if it fits, else its longest
// rune-aligned prefix that fits with a truncation marker, else "".
func clipCodexSnapshotText(text string, fits func(string) bool) string {
	const marker = "…"
	if fits(text) {
		return text
	}
	clip := func(n int) string {
		for n > 0 && !utf8.RuneStart(text[n]) {
			n--
		}
		return text[:n] + marker
	}
	// Longest n in [0, len(text)) whose clip fits; clip(n) grows with n.
	n := sort.Search(len(text), func(n int) bool { return !fits(clip(n)) }) - 1
	if n < 0 {
		return ""
	}
	return clip(n)
}

// heldCodexReplyIsNewer reports whether prior holds a verified reply that a
// completion of generation (thread:turn) cannot be placed after: the reply
// or the completion lacks a thread:turn identity. The snapshot records no
// order between two identified turns, so that completion publishes.
func heldCodexReplyIsNewer(prior hookStatusFile, generation string) bool {
	if prior.CodexReplyFrom == "" || prior.CodexCompletedGeneration == "" {
		return false
	}
	if generation != "" && generation == prior.CodexCompletedGeneration {
		return false
	}
	heldThread := prior.CodexCompletedSessionID
	_, ok := strings.CutPrefix(prior.CodexCompletedGeneration, heldThread+":")
	return heldThread == "" || !ok || generation == ""
}

func handleCodexHooks(args []string) {
	if len(args) == 0 {
		printCodexHooksUsage(os.Stderr)
		exitCLI(1)
	}

	// A help request anywhere in the argument list must print usage and exit
	// without side effects (#1993).
	if hooksHelpRequested(args) {
		printCodexHooksUsage(os.Stdout)
		return
	}

	switch args[0] {
	case "help", "--help", "-h":
		printCodexHooksUsage(os.Stdout)
	case "install":
		handleCodexHooksInstall()
	case "uninstall":
		handleCodexHooksUninstall()
	case "status":
		runCodexHooksStatus(hooksStatusWantsJSON(args[1:]))
	default:
		fmt.Fprintf(os.Stderr, "Unknown codex-hooks subcommand: %s\n", args[0])
		printCodexHooksUsage(os.Stderr)
		exitCLI(1)
	}
}

func printCodexHooksUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: agent-deck codex-hooks <command>")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Manage Codex notify hook integration.")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Commands:")
	fmt.Fprintln(w, "  install      Install or upgrade agent-deck Codex notify hook")
	fmt.Fprintln(w, "  uninstall    Remove agent-deck Codex notify hook")
	fmt.Fprintln(w, "  status       Show current hook install status (--json for machine output)")
}

func handleCodexHooksInstall() {
	configPath := getCodexConfigPath()
	result, err := installCodexHooks(configPath, codexHooksInstallOrUpgrade)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
		return
	}
	switch result.Outcome {
	case codexHooksOutcomeUpgraded:
		fmt.Println("Codex notify hook upgraded successfully.")
	case codexHooksOutcomeAlreadyInstalled:
		fmt.Println("Codex notify hook is already installed.")
	case codexHooksOutcomeSkipped:
		fmt.Fprintf(os.Stderr, "Error: existing notify setting found in %s\n", configPath)
		fmt.Fprintln(os.Stderr, "Please merge manually by setting:")
		fmt.Fprintln(os.Stderr, `  notify = ["agent-deck", "codex-notify"]`)
		exitCLI(1)
		return
	default:
		fmt.Println("Codex notify hook installed successfully.")
	}
	fmt.Printf("Config: %s\n", configPath)
}

func handleCodexHooksUninstall() {
	configPath := getCodexConfigPath()
	// Nothing to remove without a config file. Check before locking so a no-op
	// uninstall does not create config.toml.lock or the codex dir.
	if _, err := os.Stat(configPath); os.IsNotExist(err) {
		fmt.Println("No agent-deck Codex hook found to remove.")
		return
	}
	lock, err := session.AcquireConfigFileLockTimeout(configPath, time.Second)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error locking codex config: %v\n", err)
		exitCLI(1)
	}
	defer lock.Release()
	content, err := readFileOrEmpty(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error reading codex config: %v\n", err)
		exitCLI(1)
	}

	begin := strings.Index(content, codexNotifyMarkerBegin)
	if begin != -1 {
		endRel := strings.Index(content[begin:], codexNotifyMarkerEnd)
		if endRel == -1 {
			fmt.Fprintln(os.Stderr, "Error: malformed agent-deck Codex hook block in config.")
			exitCLI(1)
		}
		end := begin + endRel + len(codexNotifyMarkerEnd)
		rest := strings.TrimPrefix(strings.TrimPrefix(content[end:], "\r"), "\n")
		writeCodexConfig(configPath, content[:begin]+rest)
		fmt.Println("Codex notify hook removed successfully.")
		return
	}

	if updated, removed := removeLegacyCodexNotifyTable(content); removed {
		writeCodexConfig(configPath, updated)
		fmt.Println("Codex notify hook removed successfully.")
		return
	}

	if updated, removed := removeExactCodexNotifyLine(content); removed {
		writeCodexConfig(configPath, updated)
		fmt.Println("Codex notify hook removed successfully.")
		return
	}

	fmt.Println("No agent-deck Codex hook found to remove.")
}

func runCodexHooksStatus(asJSON bool) {
	configPath := getCodexConfigPath()
	if asJSON {
		state := codexHooksStateForConfig(configPath)
		if state == codexHooksNotInstalled {
			state = "not-installed"
		}
		printHooksStatusJSON(hooksStatusJSON{Kind: "codex", State: state, Config: configPath})
		return
	}
	switch codexHooksStateForConfig(configPath) {
	case codexHooksInstalled:
		fmt.Println("Status: INSTALLED")
	case codexHooksLegacy:
		fmt.Println("Status: LEGACY_NOTIFY_TABLE")
		fmt.Println("Run 'agent-deck codex-hooks install' to migrate to current Codex format.")
	case codexHooksCustom:
		fmt.Println("Status: CUSTOM_NOTIFY")
	default:
		fmt.Println("Status: NOT INSTALLED")
		fmt.Println("Run 'agent-deck codex-hooks install' to install.")
	}
	fmt.Printf("Config: %s\n", configPath)
}

// Codex notify-hook state of one CODEX_HOME, as `session show` / `doctor`
// report it. Opt-in creation fills an absent notify setting for local CLI sessions,
// but existing custom settings and failed installs can still leave a session
// using content detection only; that has to be said, not left blank. Unknown is a
// first-class answer: a remote session's CODEX_HOME is on the other host.
const (
	codexHooksInstalled    = "installed"
	codexHooksNotInstalled = "not-installed"
	codexHooksLegacy       = "legacy"
	codexHooksCustom       = "custom"
	codexHooksUnknown      = "unknown"
)

// codexHooksStateForConfig classifies the notify setting of a codex
// config.toml the same way `codex-hooks status` prints it.
func codexHooksStateForConfig(configPath string) string {
	content, _ := readFileOrEmpty(configPath)
	switch {
	case strings.Contains(content, codexNotifyMarkerBegin), codexNotifyExactRe.MatchString(content):
		return codexHooksInstalled
	case hasLegacyCodexNotifyTable(content), codexNotifyTableRe.MatchString(content):
		return codexHooksLegacy
	case codexNotifyKeyRe.MatchString(content):
		return codexHooksCustom
	default:
		return codexHooksNotInstalled
	}
}

// codexHooksStateForInstance resolves the session's CODEX_HOME and classifies
// its config. "" for non-codex tools; unknown (with no path) for a remote
// session.
func codexHooksStateForInstance(inst *session.Instance) (state, configPath string) {
	if inst == nil || !session.IsCodexCompatible(inst.Tool) {
		return "", ""
	}
	home := inst.ResolvedCodexHome()
	if home == "" {
		return codexHooksUnknown, ""
	}
	configPath = filepath.Join(home, "config.toml")
	return codexHooksStateForConfig(configPath), configPath
}

// codexHooksLine is the human line for a hook state; the not-installed case
// names the exact install command for that CODEX_HOME.
func codexHooksLine(state, configPath string) string {
	switch state {
	case codexHooksInstalled:
		return fmt.Sprintf("hooks installed (%s)", configPath)
	case codexHooksLegacy:
		return fmt.Sprintf("hooks legacy notify table (%s); run 'agent-deck codex-hooks install' to migrate", configPath)
	case codexHooksCustom:
		return fmt.Sprintf("hooks custom notify (%s); agent-deck receives no turn events", configPath)
	case codexHooksNotInstalled:
		return fmt.Sprintf("hooks not installed (content detection only); run 'CODEX_HOME=%s agent-deck codex-hooks install'", filepath.Dir(configPath))
	default:
		return "hooks unknown (remote CODEX_HOME)"
	}
}

func getCodexConfigPath() string {
	if codexHome := strings.TrimSpace(os.Getenv("CODEX_HOME")); codexHome != "" {
		return sandboxguard.Must("Codex config (CODEX_HOME)", filepath.Join(codexHome, "config.toml"))
	}
	p, err := sandboxguard.HomeJoin("Codex config (~/.codex/config.toml)", ".codex", "config.toml")
	if err != nil {
		return filepath.Join(os.TempDir(), ".codex", "config.toml")
	}
	return p
}

// writeCodexConfig replaces config.toml atomically, so a crash can't leave it
// torn. It keeps the file at 0600 or stricter (0600 for a new file) and, like
// os.WriteFile, refuses a file the user can't write: the rename would
// otherwise replace it.
func writeCodexConfig(configPath, content string) {
	if _, err := os.Stat(configPath); err == nil {
		f, err := os.OpenFile(configPath, os.O_WRONLY, 0)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error writing codex config: %v\n", err)
			exitCLI(1)
		}
		_ = f.Close()
	}
	if err := os.MkdirAll(filepath.Dir(configPath), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "Error creating codex config dir: %v\n", err)
		exitCLI(1)
	}
	if err := atomicfile.WritePrivate(configPath, []byte(content)); err != nil {
		fmt.Fprintf(os.Stderr, "Error writing codex config: %v\n", err)
		exitCLI(1)
	}
}

func readFileOrEmpty(path string) (string, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func prependCodexNotifyBlock(block, content string) string {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return block
	}
	return strings.TrimRight(block, "\n") + "\n\n" + trimmed + "\n"
}

func removeLegacyCodexNotifyTable(content string) (string, bool) {
	lines := strings.Split(content, "\n")
	out := make([]string, 0, len(lines))
	removed := false

	for idx := 0; idx < len(lines); idx++ {
		line := lines[idx]
		if strings.TrimSpace(line) != "[notify]" {
			out = append(out, line)
			continue
		}

		progIdx := idx + 1
		for progIdx < len(lines) && strings.TrimSpace(lines[progIdx]) == "" {
			progIdx++
		}
		if progIdx < len(lines) && codexLegacyNotifyProgramLineRe.MatchString(lines[progIdx]) {
			removed = true
			idx = progIdx
			continue
		}

		out = append(out, line)
	}

	if !removed {
		return content, false
	}

	updated := strings.TrimSpace(strings.Join(out, "\n"))
	if updated != "" {
		updated += "\n"
	}
	return updated, true
}

func hasLegacyCodexNotifyTable(content string) bool {
	_, removed := removeLegacyCodexNotifyTable(content)
	return removed
}

func removeExactCodexNotifyLine(content string) (string, bool) {
	lines := strings.Split(content, "\n")
	out := make([]string, 0, len(lines))
	removed := false

	for _, line := range lines {
		if codexNotifyExactLineRe.MatchString(line) {
			removed = true
			continue
		}
		out = append(out, line)
	}

	if !removed {
		return content, false
	}

	updated := strings.TrimSpace(strings.Join(out, "\n"))
	if updated != "" {
		updated += "\n"
	}
	return updated, true
}
