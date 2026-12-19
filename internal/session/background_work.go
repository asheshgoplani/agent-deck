package session

import (
	"encoding/json"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Background work (issue #2473): a running workflow means a running session.
//
// A Claude session can end its foreground turn — empty prompt, Stop hook
// written as "waiting" — while work it started keeps running: a Workflow,
// background agents and run_in_background shells. Until that finite work
// reports back the session is RUNNING with substate background-work. Armed
// Monitors and proven sleep-only until loops are watching, not running. Two
// sources prove the work is in flight:
//
//   - the pane (tmux.ParseClaudeBackgroundWork): the workflow progress row
//     under the footer ("◯ name ▰▰▱ 3/5 · 18m32s"), "Waiting for N background
//     agents / dynamic workflows to finish" as the turn's last line, and the
//     live "· 2 shells, 1 monitor ·" counter on the footer (its shells only
//     with the transcript, see the shell rule below);
//   - the transcript (scanTranscriptBackground): a Workflow / background
//     Agent / background Bash / Monitor launch whose terminal
//     <task-notification> has not arrived, and the pending counts Claude Code
//     stamps on its turn_duration records (pendingWorkflowCount,
//     pendingBackgroundAgentCount).
//
// Merge rule (mergeBackgroundWork): pane OR transcript finite work => running +
// background-work; neither => today's logic. The transcript is what keeps a
// redraw, a resize or a capture that misses the footer from flipping the light,
// so transcript-only evidence holds for backgroundTranscriptHold after the
// newest sighting (pane or transcript record) and no longer: background tasks
// can die without a transcript marker (stopped from the /tasks UI, a killed
// Claude process), and a held light must never turn into a stuck one. The
// transcript also VETOES a stale pane row: a workflow row whose task has
// already reported a terminal status is history.
//
// Shell rule (A5, partly reversing #2473 for shells only): Claude Code never
// reaps a long-lived run_in_background shell (a dev server, a tail -f), so the
// footer's shell counter can outlive the turn by hours and the pane alone
// never proves a shell is finite work. A shell counter keeps the session
// running only while the transcript shows a pending background Bash launch
// within backgroundTranscriptHold of its newest launch receipt; pane sightings
// of the counter never refresh that hold, and neither do they extend a
// transcript-only shell. Past it, or with no transcript, the counter's
// monitors (if any) are watching and the session reads as the prompt it
// shows: waiting / idle with the idle substate. Workflow rows, "Waiting for N
// … to finish" lines and monitors are unchanged.
//
// Precedence with the hook (documented in docs/status-detection.md): the
// Stop hook writes "waiting" at the end of EVERY foreground turn, including the
// one that launched the background work. In the hook fast path a "waiting"
// hook therefore never overrides pane or transcript evidence of work in flight;
// the session stays running until that evidence is gone. The status the
// transition daemon and the turn journal see is this merged status, so no
// running -> waiting record is written while the work runs, and exactly one is
// written when it ends (through emitTurn, trigger "task").

// backgroundTranscriptHold bounds how long transcript-only evidence keeps a
// session running after the newest sighting of the work (the pane showing it,
// or the launch / turn-end record in the transcript).
const backgroundTranscriptHold = 3 * time.Minute

// DefaultBackgroundShellHold is [status] background_shell_hold when unset:
// how long after its newest launch receipt a background Bash shell keeps a
// Claude session running (the shell rule above).
const DefaultBackgroundShellHold = 3 * time.Minute

// backgroundShellHoldNanos is the effective [status] background_shell_hold,
// refreshed every time config.toml is (re)loaded (applyBackgroundShellHold).
var backgroundShellHoldNanos atomic.Int64

func init() { backgroundShellHoldNanos.Store(int64(DefaultBackgroundShellHold)) }

// backgroundShellHold returns the effective shell hold; 0 means the rule
// before A5, where a footer shell counter alone keeps the session running.
func backgroundShellHold() time.Duration {
	return time.Duration(backgroundShellHoldNanos.Load())
}

// applyBackgroundShellHold makes cfg's [status] background_shell_hold the
// effective hold for this process and tells the tmux layer whether a shell
// counter alone is work (hold 0). An invalid value is logged and the
// default applies. Called on every config (re)load.
func applyBackgroundShellHold(cfg *UserConfig) {
	hold := DefaultBackgroundShellHold
	if cfg != nil {
		d, err := cfg.Status.GetBackgroundShellHold()
		if err != nil {
			sessionLog.Warn("status_background_shell_hold_invalid",
				slog.String("value", cfg.Status.BackgroundShellHold),
				slog.String("error", err.Error()),
				slog.Duration("using", DefaultBackgroundShellHold))
		}
		hold = d
	}
	setBackgroundShellHold(hold)
}

// setBackgroundShellHold sets the effective hold (and the tmux switch).
func setBackgroundShellHold(hold time.Duration) {
	backgroundShellHoldNanos.Store(int64(hold))
	tmux.SetShellCounterIsWork(hold == 0)
}

// transcriptBackgroundTask is one background launch found in the transcript.
type transcriptBackgroundTask struct {
	ID   string
	Kind string
	Name string
	At   time.Time
	// Awaiting marks a background agent whose interim notification said it
	// stopped with background work of its own still running: it resumes when
	// that work reports, so it is still in flight.
	Awaiting bool
}

// transcriptBackgroundScan is what the transcript tail says about background
// work. Built by scanTranscriptBackground; cached with the turn classifier's
// tail read (turnFactsCache).
type transcriptBackgroundScan struct {
	// Pending holds launches with no terminal notification since, oldest first.
	Pending []transcriptBackgroundTask
	// FinishedWorkflows names workflows whose task reported a terminal status.
	FinishedWorkflows map[string]bool
	// TurnWorkflows / TurnAgents are the pending counts on the last main-chain
	// turn_duration record, less terminal notifications that arrived since.
	TurnWorkflows int
	TurnAgents    int
	TurnAt        time.Time
	// TurnWorkflowsKnown / TurnAgentsKnown: the count above is real. Either
	// some turn_duration in the tail carried that field, so this Claude Code
	// writes it and an absent one is zero (it omits zero; an older one never
	// writes it), or a new Claude process started after the last turn_duration.
	TurnWorkflowsKnown bool
	TurnAgentsKnown    bool
	// LastWorkflow / LastAgent name the newest launch of each kind, used to
	// label a count that outlived its launch record in the tail window.
	LastWorkflow string
	LastAgent    string
}

// bgTranscriptRecord is the subset of a transcript record the scan reads.
type bgTranscriptRecord struct {
	Type        string `json:"type"`
	Subtype     string `json:"subtype"`
	IsSidechain bool   `json:"isSidechain"`
	Timestamp   string `json:"timestamp"`
	Attachment  struct {
		Type     string `json:"type"`
		HookName string `json:"hookName"`
	} `json:"attachment"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	ToolUseResult               json.RawMessage `json:"toolUseResult"`
	PendingWorkflowCount        *int            `json:"pendingWorkflowCount"`
	PendingBackgroundAgentCount *int            `json:"pendingBackgroundAgentCount"`
}

// bgToolUseResult is the launch receipt Claude Code stores on the tool_result
// record of a background launch.
type bgToolUseResult struct {
	Status           string `json:"status"`
	TaskID           string `json:"taskId"`
	TaskType         string `json:"taskType"`
	WorkflowName     string `json:"workflowName"`
	IsAsync          bool   `json:"isAsync"`
	AgentID          string `json:"agentId"`
	Description      string `json:"description"`
	BackgroundTaskID string `json:"backgroundTaskId"`
}

// bgToolUse is the tool name and description of a tool_use block, keyed by
// its id so the launch receipt (a later tool_result) can be named.
type bgToolUse struct{ name, desc, command string }

type bgContentBlock struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	ToolUseID string `json:"tool_use_id"`
	Input     struct {
		Description string `json:"description"`
		Command     string `json:"command"`
	} `json:"input"`
}

var (
	// Deliberately a full, narrow grammar: filesystem predicate + sleep only.
	// Unknown shell programs remain running, including substitutions and trailing work.
	passiveUntilWaitRe = regexp.MustCompile(`^\s*until\s+\[\s+-(?:e|f|d)\s+[a-zA-Z0-9_./-]+\s+\]\s*;\s*do\s+sleep\s+[0-9]+(?:\.[0-9]+)?\s*;\s*done\s*;?\s*$`)
	taskIDRe           = regexp.MustCompile(`<task-id>([^<]+)</task-id>`)
	taskStatusRe       = regexp.MustCompile(`<status>([^<]+)</status>`)
	// interimAgentRe is the interim agent notification: <status>completed
	// while the agent waits on background work it launched itself. Claude
	// Code 2.1.288 says so in <note>, 2.1.307 also in <summary>. It is
	// matched only in that text of Claude Code's own (interimOutsideResult).
	interimAgentRe = regexp.MustCompile(`background work of its own still running|waiting on its own background work`)
)

// interimNotification reports whether an agent's notification block is the
// interim one. Claude Code writes its own text (task id, status, the summary's
// status words, the note) before <result>; the agent's free text is the quoted
// description in the summary and the result. With the description known from
// the launch, it is cut out exactly and only the text before the real <result>
// is matched, so no tag the agent writes in either can move that line. A block
// whose description is not found (truncated inside it, or written in a form
// this does not reproduce) falls back to interimOutsideResult.
func interimNotification(block, desc string) bool {
	if desc != "" {
		marker := `Agent \"` + jsonEscapedText(desc) + `\"`
		if i := strings.Index(block, marker); i >= 0 {
			head, tail := block[:i], block[i+len(marker):]
			if r := strings.Index(head, "<result>"); r >= 0 {
				return interimInOwnText(head[:r])
			}
			if r := strings.Index(tail, "<result>"); r >= 0 {
				tail = tail[:r]
			}
			return interimInOwnText(head) || interimAgentRe.MatchString(tail)
		}
	}
	return interimOutsideResult(block)
}

// jsonEscapedText is s as it appears inside a JSON string in Claude Code's
// JSONL: quotes, backslashes and control characters escaped, '<' and '>' raw.
// Text with none of those is returned as is, with no allocation.
func jsonEscapedText(s string) string {
	plain := true
	for i := 0; i < len(s); i++ {
		if c := s[i]; c == '"' || c == '\\' || c < 0x20 {
			plain = false
			break
		}
	}
	if plain {
		return s
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return s
	}
	out := strings.TrimSpace(b.String())
	return out[1 : len(out)-1]
}

// interimOutsideResult reports whether block carries the interim wording in
// Claude Code's own text: a <note> body, or a <summary> body after the quoted
// description (`Agent "desc" is waiting ...`). The <result> and the
// description are the agent's free text: an agent that writes about the
// wording, or is described with it, must not read as interim. The result runs
// to its last </result>, since the agent may write the tag itself; a result
// cut off by a truncated record runs to the block's end. It matches the pieces in
// place, with no copy.
func interimOutsideResult(block string) bool {
	start := strings.Index(block, "<result>")
	if start < 0 {
		return interimInOwnText(block)
	}
	if interimInOwnText(block[:start]) {
		return true
	}
	rest := block[start:]
	if end := strings.LastIndex(rest, "</result>"); end >= 0 {
		return interimInOwnText(rest[end+len("</result>"):])
	}
	return false
}

// interimInOwnText matches the interim wording in each <note> body and in each
// <summary> body past its last quote (the end of the agent's description). A
// body runs to its closing tag, so a '<' in the description does not cut it;
// a body with no closing tag (a truncated record) runs to the next tag or the
// end of seg.
func interimInOwnText(seg string) bool {
	for _, tag := range [...]string{"note", "summary"} {
		open := "<" + tag + ">"
		for s := seg; ; {
			i := strings.Index(s, open)
			if i < 0 {
				break
			}
			s = s[i+len(open):]
			body := s
			if j := strings.Index(s, "</"+tag+">"); j >= 0 {
				body = s[:j]
			} else if j := strings.IndexByte(s, '<'); j >= 0 {
				body = s[:j]
			}
			if tag == "summary" {
				if q := strings.LastIndexByte(body, '"'); q >= 0 {
					body = body[q+1:]
				}
			}
			if interimAgentRe.MatchString(body) {
				return true
			}
		}
	}
	return false
}

// taskNotificationBlocks splits a raw transcript line into the bodies of the
// <task-notification> blocks it carries (one line can hold several, and a
// block cut short by a size cap still yields its leading tags).
func taskNotificationBlocks(line string) []string {
	parts := strings.Split(line, "<task-notification>")
	blocks := make([]string, 0, len(parts)-1)
	for _, p := range parts[1:] {
		if end := strings.Index(p, "</task-notification>"); end >= 0 {
			p = p[:end]
		}
		blocks = append(blocks, p)
	}
	return blocks
}

// scanTranscriptBackground reads background launches, their terminal
// notifications and the turn-end pending counts from transcript lines (oldest
// first, as TranscriptTailLines returns them). Sidechain records (a
// sub-agent's own tools) are skipped: only the session's own launches count.
func scanTranscriptBackground(lines []string) transcriptBackgroundScan {
	sc := transcriptBackgroundScan{FinishedWorkflows: map[string]bool{}}
	uses := map[string]bgToolUse{}
	pending := map[string]transcriptBackgroundTask{}
	var order []string
	terminated := map[string]bool{}     // ids already counted against the turn counts
	var workflowsSeen, agentsSeen bool  // a turn_duration carried that count field
	launchedKind := map[string]string{} // id -> kind, for notifications
	launchedAgents := map[string]transcriptBackgroundTask{}

	for _, line := range lines {
		var rec bgTranscriptRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil || rec.IsSidechain {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, rec.Timestamp)
		switch rec.Type {
		case "assistant":
			var blocks []bgContentBlock
			if json.Unmarshal(rec.Message.Content, &blocks) == nil {
				for _, b := range blocks {
					if b.Type == "tool_use" && b.ID != "" {
						desc := b.Input.Description
						if desc == "" {
							desc = b.Input.Command
						}
						uses[b.ID] = bgToolUse{name: b.Name, desc: desc, command: b.Input.Command}
					}
				}
			}
			continue // an assistant record never carries a notification of its own
		case "system":
			if rec.Subtype == "turn_duration" {
				sc.TurnWorkflows = countOf(rec.PendingWorkflowCount, &workflowsSeen)
				sc.TurnAgents = countOf(rec.PendingBackgroundAgentCount, &agentsSeen)
				sc.TurnWorkflowsKnown, sc.TurnAgentsKnown = workflowsSeen, agentsSeen
				sc.TurnAt = at
				terminated = map[string]bool{}
			}
			continue
		case "attachment":
			// A new Claude process (startup / resume) starts with no background
			// tasks: whatever the old process launched died with it.
			if hook := rec.Attachment.HookName; hook == "SessionStart:startup" || hook == "SessionStart:resume" {
				pending = map[string]transcriptBackgroundTask{}
				order = nil
				clear(launchedAgents)
				sc.TurnWorkflows, sc.TurnAgents = 0, 0
				sc.TurnWorkflowsKnown, sc.TurnAgentsKnown = true, true
			}
		case "user":
			if task, ok := backgroundLaunch(rec, uses, at); ok {
				pending[task.ID] = task
				order = append(order, task.ID)
				launchedKind[task.ID] = task.Kind
				if task.Kind == tmux.BackgroundKindAgent {
					launchedAgents[task.ID] = task
				}
				switch task.Kind {
				case tmux.BackgroundKindWorkflow:
					sc.LastWorkflow = task.Name
				case tmux.BackgroundKindAgent:
					sc.LastAgent = task.Name
				}
				continue
			}
		}
		// user / attachment / queue-operation records may carry notifications.
		if !strings.Contains(line, "<task-notification>") {
			continue
		}
		for _, block := range taskNotificationBlocks(line) {
			idm := taskIDRe.FindStringSubmatch(block)
			if idm == nil {
				continue
			}
			id := strings.TrimSpace(idm[1])
			if task, ok := launchedAgents[id]; ok && interimNotification(block, task.Name) {
				// Not terminal: the agent resumes when its own work reports,
				// and the same task id notifies again then. It revives an
				// agent a copy of this notification without the note (a
				// truncated record) already ended.
				if p, ok := pending[id]; ok {
					task = p
				} else {
					order = append(order, id)
				}
				task.Awaiting = true
				if !at.IsZero() {
					task.At = at
				}
				pending[id] = task
				continue
			}
			terminal := taskStatusRe.MatchString(block) || strings.Contains(block, "[Monitor expired")
			if !terminal {
				continue
			}
			if task, ok := pending[id]; ok {
				if task.Kind == tmux.BackgroundKindWorkflow && task.Name != "" {
					sc.FinishedWorkflows[task.Name] = true
				}
				delete(pending, id)
			}
			if terminated[id] {
				continue
			}
			terminated[id] = true
			switch launchedKind[id] {
			case tmux.BackgroundKindWorkflow:
				if sc.TurnWorkflows > 0 {
					sc.TurnWorkflows--
				}
			case tmux.BackgroundKindAgent:
				if sc.TurnAgents > 0 {
					sc.TurnAgents--
				}
			}
		}
	}
	for _, id := range order {
		if task, ok := pending[id]; ok {
			sc.Pending = append(sc.Pending, task)
			delete(pending, id) // a relaunch of the same id is listed once
		}
	}
	return sc
}

// countOf reads a turn_duration pending count, absent as zero, and records
// in seen that the field was present.
func countOf(n *int, seen *bool) int {
	if n == nil {
		return 0
	}
	*seen = true
	return *n
}

// backgroundLaunch recognises the tool_result record of a background launch.
func backgroundLaunch(rec bgTranscriptRecord, uses map[string]bgToolUse, at time.Time) (transcriptBackgroundTask, bool) {
	if len(rec.ToolUseResult) == 0 || rec.ToolUseResult[0] != '{' {
		return transcriptBackgroundTask{}, false
	}
	var r bgToolUseResult
	if json.Unmarshal(rec.ToolUseResult, &r) != nil {
		return transcriptBackgroundTask{}, false
	}
	var use bgToolUse
	var blocks []bgContentBlock
	if json.Unmarshal(rec.Message.Content, &blocks) == nil {
		for _, b := range blocks {
			if b.Type == "tool_result" {
				use = uses[b.ToolUseID]
				break
			}
		}
	}
	switch {
	case r.TaskType == "local_workflow" || (use.name == "Workflow" && r.TaskID != ""):
		name := r.WorkflowName
		if name == "" {
			name = use.desc
		}
		return transcriptBackgroundTask{ID: r.TaskID, Kind: tmux.BackgroundKindWorkflow, Name: name, At: at}, r.TaskID != ""
	case r.AgentID != "" && (r.IsAsync || r.Status == "async_launched"):
		name := r.Description
		if name == "" {
			name = use.desc
		}
		return transcriptBackgroundTask{ID: r.AgentID, Kind: tmux.BackgroundKindAgent, Name: name, At: at}, true
	case use.name == "Monitor" && (r.TaskID != "" || r.BackgroundTaskID != ""):
		id := r.TaskID
		if id == "" {
			id = r.BackgroundTaskID
		}
		return transcriptBackgroundTask{ID: id, Kind: tmux.BackgroundKindMonitor, Name: use.desc, At: at}, true
	case r.BackgroundTaskID != "":
		kind := tmux.BackgroundKindBash
		if use.name == "Bash" && passiveUntilWaitRe.MatchString(use.command) {
			kind = tmux.BackgroundKindWatcher
		}
		return transcriptBackgroundTask{ID: r.BackgroundTaskID, Kind: kind, Name: use.desc, At: at}, true
	}
	return transcriptBackgroundTask{}, false
}

// inFlight returns the most relevant in-flight item the transcript proves
// (workflow, then agent, then bash, then monitor) and the time of its newest
// evidence (launch record or the turn_duration that counted it).
func (sc transcriptBackgroundScan) inFlight() (tmux.BackgroundWork, time.Time) {
	for _, kind := range []string{tmux.BackgroundKindWorkflow, tmux.BackgroundKindAgent, tmux.BackgroundKindBash, tmux.BackgroundKindMonitor, tmux.BackgroundKindWatcher} {
		var newest *transcriptBackgroundTask
		for idx := range sc.Pending {
			if sc.Pending[idx].Kind == kind {
				newest = &sc.Pending[idx]
			}
		}
		count, last := 0, ""
		switch kind {
		case tmux.BackgroundKindWorkflow:
			count, last = sc.TurnWorkflows, sc.LastWorkflow
		case tmux.BackgroundKindAgent:
			count, last = sc.TurnAgents, sc.LastAgent
		}
		if newest == nil && count == 0 {
			continue
		}
		work := tmux.BackgroundWork{Kind: kind, Source: "transcript"}
		if work.Watching() {
			work.Count = sc.passiveCount()
		}
		var at time.Time
		if newest != nil {
			work.Task, at = newest.Name, newest.At
		} else {
			work.Task = last
		}
		if count > 0 && sc.TurnAt.After(at) {
			at = sc.TurnAt
		}
		return work, at
	}
	return tmux.BackgroundWork{}, time.Time{}
}

// mergeBackgroundWork applies the merge rule (see the file comment). pane is
// the pane's in-flight item (zero when none); sc/scOK the transcript scan.
// paneShown reports whether the pane itself proved the work (the caller
// stamps that sighting for the transcript hold); never for shells, whose hold
// runs from their launch alone.
func mergeBackgroundWork(pane tmux.BackgroundWork, sc transcriptBackgroundScan, scOK bool, lastPaneSeen, now time.Time) (work tmux.BackgroundWork, paneShown bool) {
	if pane.InFlight() && scOK && pane.Kind == tmux.BackgroundKindWorkflow && pane.Steps > 0 &&
		sc.FinishedWorkflows[pane.Task] && !sc.pendingNamed(tmux.BackgroundKindWorkflow, pane.Task) {
		// The row outlived its workflow: the task already reported back.
		pane = tmux.BackgroundWork{}
	}
	hold := backgroundShellHold()
	if pane.Kind == tmux.BackgroundKindBash && scOK {
		// A sub-agent's own background shells are counted on the session's
		// footer. While an agent awaits its own work, a live shell counter is
		// that agent running, but only within hold of its interim
		// notification (A5): an agent that started a server nobody reaps
		// never notifies again, and the counter must not pin the light. The
		// sighting never extends it. With hold 0 the counter alone is work.
		if agent, ok := sc.freshAwaitingAgent(now, hold); ok {
			return tmux.BackgroundWork{Kind: tmux.BackgroundKindAgent, Task: agent.Name, Source: "pane+transcript"}, hold == 0
		}
	}
	if pane.Kind == tmux.BackgroundKindBash {
		pane = settleShellCounter(pane, sc, scOK, now, hold)
		if pane.Kind == tmux.BackgroundKindBash && hold > 0 {
			return pane, false // proven by its launch, not by this sighting
		}
		// hold 0: the counter is work in flight on its own (pre-A5); it is
		// handled like any other pane item below.
	}
	if pane.InFlight() && scOK && pane.Steps == 0 && sc.awaitedLineStale(pane.Kind) {
		// The Waiting line outlived its work: Claude Code counted it done.
		pane = tmux.BackgroundWork{}
	}
	if scOK {
		tx, at := sc.inFlight()
		if pane.Watching() && tx.Running() && now.Sub(at) <= backgroundTranscriptHold {
			return tx, false
		}
	}
	if pane.InFlight() {
		if scOK && pane.Steps == 0 {
			// Counter or Waiting line: name the task from the transcript.
			if tx, _ := sc.inFlight(); tx.Task != "" && tx.Kind == pane.Kind {
				pane.Task = tx.Task
				pane.Source = "pane+transcript"
			}
		}
		return pane, true
	}
	if !scOK {
		return tmux.BackgroundWork{}, false
	}
	tx, at := sc.inFlight()
	if !tx.InFlight() {
		return tmux.BackgroundWork{}, false
	}
	limit := backgroundTranscriptHold
	if tx.Kind == tmux.BackgroundKindBash && hold > 0 {
		limit = hold // from the launch alone: pane sightings never extend it
	} else if lastPaneSeen.After(at) {
		at = lastPaneSeen
	}
	if now.Sub(at) > limit {
		return tmux.BackgroundWork{}, false
	}
	return tx, false
}

// settleShellCounter decides a footer counter that names shells (the shell
// rule in the file comment): watcher when fresh sleep-only receipts account
// for every shell, bash (running) while a pending background Bash launch is
// inside hold, else only what the pane proves without its shells. With hold
// 0 the counter stays bash (the rule before A5).
func settleShellCounter(pane tmux.BackgroundWork, sc transcriptBackgroundScan, scOK bool, now time.Time, hold time.Duration) tmux.BackgroundWork {
	if scOK {
		if count := sc.passiveShellCount(pane.Task, now); count > 0 {
			pane.Kind = tmux.BackgroundKindWatcher
			pane.Count = count
			pane.Source = "pane+transcript"
			return pane
		}
	}
	if hold == 0 {
		return pane
	}
	if scOK {
		if launch, ok := sc.freshShell(now, hold); ok {
			pane.Task = launch.Name
			pane.Source = "pane+transcript"
			return pane
		}
	}
	return pane.WithoutShells()
}

// freshShell returns the newest pending background Bash launch whose receipt
// is inside hold.
func (sc transcriptBackgroundScan) freshShell(now time.Time, hold time.Duration) (transcriptBackgroundTask, bool) {
	for idx := len(sc.Pending) - 1; idx >= 0; idx-- {
		task := sc.Pending[idx]
		if task.Kind == tmux.BackgroundKindBash && !task.At.IsZero() && now.Sub(task.At) <= hold {
			return task, true
		}
	}
	return transcriptBackgroundTask{}, false
}

// freshAwaitingAgent returns the newest awaiting agent whose interim
// notification is inside hold, like freshShell for a shell's launch. With
// hold 0 (the rule before A5) any awaiting agent counts.
func (sc transcriptBackgroundScan) freshAwaitingAgent(now time.Time, hold time.Duration) (transcriptBackgroundTask, bool) {
	for idx := len(sc.Pending) - 1; idx >= 0; idx-- {
		task := sc.Pending[idx]
		if task.Kind != tmux.BackgroundKindAgent || !task.Awaiting {
			continue
		}
		if hold == 0 || (!task.At.IsZero() && now.Sub(task.At) <= hold) {
			return task, true
		}
	}
	return transcriptBackgroundTask{}, false
}

func (sc transcriptBackgroundScan) passiveCount() int {
	count := 0
	for _, task := range sc.Pending {
		if task.Kind == tmux.BackgroundKindMonitor || task.Kind == tmux.BackgroundKindWatcher {
			count++
		}
	}
	return count
}

var shellCountRe = regexp.MustCompile(`^(\d+) shells?(?:, (\d+) monitors?)?$`)

// passiveShellCount requires fresh receipts accounting for every displayed
// shell. Old or partial transcript tails cannot reclassify an unknown shell.
func (sc transcriptBackgroundScan) passiveShellCount(summary string, now time.Time) int {
	match := shellCountRe.FindStringSubmatch(summary)
	if match == nil || sc.TurnWorkflows > 0 || sc.TurnAgents > 0 {
		return 0
	}
	shells, _ := strconv.Atoi(match[1])
	monitors, _ := strconv.Atoi(match[2])
	watchers := 0
	for _, task := range sc.Pending {
		switch task.Kind {
		case tmux.BackgroundKindWatcher:
			if task.At.IsZero() || now.Sub(task.At) > backgroundTranscriptHold {
				return 0
			}
			watchers++
		case tmux.BackgroundKindMonitor:
		default:
			return 0
		}
	}
	if shells > 0 && shells == watchers {
		return shells + monitors
	}
	return 0
}

// awaitedLineStale reports whether the transcript proves a "Waiting for N …
// to finish" line of kind (agent or workflow) is history: this Claude Code
// writes that kind's pending count, the last turn_duration's count is zero
// once the terminal notifications since are taken off, and no launch of that
// kind came after the record. A positive count proves nothing, however old:
// background agents can sit idle for a long time.
func (sc transcriptBackgroundScan) awaitedLineStale(kind string) bool {
	var count int
	var known bool
	switch kind {
	case tmux.BackgroundKindAgent:
		count, known = sc.TurnAgents, sc.TurnAgentsKnown
	case tmux.BackgroundKindWorkflow:
		count, known = sc.TurnWorkflows, sc.TurnWorkflowsKnown
	default:
		return false
	}
	if !known || count > 0 {
		return false
	}
	for _, t := range sc.Pending {
		if t.Kind == kind && !t.At.Before(sc.TurnAt) {
			return false
		}
	}
	return true
}

func (sc transcriptBackgroundScan) pendingNamed(kind, name string) bool {
	for _, t := range sc.Pending {
		if t.Kind == kind && t.Name == name {
			return true
		}
	}
	return false
}

// transcriptBackgroundScanFor returns the cached transcript scan for inst.
// ok=false when the tool has no readable local transcript.
func transcriptBackgroundScanFor(inst *Instance) (transcriptBackgroundScan, bool) {
	if inst == nil {
		return transcriptBackgroundScan{}, false
	}
	path := inst.backgroundTranscriptPath()
	if path == "" {
		return transcriptBackgroundScan{}, false
	}
	sc, err := turnFacts.Background(path)
	if err != nil {
		return transcriptBackgroundScan{}, false
	}
	return sc, true
}

// backgroundTranscriptRetry bounds how often an unresolvable transcript path
// is looked up again (the lookup can glob the projects directory).
const backgroundTranscriptRetry = 30 * time.Second

// backgroundTranscriptPath resolves the instance's Claude transcript, cached
// per Claude session id so the per-poll probe does not repeat the lookup.
func (i *Instance) backgroundTranscriptPath() string {
	i.mu.RLock()
	sid, cachedSID, cached, at := i.ClaudeSessionID, i.bgTranscriptSID, i.bgTranscriptPath, i.bgTranscriptAt
	i.mu.RUnlock()
	if sid == "" {
		return ""
	}
	if sid == cachedSID && (cached != "" || time.Since(at) < backgroundTranscriptRetry) {
		return cached
	}
	path := i.GetJSONLPath()
	i.mu.Lock()
	i.bgTranscriptSID, i.bgTranscriptPath, i.bgTranscriptAt = sid, path, time.Now()
	i.mu.Unlock()
	return path
}

// probeBackgroundWork merges the pane's in-flight item with the transcript
// and records the verdict on the instance. Called WITHOUT i.mu held.
func (i *Instance) probeBackgroundWork(pane tmux.BackgroundWork) tmux.BackgroundWork {
	sc, scOK := transcriptBackgroundScanFor(i)
	now := time.Now()
	i.mu.RLock()
	seen := i.bgWorkPaneSeenAt
	i.mu.RUnlock()
	work, paneShown := mergeBackgroundWork(pane, sc, scOK, seen, now)
	i.mu.Lock()
	if paneShown && work.Running() {
		i.bgWorkPaneSeenAt = now
	}
	i.bgWork = work
	i.mu.Unlock()
	return work
}

// shellHoldsTurn is the shell rule for the lost-Stop-hook path (hook still
// "running", the pane showing the finished turn): the same merge the Stop
// hook path runs (mergeBackgroundWork, so the same transcript-based hold),
// on the pane's cached background work. It reports whether a background
// shell still holds the turn, and that work. Never captures; reads the
// transcript, so the caller must not hold i.mu.
func (i *Instance) shellHoldsTurn() (tmux.BackgroundWork, bool) {
	ts := i.GetTmuxSession()
	if ts == nil || ts.CachedBackgroundWorkBlocked() {
		return tmux.BackgroundWork{}, false
	}
	pane := ts.CachedBackgroundWork()
	sc, scOK := transcriptBackgroundScanFor(i)
	i.mu.RLock()
	seen := i.bgWorkPaneSeenAt
	i.mu.RUnlock()
	work, _ := mergeBackgroundWork(pane, sc, scOK, seen, time.Now())
	return work, work.Kind == tmux.BackgroundKindBash && work.Running()
}

// BackgroundWork returns finite work holding a turn open, or passive watchers
// while the session is waiting/idle. Never captures the pane.
func (i *Instance) BackgroundWork() tmux.BackgroundWork {
	i.mu.RLock()
	defer i.mu.RUnlock()
	return i.backgroundWorkLocked()
}

// TryBackgroundWork is BackgroundWork for TUI draw paths: ok is false when mu
// is busy (#1753, #3639).
func (i *Instance) TryBackgroundWork() (tmux.BackgroundWork, bool) {
	if !i.mu.TryRLock() {
		return tmux.BackgroundWork{}, false
	}
	defer i.mu.RUnlock()
	return i.backgroundWorkLocked(), true
}

// backgroundWorkLocked is BackgroundWork; the caller holds mu.
func (i *Instance) backgroundWorkLocked() tmux.BackgroundWork {
	if (i.bgWorkActive && i.Status == StatusRunning) || (i.bgWork.Watching() && (i.Status == StatusWaiting || i.Status == StatusIdle)) {
		return i.bgWork
	}
	return tmux.BackgroundWork{}
}

// BackgroundWorkJSON is BackgroundWork for JSON surfaces: nil (key omitted)
// when nothing is in flight, so existing consumers see byte-identical output.
func (i *Instance) BackgroundWorkJSON() *tmux.BackgroundWork {
	if work := i.BackgroundWork(); work.InFlight() {
		return &work
	}
	return nil
}

// backgroundWorkHoldsTurn reports whether a running session's last Stop hook
// handed off to background work rather than finishing: the instance's own
// verdict when this process probed it, else the transcript under the same
// bounded hold as the status merge (a TUI-owned row the daemon did not probe;
// a hook candidate is only fresh for hookFreshWindow, well inside the hold).
func backgroundWorkHoldsTurn(inst *Instance) bool {
	if inst == nil {
		return false
	}
	if backgroundWorkOutrankedBySubstate(inst.GetTmuxSession()) {
		return false
	}
	if inst.BackgroundWork().Running() {
		return true
	}
	sc, ok := transcriptBackgroundScanFor(inst)
	if !ok {
		return false
	}
	inst.mu.RLock()
	seen := inst.bgWorkPaneSeenAt
	inst.mu.RUnlock()
	work, _ := mergeBackgroundWork(tmux.BackgroundWork{}, sc, true, seen, time.Now())
	return work.Running()
}

// reconcileBackgroundSubstate names background work in the substate: a
// session running because of it reads background-work unless a newer frame
// shows something more specific (live foreground work, an error, a menu). A
// background-work frame beside a non-running status is a vetoed stale row
// and reads as the idle prompt it is.
func reconcileBackgroundSubstate(sub Substate, status Status, bgActive bool) Substate {
	if bgActive && status == StatusRunning {
		switch sub {
		case SubstateNone, SubstateIdleAtEmptyPrompt, SubstateBackgroundWork, SubstateWatching, SubstateHookLag:
			return SubstateBackgroundWork
		}
		return sub
	}
	if sub == SubstateBackgroundWork && status != StatusRunning {
		return SubstateIdleAtEmptyPrompt
	}
	return sub
}

// hookEventBlocksTurn reports whether a waiting hook event is a menu the
// operator must answer (a PermissionRequest, or a Notification the hook
// handler only writes for permission_prompt / elicitation_dialog) rather than
// a Stop. The daemon always emits such an event (issue #2473): the child is
// blocked on input and its parent must hear about it. The status merge holds
// it at waiting only while the frame shows the menu or for blockingHookGrace.
func hookEventBlocksTurn(event string) bool {
	switch strings.ToLower(strings.TrimSpace(event)) {
	case "permissionrequest", "notification":
		return true
	}
	return false
}

// blockingHookGrace is how long a blocking hook event (hookEventBlocksTurn)
// holds a session at waiting without looking at the pane. The synchronous
// PermissionRequest hook fires just before Claude draws the dialog, so the
// first frame after it can still show the bare prompt and the workflow row;
// past the grace the frame shows the menu (blocked, waiting) or it was
// dismissed (Esc fires no Stop), and the background-work probe decides.
const blockingHookGrace = 5 * time.Second

// blockingHookInGrace reports whether a blocking hook event is young enough
// to hold the session at waiting without probing the pane (issue #2473).
func blockingHookInGrace(event string, at, now time.Time) bool {
	return hookEventBlocksTurn(event) && now.Sub(at) < blockingHookGrace
}

// backgroundWorkOutrankedBySubstate reports whether the session's last pane
// frame shows something background work must not override: an open menu, an
// error banner or the model-unavailable no-op (tmux backgroundWorkOutranked),
// or a cached substate naming one. Never captures.
func backgroundWorkOutrankedBySubstate(ts *tmux.Session) bool {
	if ts == nil {
		return false
	}
	if ts.CachedBackgroundWorkBlocked() {
		return true
	}
	switch ts.CachedSubstate() {
	case tmux.SubstateInteractiveMenu, tmux.SubstateAuth401, tmux.SubstateModelUnavailable,
		tmux.SubstateUsageLimit, tmux.SubstateModelLimit, tmux.SubstateAccountBlocked:
		return true
	}
	return false
}
