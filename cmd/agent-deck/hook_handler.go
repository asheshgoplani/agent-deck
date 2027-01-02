package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
	"github.com/asheshgoplani/agent-deck/internal/costs"
	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/quota"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

var hookHandlerLog = logging.ForComponent(logging.CompSession)

// maxHookPayloadSize limits the size of JSON payloads read from stdin
// to prevent denial-of-service via oversized input.
const maxHookPayloadSize = 1 << 20 // 1 MB

// validInstanceID matches UUID-style instance IDs to prevent path traversal.
var validInstanceID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

// hookPayload represents the JSON payload Claude Code sends to hooks via stdin.
// Only the fields we need are decoded; unknown fields are ignored.
type hookPayload struct {
	AgyEvent       string          `json:"hookEventName"`
	HookEventName  string          `json:"hook_event_name"`
	SessionID      string          `json:"session_id"`
	ConversationID string          `json:"conversation_id"`
	ClientType     string          `json:"client_type"`
	Source         string          `json:"source"`
	Matcher        json.RawMessage `json:"matcher,omitempty"`
	// Cwd is the session's working directory (PROJECT_DIR) as reported by
	// Claude Code on each hook event. Issue #1233: when a running session's
	// registered worktree is renamed/removed, this points at a path that no
	// longer exists; we use it to degrade gracefully rather than erroring on
	// every tool call. Empty when the agent doesn't send a cwd (older Claude
	// Code) — treated as "present" so behavior is unchanged.
	Cwd string `json:"cwd"`
	// StopHookActive is Claude Code's flag: true when this Stop is a
	// continuation induced by a previous Stop-hook block. Issue #1225 uses it
	// to bound consecutive inbox-drain blocks so the conductor cannot loop
	// forever (resets the budget on a genuine user turn boundary).
	//
	// Audit B8: a *bool (not bool) so we can distinguish ABSENT from explicit
	// false. A missing field must NOT be read as "fresh user turn" (which would
	// reset the loop guard every Stop); resolveStopHookActive fails safe to true.
	StopHookActive *bool `json:"stop_hook_active"`

	// Comms Ledger producer fields (docs/comms.md): the text each harness
	// already puts on the wire, forwarded to the daemon's spool instead of
	// discarded. Unknown to a harness that does not send them.
	// Decoded leniently (raw, then read as a string) so a harness that
	// sends an unexpected type for one of them never makes the whole
	// payload undecodable for the status path.
	TranscriptPath       json.RawMessage `json:"transcript_path"`
	TurnID               json.RawMessage `json:"turn_id"`                // Codex hooks only; Claude's Stop has none
	LastAssistantMessage json.RawMessage `json:"last_assistant_message"` // Claude Stop
	Prompt               json.RawMessage `json:"prompt"`                 // Claude UserPromptSubmit, pi before_agent_start
	Settles              json.RawMessage `json:"settles"`                // pi: the capability bit, sent with run_id by a v4+ extension (agent_settled itself is v3+)
	RunID                json.RawMessage `json:"run_id"`                 // pi: the run token minted at agent_start
	ToolName             json.RawMessage `json:"tool_name"`              // PermissionRequest / PreToolUse
	ToolInput            json.RawMessage `json:"tool_input"`             // PermissionRequest / PreToolUse
	WakeNonce            json.RawMessage `json:"wake_nonce"`             // pi before_agent_start of a doorbell's run
	InjectedToken        json.RawMessage `json:"injected_token"`         // pi turn_start: receipt of an injected context
	PriorInjectedToken   json.RawMessage `json:"prior_injected_token"`   // pi before_agent_start: receipt of the run before
	PaneGuest            json.RawMessage `json:"pane_guest"`             // pi: started inside the launched pi's pane, not launched by agent-deck
	PaneHost             json.RawMessage `json:"pane_host"`              // pi: the pi serving the wake socket at AGENTDECK_PI_SOCKET

	// Extra is Hermes' bag of non-top-level hook kwargs (shell_hooks.py
	// forwards {hook_event_name, tool_name, tool_input, session_id, cwd,
	// extra}). Only extra.platform is read: "subagent" marks a delegate_task
	// child's event (issue #2582). Raw so an unexpected shape never makes the
	// payload undecodable.
	Extra json.RawMessage `json:"extra,omitempty"`

	// Reason is Claude Code's SessionEnd reason (clear, resume, logout,
	// prompt_input_exit, other). Raw so an unexpected type never makes the
	// payload undecodable; only the names in claudeSessionEndStatus count.
	Reason json.RawMessage `json:"reason,omitempty"`
}

// maxHookPlatformLen caps the platform string persisted to the status file.
const maxHookPlatformLen = 64

// hookPayloadPlatform returns extra.platform from a Hermes payload, or "".
func hookPayloadPlatform(p hookPayload) string {
	if len(p.Extra) == 0 {
		return ""
	}
	var extra struct {
		Platform json.RawMessage `json:"platform"`
	}
	if err := json.Unmarshal(p.Extra, &extra); err != nil {
		return ""
	}
	platform := strings.TrimSpace(rawString(extra.Platform))
	if len(platform) > maxHookPlatformLen {
		platform = platform[:maxHookPlatformLen]
	}
	return platform
}

// rawString reads a leniently decoded field as a string ("" for anything
// that is not a JSON string).
func rawString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// commsSpoolEdge maps a Claude Code hook event to the comms spool edge it
// carries. Empty edge: nothing to spool for this event. P1 enabled two
// producers (docs/comms.md), Claude through this handler and Codex through
// codex-notify; pi through this handler followed. A Codex Stop hook (recognisable by its turn_id,
// which Claude's Stop does not carry) is never spooled here, so a user who
// also points Codex hooks at hook-handler cannot duplicate a turn the
// notify line already produced. pi's extension sends one agent_settled per
// run: with the run's text it is the turn_end edge, without it (a tool-only,
// aborted or failed run) it is a status edge. Every other harness is
// status-only in P1.
func commsSpoolEdge(p hookPayload) (harness, edge, text, prompt string) {
	if isKimiHookPayload(p) {
		return "", "", "", ""
	}
	turnID := rawString(p.TurnID)
	switch normalizeHookEventKey(p.HookEventName) {
	case "userpromptsubmit":
		if turnID != "" {
			return "", "", "", "" // Codex UserPromptSubmit
		}
		return "claude", session.CommsEdgePromptStart, "", rawString(p.Prompt)
	case "stop":
		if turnID != "" || p.ConversationID != "" {
			return "", "", "", "" // Codex Stop (notify owns the turn) or Cursor stop (status only)
		}
		return "claude", session.CommsEdgeTurnEnd, rawString(p.LastAssistantMessage), ""
	case "agentsettled":
		if p.Source != "pi" {
			return "", "", "", ""
		}
		if text := rawString(p.LastAssistantMessage); strings.TrimSpace(text) != "" {
			return "pi", session.CommsEdgeTurnEnd, text, rawString(p.Prompt)
		}
		return "pi", session.CommsEdgeStatus, "", ""
	case "beforeagentstart":
		if p.Source != "pi" || piGuestOfThePane(p) {
			return "", "", "", ""
		}
		return "pi", session.CommsEdgePromptStart, "", rawString(p.Prompt)
	case "turnstart":
		if p.Source == "pi" && !piGuestOfThePane(p) && strings.TrimSpace(rawString(p.InjectedToken)) != "" {
			return "pi", session.CommsEdgeInjected, "", ""
		}
	}
	return "", "", "", ""
}

// spoolCommsFromHook forwards the hook's text to the daemon's spool when
// the ledger is on. It never writes the ledger itself (the #824 rule), never
// blocks on anything but one small file write, and never fails the hook.
func spoolCommsFromHook(instanceID string, p hookPayload) {
	harness, edge, text, prompt := commsSpoolEdge(p)
	if edge == "" || !session.CommsLedgerEnabled() {
		return
	}
	if harness == "pi" && (edge == session.CommsEdgePromptStart || edge == session.CommsEdgeInjected) && !piLedgerConsumer(instanceID, p) {
		return
	}
	sessionID := strings.TrimSpace(p.SessionID)
	if sessionID == "" {
		sessionID = strings.TrimSpace(p.ConversationID)
	}
	transcript := ""
	if harness == "claude" {
		if clean, ok := session.ValidateTranscriptPath(rawString(p.TranscriptPath)); ok {
			transcript = clean
		}
	}
	entry := session.CommsSpoolEntry{
		Harness: harness, Event: p.HookEventName, Edge: edge, Instance: instanceID,
		SessionID: sessionID, TurnID: strings.TrimSpace(rawString(p.TurnID)), Text: text, Prompt: prompt,
		RunID:          strings.TrimSpace(rawString(p.RunID)),
		TranscriptPath: transcript, Cwd: strings.TrimSpace(p.Cwd), TSignal: time.Now().UnixMilli(),
	}
	if edge == session.CommsEdgeStatus {
		entry.From, entry.State = "running", "waiting"
	}
	if harness == "pi" && edge == session.CommsEdgePromptStart {
		entry.WakeNonce = strings.TrimSpace(rawString(p.WakeNonce))
	}
	if edge == session.CommsEdgeInjected {
		entry.InjectedToken = strings.TrimSpace(rawString(p.InjectedToken))
	}
	if harness == "pi" && edge == session.CommsEdgeTurnEnd {
		// The turn is still recorded; only the parent's consumer acknowledges
		// with its prompt (CodeRabbit, #3024), and only its turn ends the
		// prompt the parent's own turn started with.
		entry.PiNotConsumer = !piLedgerConsumer(instanceID, p)
	}
	if err := session.WriteCommsSpool(entry); err != nil {
		hookHandlerLog.Warn("comms_spool_write_failed",
			slog.String("instance", instanceID), slog.String("event", p.HookEventName), slog.String("error", err.Error()))
	}
}

// piGuestOfThePane reports a pi that is not the one agent-deck launched in
// this pane: a pi started inside it (a subagent's `pi -p`, a script) inherits
// AGENTDECK_INSTANCE_ID and AGENTDECK_PI_SOCKET, and also the launched pi's
// pid in AGENTDECK_PI_HOST_PID, so its extension knows it is a guest, serves
// nothing, and says so on every payload. The ledger's context and receipts
// belong to the launched pi alone: a guest's run start is given no context and
// acknowledges nothing, and its receipts are never applied, so the parent's
// records stay pending for the parent. (Like Claude's background-worker drop,
// #2683, but only for the ledger's consumer edges.)
func piGuestOfThePane(p hookPayload) bool {
	return p.Source == "pi" && rawBool(p.PaneGuest)
}

// piLedgerConsumer reports a pi payload that may take the ledger's consumer
// edges for instanceID: its context, its receipts and its run starts. Never a
// guest of the pane, nor a pi of a parent enrolled as another harness; and for
// a parent whose launch exported the wake socket, only the pi that serves it
// (pane_host). A pi in another tmux pane or window of the parent's session
// inherits the session's AGENTDECK_INSTANCE_ID but not the launch's socket or
// host pid, so it is no guest, yet serves nothing: it is given none of the
// parent's records, which wait for the parent (session.PiLedgerAdmits).
func piLedgerConsumer(instanceID string, p hookPayload) bool {
	if piGuestOfThePane(p) {
		return false
	}
	return session.PiLedgerAdmits(instanceID, rawBool(p.PaneHost))
}

