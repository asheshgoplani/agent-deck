package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/health"
)

// Issue #1214: kernel-exact task-worker completion.
//
// A conductor that dispatches a discrete task does not need a persistent
// interactive pane — it needs a worker that does the task and reports back. Run
// that worker ONE-SHOT (e.g. `claude -p "<task>"`, `codex exec`, any command
// that exits when done) under the thin wrapper below. When the worker process
// EXITS, the kernel delivers that edge exactly once via cmd.Wait(); the wrapper
// parses the last #1186 sentinel (last-wins), writes a durable completion
// record, and wakes the parent's live session exactly once through the existing
// notifier (parent resolution + busy-defer queue + inbox reused verbatim).
//
// This is the structural replacement for poll-inference done-detection on the
// task-worker path: exactly-once is the kernel's guarantee, not something the
// daemon reconstructs with a freshness window and multi-layer dedup. The
// daemon's Stop-hook/sentinel path is kept INTACT for persistent INTERACTIVE
// sessions, which never exit; see emitDoneSignals' completion-record guard.
//
// The mechanism is tool-agnostic: the wrapper runs whatever command it is
// handed and only depends on the #1186 sentinel contract, not on claude.

// CompletionRecord is the durable, atomically-written record a task-worker
// wrapper produces. A record with an empty Status is a "claim" written when the
// worker starts (so the daemon suppresses poll-inference for the whole run,
// closing the race against the worker's own Stop hook); it is finalized to
// ok|fail on exit.
type CompletionRecord struct {
	ChildID    string    `json:"child_id"`
	Profile    string    `json:"profile"`
	Title      string    `json:"title,omitempty"`
	Status     string    `json:"status"` // "" = pending; "ok" | "fail" = finished
	Summary    string    `json:"summary,omitempty"`
	ExitCode   int       `json:"exit_code"`
	CreatedAt  time.Time `json:"created_at"`
	FinishedAt time.Time `json:"finished_at,omitzero"`
	Acked      bool      `json:"acked"`
}

func completionsDir() (string, error) {
	return runtimeDataPath("completions")
}

// safeRecordName keeps a child id usable as a single path segment, defending the
// completions directory against traversal from an unexpected id value.
func safeRecordName(childID string) string {
	cleaned := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		default:
			return '_'
		}
	}, childID)
	if cleaned == "" {
		return "_"
	}
	return cleaned
}

func completionRecordPath(childID string) (string, error) {
	dir, err := completionsDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, safeRecordName(childID)+".json"), nil
}