// piBeforeAgentStart prints the context a pi run starts with: what the
// ledger owes the parent, acknowledging the doorbell whose nonce the run
// carries. A pi session the ledger does not serve prints nothing and its inbox
// is left alone (listed parents only), and so does a pi that is not the
// parent's consumer (piLedgerConsumer).
func piBeforeAgentStart(instanceID string, p hookPayload) {
	if !piLedgerConsumer(instanceID, p) {
		return
	}
	// The previous run's receipt rides this run start, so the attempt is accepted
	// (and settled below) without waiting for the daemon to ingest the spooled one.
	session.AcceptPriorInjection(instanceID, strings.TrimSpace(rawString(p.PriorInjectedToken)))
	dl, ok := session.LedgerPromptContext(instanceID, rawString(p.Prompt), strings.TrimSpace(rawString(p.WakeNonce)), true)
	if !ok {
		return
	}
	printed := false
	if dl.Text != "" {
		out := dl.Text
		if dl.Token != "" {
			// The last line, in the form the extension strips; it echoes the
			// token back once it has really injected the context.
			out = strings.TrimRight(out, "\n") + "\n<!-- agent-deck-delivery:" + dl.Token + " -->"
		}
		_, err := fmt.Println(out)
		printed = err == nil
	}
	dl.Done(printed)
}

// resolveStopHookActive fails safe (audit B8): an absent stop_hook_active is
// treated as active=true (this Stop counts against the MaxStopHookBlocks budget)
// rather than false (which would reset the budget). Only an EXPLICIT false — a
// genuine user turn boundary that Claude Code is asserting — resets the guard.
// This keeps the loop bounded even if Claude Code ever omits the field.
func resolveStopHookActive(p hookPayload) bool {
	return p.StopHookActive == nil || *p.StopHookActive
}

// hookStatusFile is the JSON written to ~/.agent-deck/hooks/{instance_id}.json
type hookStatusFile struct {
	Status string `json:"status"`
	// ExitDisposition qualifies a SessionEnd's legacy status (issue #3603;
	// see hookRecordOnDisk and session.HookRecordStatus).
	ExitDisposition string `json:"exit_disposition,omitempty"`
	SessionID       string `json:"session_id,omitempty"`
	Event           string `json:"event"`
	Timestamp       int64  `json:"ts"`
	ReceivedAt      int64  `json:"received_at_ns,omitempty"`
	// PriorWaitingNS is set on a restart (session.IsRestartHook) or "dead"
	// record written over a "waiting" turn: when that turn was received.
	// Readers order it against the user's visit on restart and "dead"
	// records (session.RestartPriorWaitingNS, session.HookTurnUnseen).
	PriorWaitingNS           int64  `json:"prior_waiting_ns,omitempty"`
	CodexStartedGeneration   string `json:"codex_started_generation,omitempty"`
	CodexCompletedGeneration string `json:"codex_completed_generation,omitempty"`
	CodexStartedSessionID    string `json:"codex_started_session_id,omitempty"`
	CodexCompletedSessionID  string `json:"codex_completed_session_id,omitempty"`
	CodexReplyFrom           string `json:"codex_reply_from,omitempty"`
	CodexReplyText           string `json:"codex_reply_text,omitempty"`
	CodexTurnSequence        uint64 `json:"codex_turn_sequence,omitempty"`
	CodexStartedSequence     uint64 `json:"codex_started_sequence,omitempty"`
	CodexCompletedSequence   uint64 `json:"codex_completed_sequence,omitempty"`
	HookGeneration           string `json:"hook_generation,omitempty"`
	// LaunchToken is the AGENTDECK_LAUNCH_TOKEN of the process whose hook
	// wrote the record (issue #3603, session.LaunchTokenEnv): it ties a
	// clean exit to that launch.
	LaunchToken string `json:"launch_token,omitempty"`
	Sequence    uint64 `json:"sequence,omitempty"`
	// TurnSeq counts the instance's turn edges (UserPromptSubmit and Stop),
	// one per edge, for the life of the hook file (#3012). Every write carries
	// it forward under the status lock, so a /clear, a compaction or a new
	// process's SessionStart never loses it, and it does not depend on the
	// [health] event history. A file written before it existed reads as 0.
	TurnSeq uint64 `json:"turn_seq,omitempty"`
	// PromptFromID is the sender named by the envelope of the last
	// UserPromptSubmit, and PromptTurnSeq the turn_seq that prompt edge
	// wrote (issue #3131). A prompt with no envelope clears both; every other
	// write carries them forward. The daemon attributes a turn whose prompt
	// is outside the transcript tail window to PromptFromID only when
	// turn_seq == PromptTurnSeq+1, i.e. the one edge since is that turn's
	// Stop. Like turn_seq they are lost when the TUI removes the file on
	// attach-return, which only leaves such a turn unknown, as before.
	PromptFromID  string `json:"prompt_from_id,omitempty"`
	PromptTurnSeq uint64 `json:"prompt_turn_seq,omitempty"`
	// Settles is the writer's capability bit (a v4+ extension: it sends
	// agent_settled keyed by run; v3 sends agent_settled without the bit) and
	// PiRunID the run token the extension minted at agent_start, both from the
	// turn_start and turn_end payloads; an older extension sends neither. PiSettle* are a run's
	// identity, merged in by its agent_settled; every other write rebuilds the
	// file, so the next turn_start erases them.
	Settles bool   `json:"settles,omitempty"`
	PiRunID string `json:"pi_run_id,omitempty"`
	// PiOrphanRuns lists settles-capable runs that never settled (aborted, or
	// ended unsettled) and were overwritten by a newer run's status, oldest first,
	// at most piOrphanRunsMax. Every pi write carries it forward, so no write can
	// erase an entry; the daemon emits each run once under its own run key.
	PiOrphanRuns          []piOrphanRun `json:"pi_orphan_runs,omitempty"`
	piSource              bool          // set by the writer: a pi-sourced write, run fields or not
	PiSettleTurnID        string        `json:"pi_settle_turn_id,omitempty"`
	PiSettleSessionID     string        `json:"pi_settle_session_id,omitempty"`
	PiSettledAt           int64         `json:"pi_settled_at,omitempty"`
	InitialMessagePending bool          `json:"initial_message_pending,omitempty"`
	// DoneStatus/DoneSummary carry a worker-printed completion sentinel
	// detected on the Stop edge (issue #1186). omitempty so ordinary Stops
	// (no sentinel) leave the fields absent, which the daemon reads as
	// "no finished event to emit."
	DoneStatus  string `json:"done_status,omitempty"`
	DoneSummary string `json:"done_summary,omitempty"`
	// TranscriptPath is persisted ONLY when the Stop-edge sentinel scan was
	// inconclusive because the turn's assistant record had not flushed yet
	// (issue #1186 flush race). The daemon re-scans this path on its poll
	// loop; the synchronous Stop hook (#1225) must not wait out the flush.
	TranscriptPath string `json:"transcript_path,omitempty"`
	// Cwd is the working directory the hook payload reported for this event.
	// Issue #1729: the session-binding path uses it as same-session evidence —
	// a candidate session id whose cwd is provably outside the instance's
	// declared paths (e.g. a headless `claude -p` worker at $TMPDIR that
	// inherited AGENTDECK_INSTANCE_ID) must never bind. omitempty keeps legacy
	// files byte-identical when the agent sends no cwd.
	Cwd string `json:"cwd,omitempty"`
	// Platform is extra.platform from a Hermes payload. Issue #2582: an event
	// with platform "subagent" comes from a delegate_task child and never
	// binds the entry's Hermes session. omitempty keeps other agents' files
	// unchanged.
	Platform string `json:"platform,omitempty"`
	// ClientType identifies Kimi's native hook payload so later status readers
	// can bind only events from the official CLI.
	ClientType string `json:"client_type,omitempty"`

	kimiOwnedSessionID string
	// hermesOwnedSessionID is never written to the status file: it is the
	// Hermes session id this event records as the entry's own (#2582), saved
	// to the entry's sidecar once the event passes the generation check.
	hermesOwnedSessionID string
	// hermesPlatformKnown: the event carried extra.platform. Without it the
	// record never replaces an id already recorded (see
	// session.WriteHermesOwnedSessionID).
	hermesPlatformKnown bool
}

type hookGenerationControl struct {
	Generation            string `json:"generation"`
	NextSequence          uint64 `json:"next_sequence"`
	InitialMessagePending bool   `json:"initial_message_pending,omitempty"`
	// CwdRoots (Hermes) are the entry's directories as its hook sees them,
	// written by the seed and carried through each rewrite.
	CwdRoots []string `json:"cwd_roots,omitempty"`
}

// normalizeHookEventKey folds hook event names from Claude (PascalCase), Cursor
// (camelCase), Hermes (snake_case), and Codex into a single lookup key.
func normalizeHookEventKey(event string) string {
	s := strings.ToLower(strings.TrimSpace(event))
	return strings.NewReplacer("_", "", "-", "", " ", "").Replace(s)
}

func isStopHookEvent(event string) bool {
	return normalizeHookEventKey(event) == "stop"
}

func isKimiHookPayload(p hookPayload) bool {
	return strings.TrimSpace(p.ClientType) == "kimi_code_cli"
}

func mapHookEventToStatus(p hookPayload) string {
	if isKimiHookPayload(p) {
		switch normalizeHookEventKey(p.HookEventName) {
		case "turnstarted":
			return "running"
		case "interrupt", "stopfailure":
			return "waiting"
		case "posttooluse", "posttoolusefailure":
			return "running"
		}
	}
	if normalizeHookEventKey(p.HookEventName) == "sessionend" {
		if status, ok := claudeSessionEndStatus(rawString(p.Reason)); ok {
			return status
		}
	}
	return mapEventToStatus(p.HookEventName)
}

// claudeSessionEndStatus maps the reason of a Claude Code SessionEnd (issue
// #3603). The user quitting (/exit, Ctrl-D, logout) is a clean exit: "exited",
// which the dead pane turns into stopped, not error. /clear and /resume end
// the conversation but not the process, which is back at its prompt: waiting,
// never an exit. Any other reason (other, none, an unknown or non-string
// value) is not matched and keeps the plain SessionEnd mapping, "dead".
func claudeSessionEndStatus(reason string) (string, bool) {
	switch reason {
	case "prompt_input_exit", "logout":
		return session.HookStatusExited, true
	case "clear", "resume":
		return "waiting", true
	}
	return "", false
}

// hookRecordOnDisk is how a mapped status is written to the hook file. Two
// SessionEnd outcomes of issue #3603 keep a status an older agent-deck
// already understands, with the new meaning in the optional exit_disposition
// field (session.HookRecordStatus reads both back):
//   - the user quit ("exited") is written as "waiting": an older reader takes
//     a dead pane after it as stopped, as a newer one does.
//   - a /clear or /resume ("waiting" from a SessionEnd) is written as
//     "dead", the status every SessionEnd had before: an older reader judges
//     a crash after it as it always did.
func hookRecordOnDisk(status, event string) (string, string) {
	switch {
	case status == session.HookStatusExited:
		return "waiting", session.HookExitDispositionExited
	case session.HookConversationSwitch(status, event):
		return "dead", session.HookExitDispositionSwitch
	}
	return status, ""
}

// mapEventToStatus maps a hook event to an agent-deck status string.
// Status semantics in agent-deck:
//   - "running" = agent is actively processing (green)
//   - "waiting" = agent is at the prompt, waiting for user input (orange)
//   - "dead"    = Session ended
func mapEventToStatus(event string) string {
	switch normalizeHookEventKey(event) {
	case "sessionstart":
		return "waiting" // at initial prompt, waiting for user input
	case "beforeagent":
		return "running" // Gemini received user input and is processing
	case "afteragent":
		return "waiting" // Gemini completed response, back to waiting
	case "prellmcall":
		return "running" // Hermes: turn started (LLM/tool-calling loop), agent is working
	case "postllmcall":
		return "waiting" // Hermes: turn complete, final response produced, back at prompt
	case "pretoolcall", "pretooluse":
		return "running" // executing a tool call
	case "posttoolcall":
		// Hermes only (other tools' post-tool events normalize to
		// "posttooluse"). Mid-turn a finished tool call means the LLM is
		// generating the next step, not that the agent is back at the prompt;
		// post_llm_call owns the turn-end waiting edge.
		return "running"
	case "posttooluse", "posttoolusefailure":
		return "waiting" // finished a tool call, back at prompt
	case "onsessionstart":
		return "waiting" // Hermes session started, waiting for first prompt
	case "onsessionend":
		// Hermes fires on_session_end at the end of EVERY run_conversation
		// call — once per user message — NOT at process exit. It is the
		// turn-end edge, and the only one an interrupted turn gets
		// (post_llm_call is skipped when interrupted). Mapping it to dead
		// showed an error ✕ after every completed turn.
		return "waiting"
	case "onsessionfinalize":
		return "dead" // Hermes process exit / session reset — the real session end
	case "turnstart":
		return "running" // pi: a turn began (one LLM response + its tool calls)
	case "turnend":
		return "waiting" // pi: the turn finished, back at the prompt
	case "sessionshutdown":
		// pi fires session_shutdown before a session runtime is torn down —
		// process exit as well as the /new, /resume and fork replacements. It
		// is the real session end, the pi analogue of Hermes'
		// on_session_finalize, so it maps to dead rather than waiting; a
		// replacement flow immediately emits session_start again, which
		// restores waiting.
		return "dead"
	case "preapirequest", "postapirequest":
		// Per-API-call heartbeat within a turn: refreshes "running" so a
		// long multi-step turn doesn't outlive the hook freshness window
		// and fade to idle mid-work.
		return "running"
	case "userpromptsubmit", "beforesubmitprompt", "preinvocation":
		return "running" // user sent prompt or agent invocation started, agent is processing
	case "stop":
		return "waiting" // agent finished, back at prompt waiting for user
	case "permissionrequest":
		return "waiting" // agent needs permission approval
	case "notification":
		// Notification events with permission_prompt|elicitation_dialog matcher
		// are mapped to "waiting" by the caller after checking the matcher.
		// Default notification is informational, treat as no status change.
		return ""
	case "sessionend":
		return "dead"
	case "precompact":
		return "" // Observability only; context-% monitoring handles /clear proactively
	default:
		return ""
	}
}

// handleHookHandler processes a Claude Code hook event.
// Reads JSON from stdin, maps the event to a status, and writes a status file.
// Always exits 0 to avoid blocking Claude Code.
func handleHookHandler() {
	handleHookHandlerReceivedAt(time.Now())
}