// WriteCompletionRecord persists a record atomically (tmp + rename).
func WriteCompletionRecord(rec CompletionRecord) error {
	if strings.TrimSpace(rec.ChildID) == "" {
		return errors.New("completion record: empty child id")
	}
	path, err := completionRecordPath(rec.ChildID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func readCompletionRecord(childID string) (CompletionRecord, bool) {
	path, err := completionRecordPath(childID)
	if err != nil {
		return CompletionRecord{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return CompletionRecord{}, false
	}
	var rec CompletionRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return CompletionRecord{}, false
	}
	return rec, true
}

// CompletionRecordExists reports whether a wrapper has claimed/finished the
// given child under the given profile. The daemon uses it to stand down from
// poll-inference: if the kernel-exit path owns this child, the Stop-hook path
// must not also fire.
func CompletionRecordExists(profile, childID string) bool {
	rec, ok := readCompletionRecord(childID)
	if !ok {
		return false
	}
	return rec.Profile == profile
}

// LoadCompletionRecords returns every record for the given profile.
func LoadCompletionRecords(profile string) ([]CompletionRecord, error) {
	byProfile, err := loadCompletionRecordsByProfile()
	if err != nil {
		return nil, err
	}
	return byProfile[profile], nil
}

// loadCompletionRecordsByProfile reads the completions directory once and
// groups its records by profile, so a daemon pass over many profiles parses
// each record once instead of once per profile (ASK-229).
func loadCompletionRecordsByProfile() (map[string][]CompletionRecord, error) {
	dir, err := completionsDir()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out map[string][]CompletionRecord
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var rec CompletionRecord
		if err := json.Unmarshal(data, &rec); err != nil {
			continue
		}
		if out == nil {
			out = map[string][]CompletionRecord{}
		}
		out[rec.Profile] = append(out[rec.Profile], rec)
	}
	return out, nil
}

// AckCompletion marks a record delivered so replay never re-fires it.
func AckCompletion(profile, childID string) error {
	rec, ok := readCompletionRecord(childID)
	if !ok || rec.Profile != profile {
		return nil
	}
	if rec.Acked {
		return nil
	}
	rec.Acked = true
	return WriteCompletionRecord(rec)
}

// deriveCompletion turns captured worker output + exit code into a finished
// record. The #1186 sentinel wins when present (last-wins via ScanDoneSentinel);
// otherwise the exit code decides — a one-shot worker that exits 0 finished its
// task, a non-zero exit without an assertion is a failure, not a silent success.
func deriveCompletion(childID, profile, title, output string, exitCode int) CompletionRecord {
	rec := CompletionRecord{
		ChildID:    childID,
		Profile:    profile,
		Title:      title,
		ExitCode:   exitCode,
		CreatedAt:  time.Now(),
		FinishedAt: time.Now(),
	}
	if sig, ok := ScanDoneSentinel(output); ok {
		rec.Status = sig.Status
		rec.Summary = sig.Summary
		return rec
	}
	if sig, ok := scanJSONOutputForDone(output); ok {
		rec.Status = sig.Status
		rec.Summary = sig.Summary
		return rec
	}
	if exitCode == 0 {
		rec.Status = "ok"
	} else {
		rec.Status = "fail"
	}
	return rec
}

// RunTaskWorker runs the one-shot worker command to completion. It claims the
// child first (so the daemon suppresses poll-inference for the whole run),
// blocks on the kernel exit via cmd.Run/Wait (exactly-once by construction),
// derives the completion from captured output + exit code, and writes the
// finalized durable record. It does NOT itself wake the parent — that is the
// caller's (DeliverCompletion) so the same record can be replayed if the parent
// is down. The worker's own non-zero exit is recorded, not returned as an
// error; a returned error means the wrapper itself failed (record write, etc.).
func RunTaskWorker(childID, profile, title string, cmd *exec.Cmd) (CompletionRecord, error) {
	// Claim: an empty-Status record present for the whole run.
	claimedAt := time.Now()
	_ = WriteCompletionRecord(CompletionRecord{
		ChildID:   childID,
		Profile:   profile,
		Title:     title,
		CreatedAt: claimedAt,
	})

	var buf bytes.Buffer
	if cmd.Stdout == nil {
		cmd.Stdout = io.MultiWriter(os.Stdout, &buf)
	} else {
		cmd.Stdout = io.MultiWriter(cmd.Stdout, &buf)
	}
	if cmd.Stderr == nil {
		cmd.Stderr = io.MultiWriter(os.Stderr, &buf)
	} else {
		cmd.Stderr = io.MultiWriter(cmd.Stderr, &buf)
	}

	runErr := cmd.Run()
	exitCode := 0
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			exitCode = ee.ExitCode()
		} else {
			// Command could not be started/found: treat as a failed task.
			exitCode = -1
		}
	}

	rec := deriveCompletion(childID, profile, title, buf.String(), exitCode)
	// The finished record keeps the claim time so created->finished is the
	// worker's real completion time, not zero.
	rec.CreatedAt = claimedAt
	if err := WriteCompletionRecord(rec); err != nil {
		return rec, err
	}
	if RecallEnabled() {
		if st, err := NewStorageWithProfile(profile); err == nil {
			if instances, err := st.Load(); err == nil {
				for _, inst := range instances {
					if inst.ID == childID {
						RecallNotifyInstance(inst, health.KindWorkerDone)
					}
				}
			}
			st.Close()
		}
	}
	_ = SessionEventJournal(profile).Append(health.Event{TS: rec.FinishedAt, SessionID: childID, Kind: health.KindWorkerDone, Detail: map[string]any{
		"status":      rec.Status,
		"exit_code":   rec.ExitCode,
		"created_at":  rec.CreatedAt.UTC().Format(time.RFC3339Nano),
		"duration_ms": health.Milliseconds(rec.FinishedAt.Sub(rec.CreatedAt)),
	}})
	// Mirror the finished completion into the non-destructive ledger so the
	// task-worker fleet shows up in `session children` alongside interactive
	// children. Best-effort; never fail the run on a ledger write.
	if strings.TrimSpace(rec.Status) != "" {
		_ = WriteLedgerEntry(CompletionLedgerEntry{
			ChildID:    rec.ChildID,
			Profile:    rec.Profile,
			Title:      rec.Title,
			Status:     rec.Status,
			Summary:    rec.Summary,
			FinishedAt: rec.FinishedAt,
		})
	}
	return rec, nil
}

// DeliverCompletion wakes the child's parent with a [DONE] event and reports
// whether the wake was accepted into the delivery system (sent, or deferred to
// the retry queue/inbox for a busy parent). A dropped/failed result — e.g. the
// parent (conductor) is down or unresolvable — returns false so the durable
// record stays unacked for replay. Pending (unfinished) records are ignored.
// DeliverCompletion commits a finished one-shot worker's completion to the
// parent's durable per-parent outbox (issue #1225). It returns true ONLY when
// the record durably landed in the inbox — i.e. it is safe to ack the durable
// completion record. It returns false when the parent was unresolvable or a
// transient error occurred, so the completion record stays unacked and the
// daemon's replay re-attempts it (and dead-letters after a bounded budget).
//
// This removes the old ack-on-defer bug (taskworker.go:301): a record is no
// longer acked when it merely reached a volatile in-process retry queue; it is
// acked only once provably committed to the durable inbox.
func (n *TransitionNotifier) DeliverCompletion(rec CompletionRecord) bool {
	committed, _, _ := n.deliverCompletion(rec)
	return committed
}