// Capture ordering before reading stdin or doing any event-specific work.
func handleHookHandlerReceivedAt(receivedAt time.Time) {
	startHookDeadline()
	instanceID := os.Getenv("AGENTDECK_INSTANCE_ID")
	if instanceID == "" {
		// No instance ID means this Claude session isn't managed by agent-deck.
		// Exit silently without error.
		return
	}

	// Validate instance ID to prevent path traversal via crafted env vars.
	if !validInstanceID.MatchString(instanceID) || strings.Contains(instanceID, "..") {
		return
	}

	// Read stdin with size limit to prevent DoS via oversized payloads.
	data, err := io.ReadAll(io.LimitReader(os.Stdin, maxHookPayloadSize))
	if err != nil || len(data) == 0 {
		return
	}

	var payload hookPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		return
	}
	if payload.AgyEvent != "" {
		// Native Antigravity hooks are never Claude hooks. In particular
		// do not accept their transcriptPath as a Claude transcript.
		if payload.HookEventName == "" && payload.SessionID == "" && payload.ConversationID == "" {
			var native agyHookPayload
			if json.Unmarshal(data, &native) == nil {
				handleAgyHook(instanceID, native, receivedAt)
			}
		}
		return
	}
	// Who fired this hook (hook_claude_process.go), decided once from the
	// process tree and Claude's own session records, never from the payload.
	// A hook proven to come from another Claude than the pane's own is
	// dropped whole, before any side effect (status, trace, comms spool,
	// inbox, ledger, turn origin):
	//   - issue #2683: a Claude background/supervisor worker carries the env
	//     of whichever pane first started it;
	//   - issue #3617: a headless `claude -p` (or any Claude started inside
	//     the pane's Claude) inherits AGENTDECK_INSTANCE_ID.
	var proc claudeHookProcess
	if !isKimiHookPayload(payload) {
		proc = inspectClaudeHookProcess()
		hookSessionID := strings.TrimSpace(payload.SessionID)
		if hookSessionID == "" {
			hookSessionID = strings.TrimSpace(payload.ConversationID)
		}
		if proc.backgroundWorker() {
			logBgWorkerHookDropOnce(instanceID, hookSessionID, payload.HookEventName)
			return
		}
		if reason := proc.foreignReason(otherAgentShapedPayload(payload)); reason != "" {
			logForeignClaudeHookOnce(instanceID, hookSessionID, "reject", "hook_from_"+reason, "", payload.HookEventName)
			return
		}
	}
	// Agent activity tracing (ASK-129): one redacted spool line, no SQLite,
	// errors ignored; a no-op unless [trace] level / AGENTDECK_TRACE is on.
	// Before the PreToolUse sync gate: tracing records every tool edge it is
	// given, the gate only protects the status file's ordering. After the
	// background-worker drop (#2683): those hooks belong to no pane, so a
	// trace span keyed on this instance would misattribute them too.
	spoolTraceFromHook(instanceID, data, receivedAt)
	if payload.HookEventName == "PreToolUse" && os.Getenv(session.PreToolHookSyncMarkerEnv) != "1" {
		// An old async hook can first be scheduled after a newer Stop or
		// permission event. No payload timestamp can recover that order.
		// Only the installed synchronous receiver may publish this edge.
		return
	}

	// Issue #1233: gracefully degrade when the session's working directory
	// (PROJECT_DIR / cwd) has been renamed or removed out from under a running
	// session — e.g. a git worktree renamed while the session is live. Rather
	// than emitting a FATAL-class error on every single tool call, log a single
	// WARN (deduped per instance+path) that points at the moved path and
	// suggests `agent-deck session move`, then soft-skip this invocation.
	if projectDirMissing(payload.Cwd) {
		warnProjectDirMissingOnce(instanceID, payload.Cwd)
		return
	}

	// Comms Ledger: spool the text this event carries (Claude Stop and
	// UserPromptSubmit, pi agent_settled).
	spoolCommsFromHook(instanceID, payload)

	// Turn origin (standing orders): a Claude prompt records whether an
	// order or a heartbeat started this turn; the turn's Stop clears it,
	// unless the Stop is blocked below and the same turn goes on.
	stopBlocked := false
	// Issue #3617: the one ownership decision (hook_claude_process.go). Only
	// a hook proven to be the instance's launched agent may consume the inbox
	// or the ledger. An UNKNOWN hook (evidence missing or unreadable)
	// consumes nothing: the records wait, and the wait is visible (the
	// instance's inbox-deferred marker: no TTL sweep, a wake line that names
	// `agent-deck inbox drain`, inbox_deferred_<reason> in session show).
	// The turn origin fails safe: an unknown hook may SET an unattended
	// origin when none is set, never overwrites one, and may clear only an
	// origin it set itself; only the owner clears any. Everything else it
	// does runs as before.
	//
	// Round 5: the deferral marker is lifted only once the owner's drains
	// have delivered the whole backlog (settleInboxDeferral, after them),
	// never before a budget-limited partial drain, so nothing that waited is
	// ever TTL-swept. An unknown hook below the agent proven in this receipt
	// generation, while it is still alive, is a child of a healthy session:
	// no deferral mark. Round 6: a Claude started beside it in the pane's
	// shell (the proven one suspended or in the background) is not below
	// it, so its wait is marked, with the cure.
	inboxOwner := true
	edge := claudeTurnEdge(payload)
	hookSID := strings.TrimSpace(payload.SessionID)
	claudeShaped := !isKimiHookPayload(payload) && !otherAgentShapedPayload(payload) && payload.Source != "pi"
	if edge != "" && !isKimiHookPayload(payload) {
		inboxOwner = proc.Verdict == verdictOwner
		if !inboxOwner {
			logForeignClaudeHookOnce(instanceID, hookSID, "reject", "inbox_deferred_"+proc.Reason, "", payload.HookEventName)
		}
		if inboxOwner {
			if err := session.RecordOwnerProven(instanceID, proc.receipt, proc.agentPID); err != nil {
				hookHandlerLog.Warn("owner_proven_write_failed", slog.String("error", err.Error()))
			}
		}
		if edge == "prompt" || edge == "stop" {
			switch {
			case inboxOwner:
				// Deferred: runs after this hook's drains.
				defer settleInboxDeferral(instanceID)
			case childOfHealthySession(instanceID, proc):
				// A child of the healthy, proven session: nothing to mark.
			default:
				if err := session.RecordInboxDeferred(instanceID, proc.Reason); err != nil {
					hookHandlerLog.Warn("inbox_deferred_write_failed", slog.String("error", err.Error()))
				}
			}
		}
	} else if otherAgentShapedPayload(payload) && isPromptOrStopHookEvent(payload.HookEventName) && claudeInstanceFn(instanceID) {
		// A Claude instance's own Claude never sends another agent's
		// payload shape: a Codex (turn_id) or Cursor (conversation_id)
		// prompt or Stop under a Claude instance is a child run from the
		// pane (e.g. `codex exec` from a Bash tool). It consumes nothing.
		inboxOwner = false
		logForeignClaudeHookOnce(instanceID, hookSID, "reject", "inbox_deferred_other_agent_payload", "", payload.HookEventName)
	}
	switch edge {
	case "prompt":
		if err := session.RecordTurnOriginFor(instanceID, hookSID, rawString(payload.Prompt), inboxOwner); err != nil {
			hookHandlerLog.Warn("turn_origin_write_failed", slog.String("error", err.Error()))
		}
	case "start":
		session.ClearTurnOriginOnSessionStart(instanceID, hookSID, inboxOwner)
	case "stop":
		defer func() {
			if !stopBlocked {
				session.EndTurnOrigin(instanceID, hookSID, inboxOwner)
			}
		}()
	}

	// pi's before_agent_start: the extension returns this hook's stdout as the
	// run's injected message, so print the ledger's context as plain text (not
	// Claude's JSON envelope). It carries no status.
	if payload.Source == "pi" && normalizeHookEventKey(payload.HookEventName) == "beforeagentstart" {
		piBeforeAgentStart(instanceID, payload)
		return
	}

	// pi's tool_heartbeat renews a running record while one tool call runs and
	// pi sends nothing else. It is no status edge, so it never reaches the
	// mapping below.
	if payload.Source == "pi" && normalizeHookEventKey(payload.HookEventName) == "toolheartbeat" {
		touchPiRunning(instanceID, payload)
		return
	}

	// Map event to status
	status := mapHookEventToStatus(payload)

	// Special handling for Notification events: only map to "waiting" if
	// the matcher indicates a permission prompt or elicitation dialog
	if normalizeHookEventKey(payload.HookEventName) == "notification" && payload.Matcher != nil {
		var matcher string
		if err := json.Unmarshal(payload.Matcher, &matcher); err == nil {
			if matcher == "permission_prompt" || matcher == "elicitation_dialog" {
				status = "waiting"
			}
		}
	}

	if status == "" {
		if payload.Source == "pi" && normalizeHookEventKey(payload.HookEventName) == "agentsettled" {
			mergePiSettle(instanceID, payload)
		}
		// Unknown or unhandled event, nothing else to write
		return
	}

	// Issue #1186: on the Stop edge — the completion edge — scan the transcript
	// tail for a worker-printed completion sentinel. When present, persist the
	// parsed outcome into the hook status file so the daemon can emit a
	// distinct "finished" event to the parent instead of the conductor having
	// to poll artifacts. When the turn's assistant record has not flushed yet
	// (Claude Code can fire Stop before appending it), persist the transcript
	// path instead and let the daemon finish the scan — the Stop hook runs
	// SYNCHRONOUSLY (#1225), so waiting out the flush here would add turn-end
	// latency to every managed session. Absent on ordinary mid-task Stops, so
	// the existing "waiting" behavior is unchanged.
	sessionID := strings.TrimSpace(payload.SessionID)
	if sessionID == "" {
		sessionID = strings.TrimSpace(payload.ConversationID)
	}

	scan := doneScanResult{}
	if !isKimiHookPayload(payload) && isStopHookEvent(payload.HookEventName) {
		scan = detectDoneSentinel(data)
	}
	var pi piRunInfo
	if payload.Source == "pi" {
		pi = piRunInfo{Settles: rawBool(payload.Settles), RunID: strings.TrimSpace(rawString(payload.RunID)), Source: true}
	}
	// Issue #3131: the prompt's sender, recorded at prompt time so a turn
	// that outgrows the daemon's transcript tail window is still attributed.
	promptFrom := ""
	if claudeTurnEdge(payload) == "prompt" {
		promptFrom = session.PromptSender(rawString(payload.Prompt))
	}
	writeHookStatusFull(instanceID, status, sessionID, payload.HookEventName, payload.Cwd, hookPayloadPlatform(payload), payload.ClientType, scan, receivedAt, pi, promptFrom)
	if isKimiHookPayload(payload) {
		return
	}
	if payload.HookEventName == "PreToolUse" {
		// This high-frequency edge only publishes activity. Lifecycle hooks
		// still own metadata reconciliation, costs, and Recall indexing.
		return
	}

	// #572: Sync agent-deck title from Claude Code's --name / /rename value.
	// Event-driven so user-facing rename lands within one hook tick; silent
	// no-op when no name is set (sessions started without --name keep the
	// existing agent-deck adjective-noun title).
	applyClaudeTitleSync(instanceID, sessionID)

	// Propagate Claude Code's /cd working-directory change (v2.1.169+) so the
	// TUI/web display and transcript lookups track the current cwd.
	applyClaudeCwdSync(instanceID, payload.Cwd)

	// Write cost event if this hook contains usage data
	logCostDebug("hook event=%s instance=%s status=%s", payload.HookEventName, instanceID, status)
	writeCostEvent(instanceID, data)

	// Recall trigger (docs/recall.md): on the turn-end and session-end
	// edges, queue this session's transcript and, budget permitting, index
	// it right away. Behind recover(): recall can never fail the hook.
	recallHookTrigger(instanceID, payload.HookEventName, data)

	// PermissionRequest in DSP-launched, agent-deck-managed sessions: emit an
	// explicit allow decision so headless / /remote-control contexts (which
	// have no UI fallback) do not silently deny. DSP is the user-declared
	// trust signal; the hook just makes that declaration consistent across
	// interactive and non-interactive Claude UIs. Without this, a sync hook
	// that exits with no decision falls through to Claude Code's default,
	// which denies in UI-less contexts. Status-tracking behavior above is
	// unchanged.
	//
	// A turn started by a standing order or a heartbeat has nobody to answer
	// the prompt: it is denied at once (before the DSP allow) and the owner
	// gets a NEED, instead of the conductor waiting forever.
	if normalizeHookEventKey(payload.HookEventName) == "permissionrequest" {
		if origin := session.LoadTurnOrigin(instanceID); origin != "" {
			denyUnattendedPermission(instanceID, origin, payload)
		} else if claudeShaped && proc.Verdict != verdictOwner && claudeInstanceFn(instanceID) {
			// Issue #3617: under a Claude instance, a hook not proven the
			// instance's own Claude never gets agent-deck's allow; Claude's
			// own prompt decides.
		} else if parentIsDSP() {
			fmt.Println(`{"hookSpecificOutput":{"hookEventName":"PermissionRequest","permissionDecision":"allow"}}`)
		}
	}

	// Conductor fleet snapshot: on the Claude turn-start edges (UserPromptSubmit,
	// SessionStart), a parent session gets a compact children-status snapshot
	// injected as additionalContext. State, not events — complements the #1225
	// Stop-edge drain below, which delivers queued deltas. No-op for sessions
	// without children; AGENTDECK_NO_CHILDREN_CONTEXT=1 opts a session out.
	//
	// Issue #2469: the same hook first drains the parent's durable inbox and
	// injects the records (text included) as additionalContext, so the turn
	// a wake nudge, a heartbeat or a human started already carries every
	// pending child record and the model acts with zero tool calls. The
	// fleet snapshot follows, as a one-line delta emitted only when changed.
	if ctxEvent := claudeContextEventName(payload.HookEventName); ctxEvent != "" {
		isSessionStart := normalizeHookEventKey(payload.HookEventName) == "sessionstart"
		var parts []string
		// Fleet snapshot first: it is the slow part (a storage load) and the
		// hook's output is discarded on timeout, so consuming the inbox is the
		// LAST thing done before printing.
		if os.Getenv("AGENTDECK_NO_CHILDREN_CONTEXT") != "1" {
			if summary := buildChildrenContextSummary(instanceID, isSessionStart); summary != "" {
				parts = append(parts, summary)
			}
		}
		// Drain only on UserPromptSubmit, which the install makes synchronous;
		// SessionStart is async and its additionalContext timing is the
		// harness's, so records are never consumed there.
		// Only the instance's proven own Claude consumes (issue #3617).
		var ledger *session.LedgerDelivery
		if !isSessionStart && inboxOwner {
			// Comms Ledger canary: an enrolled parent reads its records
			// from the ledger (acknowledging what a wake line showed);
			// every other session keeps the inbox drain.
			// The ledger's context already ends with what the inbox holds.
			if dl, ok := session.LedgerPromptContext(instanceID, rawString(payload.Prompt), "", false); ok {
				ledger = dl
				if dl.Text != "" {
					parts = append([]string{dl.Text}, parts...)
				}
			} else if drained, _, derr := session.DrainForPrompt(instanceID); derr == nil && drained != "" {
				parts = append([]string{drained}, parts...)
			}
		}
		printed := false
		if len(parts) > 0 {
			if out := childrenContextJSON(ctxEvent, strings.Join(parts, "\n")); out != "" {
				_, err := fmt.Println(out)
				printed = err == nil
			}
		}
		ledger.Done(printed)
	}

	// Issue #1225: on the Stop edge (the turn boundary), a parent drains its
	// durable per-parent outbox and injects any pending child completions via
	// {decision:"block",reason} — so a BUSY conductor still receives every
	// completion at its very next free turn, with zero forced interrupts and
	// zero loss. No-op when the inbox is empty (the common case for non-parent
	// sessions), and bounded by a max-consecutive-block guard so it can't loop.
	//
	// NOTE: Claude Code only reads this decision when the Stop hook runs
	// SYNCHRONOUSLY. The install flips the conductor's Stop hook to sync — see
	// the maintainer note in the PR. Emitting here is harmless under the legacy
	// async install (Claude ignores stdout) and activates once sync lands.
	if isStopHookEvent(payload.HookEventName) && inboxOwner && stopHookDrainEnabled(getClaudeConfigDirForHooks()) {
		// Comms Ledger canary: the turn that ended confirms what it carried;
		// urgent ledger records pending block once more. When the ledger does
		// not block, the inbox's Stop drain runs for what the inbox holds.
		// The ledger's Stop decision already ran the inbox's Stop drain
		// (leaving out turns the ledger showed) when it did not block itself.
		if dl, ledgerOK := session.LedgerStopDecision(instanceID, resolveStopHookActive(payload)); ledgerOK {
			printed := false
			if dl.Blocked {
				stopBlocked = true
				if out, mErr := json.Marshal(dl.Decision); mErr == nil {
					_, err := fmt.Println(string(out))
					printed = err == nil
				}
			}
			dl.Done(printed)
			return
		}
		if dec, blocked, derr := session.DrainForStopHook(instanceID, resolveStopHookActive(payload)); derr == nil && blocked {
			stopBlocked = true
			if out, mErr := json.Marshal(dec); mErr == nil {
				fmt.Println(string(out))
				// A Stop-hook block buys the parent another turn: a machine
				// wake for `msg stats`, like a typed nudge.
				session.SpoolCommsWake(instanceID, "inbox", "stop", dec.Reason, "")
			}
		}
	}
}

// stopHookDrainEnabled reports whether this Stop hook may drain the parent's
// inbox (messaging audit P2-1, review round 2 P1-B, review round 3 finding
// 3). Claude Code only reads the {decision:"block"} answer from a SYNCHRONOUS
// hook, so an async-installed entry must never drain: it would consume the
// inbox into an answer nobody reads. The rule is enforced here, at drain
// time, from two sources:
//   - the installed form of the agent-deck Stop entry in this config dir's
//     settings.json: async → no drain (the heal flips it to sync on the
//     daemon's next start, but the handler does not wait for that);
//   - the command-line marker session.StopHookSyncMarkerEnv: an explicit
//     value other than "1" (an async-installed opt-out) disables the drain.
//
// An absent marker keeps draining: every install made before the marker
// existed is synchronous too (Stop has been sync since issue #1225), and
// switching the drain off on it silently disabled the delivery leg on every
// existing machine. When the entry cannot be read the marker decides.
func stopHookDrainEnabled(configDir string) bool {
	if v := os.Getenv(session.StopHookSyncMarkerEnv); v != "" && v != "1" {
		return false
	}
	return session.StopHookInstallForm(configDir) != session.StopHookFormAsync
}

// parentIsDSP reports whether the parent process (typically the claude binary)
// was launched with --dangerously-skip-permissions. Returns true if the
// AGENTDECK_DSP_MODE env var is explicitly set, or, on Linux/WSL, if the
// parent's /proc/<ppid>/cmdline contains the DSP flag. Returns false on
// non-Linux platforms unless AGENTDECK_DSP_MODE is set, since /proc is
// unavailable; agent-deck launch paths can opt those platforms in via the
// env var when needed.
func parentIsDSP() bool {
	if os.Getenv("AGENTDECK_DSP_MODE") == "1" {
		return true
	}
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", os.Getppid()))
	if err != nil {
		return false
	}
	return strings.Contains(string(cmdline), "--dangerously-skip-permissions")
}

// piRunInfo is what a pi extension's turn_start and turn_end say about their
// writer and run: the capability bit and the run token.
type piRunInfo struct {
	Settles bool
	RunID   string
	Source  bool // the write comes from the pi extension, lifecycle writes included
}

// rawBool reads a leniently decoded field as a bool (false for anything else).
func rawBool(raw json.RawMessage) bool {
	var b bool
	return json.Unmarshal(raw, &b) == nil && b
}

// promptFrom is the sender of a tagged Claude prompt (UserPromptSubmit
// only; "" otherwise).
func writeHookStatusFull(instanceID, status, sessionID, event, cwd, platform, clientType string, scan doneScanResult, receivedAt time.Time, pi piRunInfo, promptFrom string) bool {
	if instanceID == "" || status == "" {
		return false
	}

	hooksDir := getHooksDir()
	if err := os.MkdirAll(hooksDir, 0700); err != nil {
		hookHandlerLog.Warn("hook_status_mkdir_failed",
			slog.String("dir", hooksDir),
			slog.String("instance", instanceID),
			slog.String("error", err.Error()),
		)
		return false
	}

	sessionID = strings.TrimSpace(sessionID)

	diskStatus, disposition := hookRecordOnDisk(status, event)
	statusFile := hookStatusFile{
		Status:          diskStatus,
		ExitDisposition: disposition,
		SessionID:       sessionID,
		Event:           event,
		Timestamp:       time.Now().Unix(),
		Cwd:             strings.TrimSpace(cwd),
		Platform:        platform,
		ClientType:      strings.TrimSpace(clientType),
		Settles:         pi.Settles,
		PiRunID:         pi.RunID,
		piSource:        pi.Source,

		PromptFromID: strings.TrimSpace(promptFrom),
	}
	if os.Getenv("AGENTDECK_TOOL") == "hermes" && session.HermesHookRecordsOwnSession(event, platform, sessionID) {
		statusFile.hermesOwnedSessionID = sessionID
		statusFile.hermesPlatformKnown = strings.TrimSpace(platform) != ""
	}
	if os.Getenv("AGENTDECK_TOOL") == "kimi" && isKimiHookPayload(hookPayload{ClientType: clientType}) && normalizeHookEventKey(event) == "sessionstart" {
		statusFile.kimiOwnedSessionID = sessionID
	}
	if scan.signal != nil {
		statusFile.DoneStatus = scan.signal.Status
		statusFile.DoneSummary = scan.signal.Summary
	}
	statusFile.TranscriptPath = scan.pendingTranscript
	if !receivedAt.IsZero() {
		statusFile.ReceivedAt = receivedAt.UnixNano()
	}
	return writeHookStatusFile(instanceID, statusFile, true)
}

// mergePiSettle records a pi run's identity in the status file its turn_end
// wrote. The settle is no status edge: status, event and timestamps stay as they
// were, so the v2 turn_end contract is intact, and only the identity fields are
// added. The next turn_start rebuilds the file and erases them. Without a status
// file (the settle came first) there is nothing to merge into.
func mergePiSettle(instanceID string, p hookPayload) {
	hooksDir := getHooksDir()
	if err := os.MkdirAll(hooksDir, 0700); err != nil {
		return
	}
	// The status lock is held from the read through the write: a turn_start
	// that lands in between would otherwise be overwritten by this stale copy.
	lock, err := os.OpenFile(filepath.Join(hooksDir, filepath.Base(instanceID)+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return
	}
	defer closeChecked(lock)
	if err := lockHookStatus(lock, false); err != nil {
		return
	}
	defer func() { _ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) }()

	data, err := readHookFileBounded(filepath.Join(hooksDir, filepath.Base(instanceID)+".json"))
	if err != nil {
		return
	}
	var current hookStatusFile
	if json.Unmarshal(data, &current) != nil || current.Status == "" {
		return
	}
	// Merge only into the turn_end this settle belongs to: a newer run's file
	// (a turn_start or a session_start won), another session's or another run's
	// is left alone.
	sessionID := strings.TrimSpace(p.SessionID)
	runID := strings.TrimSpace(rawString(p.RunID))
	if current.Event != "turn_end" || (current.SessionID != "" && sessionID != "" && current.SessionID != sessionID) ||
		(current.PiRunID != "" && runID != "" && current.PiRunID != runID) {
		return
	}
	current.PiSettleTurnID = strings.TrimSpace(rawString(p.TurnID))
	current.PiSettleSessionID = sessionID
	current.PiSettledAt = time.Now().UnixMilli()
	writeHookStatusFileLocked(instanceID, current, false, true)
}

// touchPiRunning renews the time of the "running" record a pi run's turn_start
// wrote, for the extension's tool_heartbeat. Without it a tool call that runs
// longer than the hook window (hookFastPathWindow) leaves the record stale, and
// the session reads as waiting while it works.
//
// It renews and nothing else: status, event, turn_seq and the run's identity stay
// as they were, and no events-log line is written. It acts only on a "running"
// record of the same run (and session, when both name one). A heartbeat that
// lands after the turn's turn_end, after another run began, or with no record at
// all finds nothing to renew, so it can never turn a finished turn back into
// running. A pi that died stops sending heartbeats, so its record still ages out.
func touchPiRunning(instanceID string, p hookPayload) {
	runID := strings.TrimSpace(rawString(p.RunID))
	if runID == "" {
		return
	}
	hooksDir := getHooksDir()
	// The status lock is held from the read through the write, as mergePiSettle
	// does: a turn_end that lands in between would be overwritten by this copy.
	lock, err := os.OpenFile(filepath.Join(hooksDir, filepath.Base(instanceID)+".lock"), os.O_RDWR, 0600)
	if err != nil {
		return // no lock file: no status was ever written
	}
	defer closeChecked(lock)
	if err := lockHookStatus(lock, false); err != nil {
		return
	}
	defer func() { _ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) }()

	filePath := filepath.Join(hooksDir, filepath.Base(instanceID)+".json")
	data, err := readHookFileBounded(filePath)
	if err != nil {
		return
	}
	var current hookStatusFile
	if json.Unmarshal(data, &current) != nil || current.Status != "running" || current.PiRunID != runID {
		return
	}
	if sessionID := strings.TrimSpace(p.SessionID); sessionID != "" && current.SessionID != "" && current.SessionID != sessionID {
		return
	}
	current.Timestamp = time.Now().Unix()
	jsonData, err := json.Marshal(current)
	if err != nil {
		return
	}
	if err := atomicHookWrite(filePath, jsonData); err != nil {
		hookHandlerLog.Warn("hook_status_write_failed",
			slog.String("path", filePath),
			slog.String("instance", instanceID),
			slog.String("error", err.Error()),
		)
	}
}

// piOrphanRunsMax bounds the list: a fifth unsettled run drops the oldest.
const piOrphanRunsMax = session.PiOrphanRunsMax

// piOrphanRun is one carried run; TurnEndNS is its turn_end's received time when
// it had one, and Settled whether its settle had merged (the daemon may not have
// polled it yet).
type piOrphanRun struct {
	RunID     string `json:"run_id"`
	TurnEndNS int64  `json:"turn_end_ns,omitempty"`
	Settled   bool   `json:"settled,omitempty"`
	AtNS      int64  `json:"at_ns,omitempty"` // when it was first carried
}

// carryOrphanedPiRuns gives a pi write the list of previous runs the old file held,
// plus the old file's run itself when this write starts a different run or a
// lifecycle (turn_start, session_start, session_shutdown), settled or not: the
// daemon cannot emit a run the file no longer names, and it may not have polled a
// settle yet. The run being written is never its own entry; the persisted pi-run
// key keeps a carried run from being emitted twice.
func carryOrphanedPiRuns(hooksDir, instanceID string, statusFile *hookStatusFile) {
	data, err := readHookFileBounded(filepath.Join(hooksDir, filepath.Base(instanceID)+".json"))
	if err != nil {
		return
	}
	var prev hookStatusFile
	if json.Unmarshal(data, &prev) != nil {
		return
	}
	list := append([]piOrphanRun(nil), prev.PiOrphanRuns...)
	for _, o := range statusFile.PiOrphanRuns { // a settle merge already holds the list it read
		dup := false
		for _, e := range list {
			dup = dup || e.RunID == o.RunID
		}
		if !dup {
			list = append(list, o)
		}
	}
	switch statusFile.Event {
	case "turn_start", "session_start", "session_shutdown":
	default:
		prev.Settles = false // only these writes can overwrite a run
	}
	if prev.Settles && prev.PiRunID != "" && prev.PiRunID != statusFile.PiRunID {
		entry := piOrphanRun{RunID: prev.PiRunID, Settled: prev.PiSettleTurnID != "" || prev.PiSettledAt != 0}
		if prev.Event == "turn_end" {
			entry.TurnEndNS = prev.ReceivedAt
		}
		list = append(list, entry)
	}
	now := time.Now()
	kept := list[:0]
	for _, e := range list {
		if e.AtNS == 0 {
			e.AtNS = now.UnixNano()
		}
		ref := e.AtNS
		if e.TurnEndNS > 0 {
			ref = e.TurnEndNS
		}
		// Older than the consumed-key retention: its key may be pruned, so it
		// would re-emit; drop it.
		if e.RunID != statusFile.PiRunID && now.Sub(time.Unix(0, ref)) <= session.ConsumedTurnsRetention {
			kept = append(kept, e)
		}
	}
	if len(kept) > piOrphanRunsMax {
		kept = kept[len(kept)-piOrphanRunsMax:]
	}
	statusFile.PiOrphanRuns = kept
}

func writeHookStatusFile(instanceID string, statusFile hookStatusFile, mutateAnchor bool) bool {
	return writeHookStatusFileLocked(instanceID, statusFile, mutateAnchor, false)
}