// deliverCompletion also reports whether the completion was copied to the
// discovery-only _unowned ledger. A parked copy is durable, but is not delivery
// to the parent and therefore must never authorize acknowledging rec.
func (n *TransitionNotifier) deliverCompletion(rec CompletionRecord) (committed, parked bool, reason string) {
	if strings.TrimSpace(rec.Status) == "" {
		return false, false, "" // still running; nothing to deliver
	}
	event := TransitionNotificationEvent{
		ChildSessionID: strings.TrimSpace(rec.ChildID),
		ChildTitle:     strings.TrimSpace(rec.Title),
		Profile:        strings.TrimSpace(rec.Profile),
		Kind:           transitionKindFinished,
		DoneStatus:     strings.ToLower(strings.TrimSpace(rec.Status)),
		DoneSummary:    strings.TrimSpace(rec.Summary),
		Timestamp:      time.Now(),
	}
	if event.ChildSessionID == "" || event.Profile == "" {
		return false, false, ""
	}
	// Conductor self-suppression is applied DOWNSTREAM in resolveParentIDForInbox
	// (keyed on the child's real ParentSessionID): a top-level/self conductor
	// resolves to no target and is not committed; a conductor-TITLED worker with a
	// real parent is a legitimate completion and MUST be delivered. The removed
	// title-only pre-filter here silently dropped that legitimate parented case.
	// The replay path (ReplayUnackedCompletions) handles the not-committed case
	// via the bounded dead-letter sink; it needs the terminal reason only to
	// tell a removed child (log-only, ack) from a retryable miss.
	committed, _, reason = n.commitEventToInbox(event)
	if committed && isUnownedReason(reason) {
		return false, true, reason
	}
	return committed, false, reason
}

// ShouldRecycleForVersion reports whether a long-lived daemon should exit so
// the supervisor restarts it on a freshly-upgraded binary. STEP 1 of issue
// #1214: the transition-notifier unit is Restart=always, so a clean exit on a
// version change guarantees it never keeps running 20-day-stale code. It only
// recycles on a definite mismatch — empty/unknown versions never trigger a flap.
func ShouldRecycleForVersion(running, onDisk string) bool {
	r := strings.TrimSpace(running)
	d := strings.TrimSpace(onDisk)
	if r == "" || d == "" {
		return false
	}
	return r != d
}

// scanJSONOutputForDone finds the sentinel in a one-shot worker's JSON output
// (claude -p --output-format json|stream-json, codex exec --json): there the
// worker's text, and its own done line, sits inside a JSON string and starts
// a line only once decoded. Only the worker's own reply is scanned, with the
// same own-line rule (#3338), last wins: a result's "result", an assistant
// message's text blocks, a Codex agent_message. Tool results, command output
// and reasoning quote other text (a child's done line, the kickoff) and are
// not this worker's done.
func scanJSONOutputForDone(output string) (DoneSignal, bool) {
	if !strings.Contains(output, DoneSentinelMarker) {
		return DoneSignal{}, false
	}
	var found DoneSignal
	var ok bool
	scan := func(text string) {
		if sig, valid := ScanDoneSentinel(text); valid {
			found, ok = sig, true
		}
	}
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") || !strings.Contains(line, DoneSentinelMarker) {
			continue
		}
		var rec workerJSONRecord
		if json.Unmarshal([]byte(line), &rec) != nil {
			continue
		}
		for _, text := range rec.ownText() {
			scan(text)
		}
	}
	return found, ok
}

// workerJSONRecord is the part of a one-shot worker's JSON output line that
// carries the worker's own reply.
type workerJSONRecord struct {
	Type    string `json:"type"`
	Result  string `json:"result"` // claude -p: {"type":"result","result":...}
	Message struct {
		Content json.RawMessage `json:"content"` // claude stream-json assistant record
	} `json:"message"`
	Item struct { // codex exec --json: {"type":"item.completed","item":{...}}
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"item"`
	Msg struct { // older codex exec --json: {"msg":{"type":"agent_message","message":...}}
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"msg"`
}

func (r workerJSONRecord) ownText() []string {
	var out []string
	switch r.Type {
	case "result":
		out = append(out, r.Result)
	case "assistant":
		var blocks []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(r.Message.Content, &blocks) == nil {
			for _, b := range blocks {
				if b.Type == "text" {
					out = append(out, b.Text)
				}
			}
		} else {
			var text string
			if json.Unmarshal(r.Message.Content, &text) == nil {
				out = append(out, text)
			}
		}
	}
	if r.Item.Type == "agent_message" {
		out = append(out, r.Item.Text)
	}
	if r.Msg.Type == "agent_message" {
		out = append(out, r.Msg.Message)
	}
	return out
}