// writeHookStatusFileLocked is writeHookStatusFile for a caller that already
// holds the instance's status lock (held true).
func writeHookStatusFileLocked(instanceID string, statusFile hookStatusFile, mutateAnchor, held bool) bool {
	hooksDir := getHooksDir()
	generation := strings.TrimSpace(os.Getenv("AGENTDECK_HOOK_GENERATION"))
	if token := strings.TrimSpace(os.Getenv(session.LaunchTokenEnv)); session.ValidLaunchToken(token) {
		statusFile.LaunchToken = token
	}
	// Every write takes the status lock: turn_seq is read from the previous
	// file and written back, so an unlocked write could lose an increment.
	if !held {
		lockPath := filepath.Join(hooksDir, filepath.Base(instanceID)+".lock")
		lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			// The status file cannot be written either: say so, as the
			// write below would have.
			hookHandlerLog.Warn("hook_status_write_failed",
				slog.String("path", lockPath),
				slog.String("instance", instanceID),
				slog.String("error", err.Error()),
			)
			return false
		}
		defer closeChecked(lock)
		if err := lockHookStatus(lock, statusFile.Event == "PreToolUse"); err != nil {
			return false
		}
		defer func() { _ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) }()
	}
	if statusFile.piSource || (statusFile.Settles && statusFile.PiRunID != "") {
		carryOrphanedPiRuns(hooksDir, instanceID, &statusFile)
	}
	// Compare under the same lock as publication, including when no launch
	// generation is present. A delayed tool must not erase a newer lifecycle
	// event. Other harnesses retain their existing publication semantics.
	var previous hookStatusFile
	if data, err := readHookFileBounded(filepath.Join(hooksDir, filepath.Base(instanceID)+".json")); err != nil || json.Unmarshal(data, &previous) != nil {
		previous = hookStatusFile{}
	}
	if statusFile.Event == "PreToolUse" && statusFile.ReceivedAt != 0 && previous.ReceivedAt >= statusFile.ReceivedAt {
		return false
	}
	// A SessionEnd ("dead") carries it too: a restart's kill ends the old
	// Claude, so the usual sequence is Stop, SessionEnd, SessionStart.
	if session.IsRestartHook(statusFile.Event) || statusFile.Status == "dead" {
		statusFile.PriorWaitingNS = session.RestartPriorWaitingNS(session.HookRecordStatus(previous.Status, previous.ExitDisposition), previous.Event, previous.Timestamp, previous.ReceivedAt, previous.PriorWaitingNS)
	}
	// The count also lives in <id>.turnseq, which outlives the status file:
	// the TUI removes <id>.json on every attach-return (ClearHookStatus), and
	// a count that restarted there would read as "no turn" to a token taken
	// at the same number.
	turnSeqPath := filepath.Join(hooksDir, filepath.Base(instanceID)+session.HookTurnSeqSuffix)
	sidecarSeq := readHookTurnSeqFile(turnSeqPath)
	statusFile.TurnSeq = max(previous.TurnSeq, sidecarSeq)
	if isTurnSeqEvent(statusFile.Event) {
		statusFile.TurnSeq++
	}
	if normalizeHookEventKey(statusFile.Event) == "userpromptsubmit" {
		statusFile.PromptTurnSeq = 0
		if statusFile.PromptFromID != "" {
			statusFile.PromptTurnSeq = statusFile.TurnSeq
		}
	} else {
		statusFile.PromptFromID, statusFile.PromptTurnSeq = previous.PromptFromID, previous.PromptTurnSeq
	}
	var hermesCwdRoots []string
	if generation != "" {
		controlPath := filepath.Join(hooksDir, filepath.Base(instanceID)+".generation.json")
		var control hookGenerationControl
		data, err := readHookFileBounded(controlPath)
		if err != nil || json.Unmarshal(data, &control) != nil || control.Generation != generation {
			return false
		}
		hermesCwdRoots = control.CwdRoots
		eventKey := normalizeHookEventKey(statusFile.Event)
		kimiEvent := statusFile.ClientType == "kimi_code_cli"
		if mutateAnchor && statusFile.kimiOwnedSessionID != "" {
			if err := session.WriteKimiOwnedSessionID(instanceID, statusFile.kimiOwnedSessionID, statusFile.Cwd, hermesCwdRoots); err != nil {
				hookHandlerLog.Warn("kimi_owned_session_write_failed",
					slog.String("instance", instanceID),
					slog.String("error", err.Error()),
				)
			}
		}
		// StartWithMessage stays running until the agent-level completion edge.
		if eventKey == "onsessionstart" && control.InitialMessagePending {
			return false
		}
		if kimiEvent && eventKey == "sessionstart" && control.InitialMessagePending {
			statusFile.Status = "running"
		}
		control.NextSequence++
		statusFile.HookGeneration, statusFile.Sequence = generation, control.NextSequence
		if eventKey == "postllmcall" || eventKey == "onsessionend" ||
			(kimiEvent && (eventKey == "stop" || eventKey == "interrupt" || eventKey == "stopfailure" || eventKey == "sessionend")) {
			control.InitialMessagePending = false
		}
		statusFile.InitialMessagePending = control.InitialMessagePending
		b, err := json.Marshal(control)
		if err != nil || atomicHookWrite(controlPath, b) != nil {
			return false
		}
	}

	// The sidecar first, once the write is accepted: ahead of the status
	// file is harmless (readers take the larger), behind it would let an
	// attach-return take the count back. A count only the status file had
	// (a step-1 file) is copied over on the next write of any event.
	// A SessionStart records a count of zero too, so that a reader can tell
	// "no turn yet" from a count that nobody keeps.
	recordZero := false
	if statusFile.TurnSeq == 0 && normalizeHookEventKey(statusFile.Event) == "sessionstart" {
		_, err := os.Lstat(turnSeqPath)
		recordZero = errors.Is(err, os.ErrNotExist)
	}
	if statusFile.TurnSeq > sidecarSeq || recordZero {
		if err := atomicHookWrite(turnSeqPath, []byte(strconv.FormatUint(statusFile.TurnSeq, 10))); err != nil {
			hookHandlerLog.Warn("hook_turn_seq_write_failed",
				slog.String("path", turnSeqPath),
				slog.String("instance", instanceID),
				slog.String("error", err.Error()),
			)
		}
	}

	jsonData, err := json.Marshal(statusFile)
	if err != nil {
		hookHandlerLog.Warn("hook_status_marshal_failed",
			slog.String("instance", instanceID),
			slog.String("error", err.Error()),
		)
		return false
	}

	filePath := filepath.Join(hooksDir, filepath.Base(instanceID)+".json")
	if err := atomicHookWrite(filePath, jsonData); err != nil {
		hookHandlerLog.Warn("hook_status_write_failed",
			slog.String("path", filePath),
			slog.String("instance", instanceID),
			slog.String("error", err.Error()),
		)
		return false
	}
	// Keep anchor mutation in the same generation-locked critical section as
	// acceptance and status publication. Restart cannot rotate generations in
	// between these operations.
	if mutateAnchor && statusFile.SessionID != "" {
		session.WriteHookSessionAnchor(instanceID, statusFile.SessionID)
	}
	if mutateAnchor && isTerminalHookEvent(statusFile.Event) {
		session.ClearHookSessionAnchor(instanceID)
	}
	// Same critical section: a Hermes process from an earlier launch was
	// rejected by the generation check above, so it cannot rebind the entry
	// to its conversation after a restart (#2582).
	if mutateAnchor && statusFile.hermesOwnedSessionID != "" {
		if err := session.WriteHermesOwnedSessionID(instanceID, statusFile.hermesOwnedSessionID, statusFile.Cwd, statusFile.hermesPlatformKnown, hermesCwdRoots); err != nil {
			hookHandlerLog.Warn("hermes_owned_session_write_failed",
				slog.String("instance", instanceID),
				slog.String("error", err.Error()),
			)
		}
	}
	appendHookEvent(instanceID, statusFile)
	return true
}

// readHookTurnSeqFile is the count in <id>.turnseq, 0 when it is missing or
// unreadable.
func readHookTurnSeqFile(path string) uint64 {
	data, err := readHookFileBounded(path)
	if err != nil {
		return 0
	}
	n, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// isTurnSeqEvent reports whether event is a turn edge that bumps turn_seq:
// a submitted prompt or a Stop.
func isTurnSeqEvent(event string) bool {
	switch normalizeHookEventKey(event) {
	case "userpromptsubmit", "stop":
		return true
	}
	return false
}

const preToolLockBudget = 100 * time.Millisecond
const preToolLockRetry = 2 * time.Millisecond

// A tool must never queue indefinitely behind a stalled lifecycle writer.
// Contention beyond the budget leaves the last status intact and fails open.
func lockHookStatus(lock *os.File, bounded bool) error {
	if !bounded && !hookDeadline.IsZero() {
		return lockHookStatusByDeadline(lock)
	}
	if !bounded {
		return syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
	}
	deadline := time.Now().Add(preToolLockBudget)
	for {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil || !errors.Is(err, syscall.EWOULDBLOCK) || !time.Now().Before(deadline) {
			return err
		}
		time.Sleep(preToolLockRetry)
	}
}

// hookDeadlineEnv is set by the pi extension to the milliseconds this handler
// may live. Its own timer in pi cannot be relied on: it dies with pi, and the
// detached handler would then outlive it. The variable is absent on the Claude
// path, which is unchanged.
const hookDeadlineEnv = "AGENTDECK_HOOK_DEADLINE_MS"

// hookDeadline is the moment a self-bounded handler gives up; zero otherwise.
var hookDeadline time.Time

// startHookDeadline arms a watchdog that ends the process, non-zero, at the
// deadline named by hookDeadlineEnv. It does nothing when the variable is unset
// or not a positive number.
func startHookDeadline() {
	ms, err := strconv.Atoi(strings.TrimSpace(os.Getenv(hookDeadlineEnv)))
	if err != nil || ms <= 0 {
		return
	}
	hookDeadline = time.Now().Add(time.Duration(ms) * time.Millisecond)
	time.AfterFunc(time.Until(hookDeadline), func() { os.Exit(1) })
}

// lockHookStatusByDeadline takes the status lock without blocking in the
// kernel: it retries until the handler's deadline, then ends the process.
func lockHookStatusByDeadline(lock *os.File) error {
	for {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil || !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		if !time.Now().Before(hookDeadline) {
			os.Exit(1)
		}
		time.Sleep(preToolLockRetry)
	}
}

func readHookFileBounded(path string) ([]byte, error) {
	f, _, err := session.OpenHookFileNoFollow(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 64<<10))
}

func atomicHookWrite(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(data)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func isTerminalHookEvent(event string) bool {
	norm := strings.ToLower(strings.TrimSpace(event))
	if norm == "" {
		return false
	}
	norm = strings.NewReplacer(".", "", "-", "", "_", "", "/", "", " ", "").Replace(norm)
	// Explicit terminal event allowlist. Keep this narrow to avoid clearing
	// sidecar on ordinary non-terminal "Stop"/turn-complete style events.
	switch norm {
	case "sessionend", "sessionended", "sessionclose", "sessionclosed", "sessiondone", "sessionexit", "sessionexited",
		"onsessionfinalize", // Hermes final process/session event
		"threadend", "threadended", "threadterminate", "threadterminated", "threadclose", "threadclosed",
		"threaddone", "threadexit", "threadexited":
		return true
	default:
		return false
	}
}

// projectDirMissing reports whether cwd is a non-empty path that no longer
// exists on disk. An empty cwd (older Claude Code, or hook events that omit
// one) returns false — we can't tell, so behavior stays unchanged. Stat errors
// other than "not exist" (e.g. permission) also return false: only a confirmed
// missing directory triggers the degrade path.
func projectDirMissing(cwd string) bool {
	if cwd == "" {
		return false
	}
	_, err := os.Stat(cwd)
	return errors.Is(err, os.ErrNotExist)
}

// warnProjectDirMissingOnce logs a single WARN for a missing project dir and
// records a marker so subsequent hook invocations for the same instance+path
// stay silent. Because each hook runs as a fresh process, the "once" guard is
// an on-disk marker (next to the hook status files) whose contents are the
// missing path: if the session is later repointed to a different (also-missing)
// path, the mismatch lets it warn again instead of being silenced by a stale
// marker.
func warnProjectDirMissingOnce(instanceID, cwd string) {
	hooksDir := getHooksDir()
	markerPath := filepath.Join(hooksDir, filepath.Base(instanceID)+".projectdir-missing")

	if existing, err := os.ReadFile(markerPath); err == nil && strings.TrimSpace(string(existing)) == cwd {
		return // already warned for this exact missing path
	}

	hookHandlerLog.Warn("hook_projectdir_missing",
		slog.String("instance", instanceID),
		slog.String("project_dir", cwd),
		slog.String("suggestion", "run `agent-deck session move <id|title> <new-path>` to repoint the session at its moved worktree"),
	)

	if err := os.MkdirAll(hooksDir, 0o700); err == nil {
		_ = os.WriteFile(markerPath, []byte(cwd), 0o600)
	}
}

// getHooksDir returns the path to the hooks status directory.
func getHooksDir() string {
	return session.GetHooksDir()
}

// cleanStaleHookFiles prunes orphan artifacts using all profile registries.
func cleanStaleHookFiles() {
	if err := session.PruneHookArtifacts(); err != nil {
		hookHandlerLog.Warn("hook_prune_failed", slog.String("error", err.Error()))
	}
}

// handleHooks handles the "hooks" CLI subcommand for manual hook management.
func handleHooks(args []string) {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "Usage: agent-deck hooks <install|uninstall|status>")
		exitCLI(1)
	}

	// A help request anywhere in the argument list must print usage and exit
	// without side effects: an install triggered by `hooks install --help`
	// would write to another tool's settings file from a command whose
	// documented purpose in that invocation was to describe itself (#1993).
	if hooksHelpRequested(args) {
		printClaudeHooksUsage(os.Stdout)
		return
	}

	switch args[0] {
	case "help":
		printClaudeHooksUsage(os.Stdout)
	case "install-agy", "uninstall-agy":
		if len(args) != 1 {
			printClaudeHooksUsage(os.Stderr)
			exitCLI(1)
			return
		}
		if err := configureAgyHooks(args[0] == "install-agy"); err != nil {
			fmt.Fprintf(os.Stderr, "Antigravity hooks: %v\n", err)
			exitCLI(1)
			return
		}
		fmt.Println("Antigravity hook configuration is up to date.")
	case "install":
		handleHooksInstall()
	case "uninstall":
		handleHooksUninstall()
	case "status":
		runHooksStatus(hooksStatusWantsJSON(args[1:]))
	default:
		fmt.Fprintf(os.Stderr, "Unknown hooks subcommand: %s\n", args[0])
		printClaudeHooksUsage(os.Stderr)
		exitCLI(1)
	}
}

func printClaudeHooksUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: agent-deck hooks <help|install|uninstall|status>")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Manage agent-deck hook integration for Claude Code.")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Commands:")
	fmt.Fprintln(w, "  help         Show this help")
	fmt.Fprintln(w, "  install      Install or upgrade agent-deck Claude Code hooks")
	fmt.Fprintln(w, "  uninstall    Remove agent-deck Claude Code hooks")
	fmt.Fprintln(w, "  status       Show current hook install status (--json for machine output)")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Antigravity: agent-deck hooks <install-agy|uninstall-agy>")
}

func handleHooksInstall() {
	configDir := getClaudeConfigDirForHooks()
	session.EnsureClaudeKeepsHistory(configDir) // no-op unless [claude] keep_history = true
	installed, err := session.InjectClaudeHooks(configDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error installing hooks: %v\n", err)
		exitCLI(1)
	}
	if installed {
		fmt.Println("Claude Code hooks installed successfully.")
		fmt.Printf("Config: %s/settings.json\n", configDir)
	} else {
		fmt.Println("Claude Code hooks are already installed.")
	}
	// Messaging audit P1-1: the hook is pinned to this binary's absolute
	// path, so say which one — a stale PATH entry can no longer hijack it.
	// A build outside the install dirs cannot be pinned and says so.
	report := session.ClaudeHooksStatus(configDir, Version)
	if report.Unpinnable != "" {
		fmt.Printf("This binary: %s\n", report.Unpinnable)
	}
	for _, b := range report.Binaries {
		fmt.Printf("Hook command: %s\n", b.Command)
	}
	installUsageFeeds(os.Stdout)
}

// installUsageFeeds wires the "accounts" usage feed for every configured
// Claude account slot (session.InstallUsageFeeds) and prints the resulting
// statusLine command per slot, so the operator sees exactly what now runs.
func installUsageFeeds(w io.Writer) {
	config, err := session.LoadUserConfig()
	if err != nil || config == nil {
		fmt.Fprintf(w, "Usage feed: skipped (config: %v)\n", err)
		return
	}
	results := session.InstallUsageFeeds(config)
	if len(results) == 0 {
		fmt.Fprintln(w, "Usage feed: no Claude account slots configured ([profiles.<name>.claude] config_dir)")
		return
	}
	fmt.Fprintln(w, "Usage feed:")
	width := usageFeedSlotWidth(results)
	for _, r := range results {
		switch {
		case r.Err != nil:
			fmt.Fprintf(w, "  %-*s  error: %v\n", width, r.Slot, r.Err)
		case r.Feed.Blocked != "":
			fmt.Fprintf(w, "  %-*s  skipped: %s\n", width, r.Slot, r.Feed.Blocked)
		case r.Changed:
			fmt.Fprintf(w, "  %-*s  wired: %s\n", width, r.Slot, r.Feed.Command)
		default:
			fmt.Fprintf(w, "  %-*s  already wired: %s\n", width, r.Slot, r.Feed.Command)
		}
		printUsageFeedWarnings(w, width, r.Feed.Warnings)
	}
}

// printUsageFeedWarnings prints a slot's statusLine warnings (a nested
// wrapper, an unusually large settings.json; #3011) under its row.
func printUsageFeedWarnings(w io.Writer, width int, warnings []string) {
	for _, warning := range warnings {
		fmt.Fprintf(w, "  %-*s  warning: %s\n", width, "", warning)
	}
}

func usageFeedSlotWidth(results []session.UsageFeedResult) int {
	width := 0
	for _, r := range results {
		width = max(width, len(r.Slot))
	}
	return width
}

// usageCacheAge is what hooks status knows about a slot's quota file.
type usageCacheAge struct {
	Exists bool
	Age    time.Duration
}

// usageCacheAges stats every slot's claude quota file.
func usageCacheAges(feeds []session.UsageFeed, now time.Time) map[string]usageCacheAge {
	ages := make(map[string]usageCacheAge, len(feeds))
	for _, f := range feeds {
		store, err := quota.NewStore(f.Slot)
		if err != nil {
			continue
		}
		if fi, err := os.Stat(filepath.Join(store.Dir(), quota.ProviderClaude+".json")); err == nil {
			ages[f.Slot] = usageCacheAge{Exists: true, Age: now.Sub(fi.ModTime())}
		}
	}
	return ages
}

// printUsageFeedStatus renders the per-slot usage feed section of `hooks
// status`: whether the slot's statusLine runs the ingester (and what it
// wraps), and how old the slot's cached quota file is.
func printUsageFeedStatus(w io.Writer, feeds []session.UsageFeed, ages map[string]usageCacheAge, now time.Time) {
	if len(feeds) == 0 {
		fmt.Fprintln(w, "Usage feed: no Claude account slots configured ([profiles.<name>.claude] config_dir)")
		return
	}
	fmt.Fprintln(w, "Usage feed:")
	width := 0
	for _, f := range feeds {
		width = max(width, len(f.Slot))
	}
	unwired := 0
	for _, f := range feeds {
		var wiring string
		switch {
		case f.Blocked != "":
			// Not wired and hooks install would not change that.
			wiring = "cannot wire (" + f.Blocked + ")"
		case f.Wired && f.Inner != "":
			wiring = "wired (wraps " + f.Inner + ")"
		case f.Wired:
			wiring = "wired"
		case f.Command != "":
			wiring = "not wired (statusLine: " + f.Command + ")"
			unwired++
		default:
			wiring = "not wired (no statusLine)"
			unwired++
		}
		cache := "no cache"
		if age, ok := ages[f.Slot]; ok && age.Exists {
			cache = "cache " + shortDuration(age.Age) + " old"
		}
		fmt.Fprintf(w, "  %-*s  %s · %s\n", width, f.Slot, wiring, cache)
		printUsageFeedWarnings(w, width, f.Warnings)
	}
	if unwired > 0 {
		fmt.Fprintln(w, "Run 'agent-deck hooks install' to wire the usage feed (the accounts field reads it).")
	}
}

func handleHooksUninstall() {
	configDir := getClaudeConfigDirForHooks()
	removed, err := session.RemoveClaudeHooks(configDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error removing hooks: %v\n", err)
		exitCLI(1)
	}
	if removed {
		fmt.Println("Claude Code hooks removed successfully.")
	} else {
		fmt.Println("No agent-deck hooks found to remove.")
	}
	if config, err := session.LoadUserConfig(); err == nil && config != nil {
		for _, r := range session.RemoveUsageFeeds(config) {
			switch {
			case r.Err != nil:
				fmt.Printf("Usage feed %s: error: %v\n", r.Slot, r.Err)
			case r.Changed:
				fmt.Printf("Usage feed %s: statusLine restored.\n", r.Slot)
			}
		}
	}
}

func runHooksStatus(asJSON bool) {
	// Clean up stale hook files while checking status
	cleanStaleHookFiles()

	configDir := getClaudeConfigDirForHooks()
	// Review round 3 (finding 2): status is read-only. It never touches
	// settings.json; the self-heal runs at daemon start and on an explicit
	// `hooks install`, and only from a binary in a known install directory.
	report := session.ClaudeHooksStatus(configDir, Version)
	if asJSON {
		st := hooksStatusJSON{Kind: "claude", State: "not-installed", Config: filepath.Join(configDir, "settings.json"), Version: report.Version, Details: report.Problems()}
		switch {
		case report.Installed && len(st.Details) == 0:
			st.State = "installed"
		case report.Present:
			st.State = "needs-reinstall"
		}
		printHooksStatusJSON(st)
		return
	}
	printClaudeHooksStatus(os.Stdout, report)
	if config, err := session.LoadUserConfig(); err == nil && config != nil {
		feeds := session.UsageFeedStatuses(config)
		now := time.Now()
		printUsageFeedStatus(os.Stdout, feeds, usageCacheAges(feeds, now), now)
	}

	// Show hook status files
	hooksDir := getHooksDir()
	entries, err := os.ReadDir(hooksDir)
	if err != nil {
		return
	}

	activeCount := 0
	cutoff := time.Now().Add(-5 * time.Second)
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if info.ModTime().After(cutoff) {
			activeCount++
		}
	}

	fmt.Printf("Active hook files: %d (in %s)\n", activeCount, hooksDir)
	fmt.Printf("Total hook files: %d\n", len(entries))
}

// printClaudeHooksStatus renders the install state plus, per messaging audit
// P1-1, what each installed hook command actually resolves to. A bare command
// that PATH resolves to a different file than this binary is a shadow; a hook
// binary reporting a different version is a mismatch. Either means the hook
// half of the delivery spine (Stop-hook drain, sentinel scan, events history)
// runs code the daemon does not, and the fix is one `hooks install`.
func printClaudeHooksStatus(w io.Writer, report session.ClaudeHooksStatusReport) {
	problems := report.Problems()
	switch {
	case report.Installed && len(problems) == 0:
		fmt.Fprintln(w, "Status: INSTALLED")
	case report.Present:
		fmt.Fprintln(w, "Status: INSTALLED (needs reinstall)")
	default:
		fmt.Fprintln(w, "Status: NOT INSTALLED")
	}
	fmt.Fprintf(w, "Config: %s/settings.json\n", report.ConfigDir)
	if report.Executable != "" {
		fmt.Fprintf(w, "This binary: %s (v%s)\n", report.Executable, report.Version)
	}
	if report.Unpinnable != "" {
		fmt.Fprintf(w, "This binary: %s (v%s)\n", report.Unpinnable, report.Version)
	}
	for _, b := range report.Binaries {
		resolved := b.ResolvedPath
		if b.Version != "" {
			resolved += ", v" + b.Version
		}
		line := "Hook command: " + b.Command
		switch {
		case b.ResolveError != "":
			line += " (unresolvable)"
		case b.Bare:
			line += " (bare; PATH resolves to " + resolved + ")"
		default:
			line += " (" + resolved + ")"
		}
		fmt.Fprintln(w, line)
	}
	for _, p := range problems {
		fmt.Fprintln(w, "WARNING: "+p)
	}
	needsRepair := !report.Installed || len(problems) > 0
	if !needsRepair {
		return
	}
	if report.Unpinnable != "" {
		fmt.Fprintln(w, "Run 'agent-deck hooks install' from an installed agent-deck (or start its notify daemon) to repair the hooks.")
	} else {
		fmt.Fprintln(w, "Run 'agent-deck hooks install' to pin the hooks to this binary (the notify daemon heals this on its next start).")
	}
}

// costEventFile is the JSON written to ~/.agent-deck/cost-events/{instance}_{ts}.json
type costEventFile struct {
	InstanceID       string `json:"instance_id"`
	Model            string `json:"model"`
	InputTokens      int64  `json:"input_tokens"`
	OutputTokens     int64  `json:"output_tokens"`
	CacheReadTokens  int64  `json:"cache_read_tokens"`
	CacheWriteTokens int64  `json:"cache_write_tokens"`
	Timestamp        int64  `json:"ts"`
	// MessageUUID is the transcript record the usage came from, so the cost
	// event gets the same id the recall importer gives that record.
	MessageUUID string `json:"message_uuid,omitempty"`
	// MessageID is the API message id; the cost event is keyed on it.
	MessageID string `json:"message_id,omitempty"`
	// Account is the config dir slot the transcript lives under and
	// ProjectPath the record's cwd, so the row groups by account and project.
	Account     string `json:"account,omitempty"`
	ProjectPath string `json:"project_path,omitempty"`
}

// stopHookPayload extracts transcript_path from the Stop hook payload.
type stopHookPayload struct {
	HookEventName  string `json:"hook_event_name"`
	TranscriptPath string `json:"transcript_path"`
}

// transcriptMessage is one transcript record as the cost path reads it.
type transcriptMessage struct {
	UUID        string `json:"uuid"`
	Type        string `json:"type"`
	IsSidechain bool   `json:"isSidechain"`
	CWD         string `json:"cwd"`
	Message     struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage struct {
			InputTokens              int64 `json:"input_tokens"`
			OutputTokens             int64 `json:"output_tokens"`
			CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
			CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

// writeCostEvent reads usage from the Claude transcript file on Stop events.
func writeCostEvent(instanceID string, rawPayload []byte) {
	if !session.GetCostTrackingEnabled("") {
		return
	}
	logCostDebug("writeCostEvent called for instance=%s", instanceID)

	var stop stopHookPayload
	if err := json.Unmarshal(rawPayload, &stop); err != nil {
		logCostDebug("payload parse error: %v", err)
		return
	}
	if !isStopHookEvent(stop.HookEventName) {
		logCostDebug("not a Stop event, skipping")
		return
	}
	if stop.TranscriptPath == "" {
		logCostDebug("no transcript_path in Stop payload")
		return
	}

	// Validate transcript path through the shared fail-closed, boundary-aware
	// containment guard (same check the done-sentinel reader uses) so a crafted
	// payload can't coax this reader into opening an arbitrary file. Claude
	// stores transcripts under ~/.claude/projects/{hash}/{session}.jsonl.
	cleanPath, ok := session.ValidateTranscriptPath(stop.TranscriptPath)
	if !ok {
		logCostDebug("rejected transcript_path outside ~/.claude or traversal: %s", stop.TranscriptPath)
		return
	}
	logCostDebug("transcript_path: %s", cleanPath)

	msg, ok := lastAssistantUsage(cleanPath)
	if !ok {
		logCostDebug("no main-chain assistant record in the transcript tail")
		return
	}

	usage := msg.Message.Usage
	if usage.InputTokens == 0 && usage.OutputTokens == 0 {
		logCostDebug("no token usage in transcript")
		return
	}

	logCostDebug("found usage: model=%s in=%d out=%d cache_read=%d cache_write=%d",
		msg.Message.Model, usage.InputTokens, usage.OutputTokens,
		usage.CacheReadInputTokens, usage.CacheCreationInputTokens)

	costDir := getCostEventsDir()
	if err := os.MkdirAll(costDir, 0700); err != nil {
		hookHandlerLog.Warn("cost_event_mkdir_failed",
			slog.String("dir", costDir),
			slog.String("instance", instanceID),
			slog.String("error", err.Error()),
		)
		return
	}

	ts := time.Now().UnixNano()
	cf := costEventFile{
		InstanceID:       instanceID,
		Model:            msg.Message.Model,
		InputTokens:      usage.InputTokens,
		OutputTokens:     usage.OutputTokens,
		CacheReadTokens:  usage.CacheReadInputTokens,
		CacheWriteTokens: usage.CacheCreationInputTokens,
		Timestamp:        ts,
		MessageUUID:      msg.UUID,
		MessageID:        msg.Message.ID,
		Account:          costs.AccountForTranscriptIn(resolvedTranscriptPath(cleanPath), claudeAccountSlots()),
		ProjectPath:      msg.CWD,
	}

	jsonData, err := json.Marshal(cf)
	if err != nil {
		hookHandlerLog.Warn("cost_event_marshal_failed",
			slog.String("instance", instanceID),
			slog.String("error", err.Error()),
		)
		return
	}

	filename := fmt.Sprintf("%s_%d.json", instanceID, ts)
	tmpPath := filepath.Join(costDir, filename+".tmp")
	finalPath := filepath.Join(costDir, filename)

	if err := os.WriteFile(tmpPath, jsonData, 0600); err != nil {
		hookHandlerLog.Warn("cost_event_write_failed",
			slog.String("path", tmpPath),
			slog.String("instance", instanceID),
			slog.String("error", err.Error()),
		)
		logCostDebug("write failed: %v", err)
		return
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		hookHandlerLog.Warn("cost_event_rename_failed",
			slog.String("from", tmpPath),
			slog.String("to", finalPath),
			slog.String("instance", instanceID),
			slog.String("error", err.Error()),
		)
		logCostDebug("rename failed: %v", err)
		_ = os.Remove(tmpPath)
		return
	}
	logCostDebug("wrote cost event: %s model=%s in=%d out=%d", finalPath, cf.Model, cf.InputTokens, cf.OutputTokens)
}

// doneScanResult carries the Stop-edge sentinel-scan outcome into the hook
// status file. At most one field is set: signal when a sentinel was parsed
// from the flushed assistant turn; pendingTranscript (the validated
// transcript path) when the tail was unflushed at hook time — issue #1186
// flush race — so the daemon can finish the scan on its poll loop. The zero
// value is an ordinary Stop with nothing extra to persist.
type doneScanResult struct {
	signal            *session.DoneSignal
	pendingTranscript string
}

// detectDoneSentinel parses transcript_path out of a Stop hook payload and
// scans the transcript tail for a worker-printed completion sentinel
// (issue #1186). Path-traversal / ~/.claude containment guards mirror the
// cost path so a crafted payload can't read arbitrary files. The scan itself
// lives in internal/session, shared with the transition daemon's flush-race
// rescan.
func detectDoneSentinel(rawPayload []byte) doneScanResult {
	var stop stopHookPayload
	if err := json.Unmarshal(rawPayload, &stop); err != nil {
		return doneScanResult{}
	}
	cleanPath, ok := session.ValidateTranscriptPath(stop.TranscriptPath)
	if !ok {
		return doneScanResult{}
	}
	sig, found, pending := session.ScanTranscriptTailForDone(cleanPath)
	switch {
	case pending:
		return doneScanResult{pendingTranscript: cleanPath}
	case found:
		return doneScanResult{signal: &sig}
	default:
		return doneScanResult{}
	}
}

// lastAssistantUsage returns the just-finished turn's main-chain assistant
// record from the transcript tail. Claude Code appends system, attachment
// and sidechain records after the assistant turn, so the literal last line
// is often not the one carrying usage; reading only it silently dropped
// the cost event for every such turn. The walk mirrors
// session.ScanTranscriptTailForDone: back over a bounded tail, skipping
// sidechain traffic, stopping at the first assistant or user record.
func lastAssistantUsage(path string) (transcriptMessage, bool) {
	lines, err := session.TranscriptTailLines(path, costScanTailLines)
	if err != nil {
		logCostDebug("read transcript failed: %v", err)
		return transcriptMessage{}, false
	}
	for i := len(lines) - 1; i >= 0; i-- {
		var msg transcriptMessage
		if json.Unmarshal([]byte(lines[i]), &msg) != nil || msg.IsSidechain {
			continue
		}
		switch msg.Type {
		case "assistant":
			return msg, true
		case "user":
			return transcriptMessage{}, false // the reply has not flushed yet
		}
	}
	return transcriptMessage{}, false
}

// costScanTailLines bounds the backward walk for the usage record; the
// same margin the done-sentinel scan uses.
const costScanTailLines = 25

// logCostDebug writes debug messages to the XDG cache cost-debug.log.
// Only active when AGENTDECK_DEBUG is set.
func logCostDebug(format string, args ...any) {
	if os.Getenv("AGENTDECK_DEBUG") == "" {
		return
	}
	logPath, err := effectiveCachePath("cost-debug.log")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return
	}
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return
	}
	defer func() {
		if err := f.Close(); err != nil {
			hookHandlerLog.Debug("cost_debug_log_close_failed", slog.String("error", err.Error()))
		}
	}()
	msg := fmt.Sprintf(format, args...)
	fmt.Fprintf(f, "%s %s\n", time.Now().Format("15:04:05.000"), msg)
}

// resolvedTranscriptPath follows links (a worker home's projects/ links to
// the owning config dir) so the account is named after the real config dir.
func resolvedTranscriptPath(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	return path
}

// getCostEventsDir returns the path to the cost events directory.
func getCostEventsDir() string {
	path, err := agentpaths.EffectiveDataPath("cost-events", "cost-events")
	if err != nil {
		return filepath.Join(os.TempDir(), "agent-deck", "cost-events")
	}
	return path
}

// getClaudeConfigDirForHooks returns the Claude config directory for hook operations.
// Respects CLAUDE_CONFIG_DIR env var and agent-deck config resolution.
func getClaudeConfigDirForHooks() string {
	return session.GetClaudeConfigDir()
}

// childOfHealthySession reports whether an unknown hook is a child of the
// instance's live, proven own Claude (claudeHookProcess.childOfLiveOwner).
func childOfHealthySession(instanceID string, proc claudeHookProcess) bool {
	pid, alive := session.ProvenOwnerAlive(instanceID)
	return alive && proc.childOfLiveOwner(pid)
}

// settleInboxDeferral runs after an owner prompt or Stop hook's drains
// (issue #3617, round 5). A deferral is lifted only when nothing is left to
// deliver; while records remain (a drain takes only what fits its budget,
// and an async Stop drains nothing), the marker stays, with the reason
// owner_draining, so the TTL sweep still keeps them and status says the
// session's own Claude is delivering them.
func settleInboxDeferral(instanceID string) {
	if !session.InboxDeferred(instanceID) {
		return
	}
	if !session.InboxHasPending(instanceID) {
		session.ClearInboxDeferred(instanceID)
		return
	}
	if err := session.RecordInboxDeferred(instanceID, session.InboxDeferredOwnerDraining); err != nil {
		hookHandlerLog.Warn("inbox_deferred_write_failed", slog.String("error", err.Error()))
	}
}
