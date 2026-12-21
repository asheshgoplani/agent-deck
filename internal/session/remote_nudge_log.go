package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/update"
)

// The last nudge outcome per remote (#2472, #3729). The controller's
// auto_update_remotes nudge records each pass in runtime/remote-nudges.json
// (`update --check --json` reports it as remote_nudges). Because a fire-and-
// forget nudge (`NudgeCheckNow`) launches detached on the remote, the
// controller's next poll asks for a filtered result and records the outcome
// (installed, current, skipped, retrying, running, or failed + error) instead
// of reporting "nudged" blindly.

// RemoteNudgeRecord is one remote's latest nudge outcome.
type RemoteNudgeRecord struct {
	RunID        string `json:"run_id,omitempty"`
	Remote       string `json:"remote"`
	AskedVersion string `json:"asked_version"`
	OK           bool   `json:"ok"`
	// Outcome is nudged | fallback | failed at launch, and transitions to
	// the remote's own outcome (installed | current | skipped | retrying |
	// running | failed) once observed from the remote's update.log on the
	// controller's next poll (#3729).
	Outcome string    `json:"outcome"`
	Error   string    `json:"error,omitempty"`
	At      time.Time `json:"at"`
	// RemoteOutcome, RemoteVersion, RemoteDetail and RemoteAt hold the
	// remote's own unattended nudge result observed from its update.log on
	// a subsequent controller poll (#3729). Omitted until observed.
	RemoteOutcome string    `json:"remote_outcome,omitempty"`
	RemoteVersion string    `json:"remote_version,omitempty"`
	RemoteDetail  string    `json:"remote_detail,omitempty"`
	RemoteAt      time.Time `json:"remote_at,omitempty"`
}

func isTerminalRemoteOutcome(status string) bool {
	switch status {
	case "installed", "current", "skipped", "failed":
		return true
	}
	return false
}

// RemoteUpdateLogFetcher requests a single run's filtered outcome.
// *SSHRunner satisfies it; tests substitute a stub.
type RemoteUpdateLogFetcher interface {
	FetchNudgeOutcome(ctx context.Context, runID string) ([]byte, error)
}

type remoteNudgeFile struct {
	Remotes map[string]RemoteNudgeRecord `json:"remotes"`
}

const (
	// remoteNudgeLockWait bounds how long a recorder waits for another one.
	remoteNudgeLockWait = 5 * time.Second
	// Cap both the remote audit read and each SSH stream at 64 KiB.
	maxRemoteUpdateLogBytes = 64 * 1024
	// Allow time for the bounded archive and checksum downloads after a retry.
	remoteNudgePollWindow = update.NudgeRetryBudget + 40*time.Minute
)

// RemoteNudgesPath is runtime/remote-nudges.json.
func RemoteNudgesPath() string {
	return runtimeDirOrTemp("remote-nudges.json")
}

// nudgeOutcomeName is the record's outcome word.
func nudgeOutcomeName(o NudgeOutcome) string {
	switch o {
	case NudgeOutcomeSent:
		return "nudged"
	case NudgeOutcomeFallback:
		return "fallback"
	}
	return "failed"
}

// RecordRemoteNudges merges one nudge pass into the record file: each
// remote's entry is replaced by this pass's outcome, other remotes keep
// theirs. Written durably under a file lock so two passes never interleave.
func RecordRemoteNudges(asked string, results []NudgeResult, at time.Time) error {
	if len(results) == 0 {
		return nil
	}
	path := RemoteNudgesPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	lock, err := AcquireConfigFileLockTimeout(path, remoteNudgeLockWait)
	if err != nil {
		return fmt.Errorf("lock %s: %w", filepath.Base(path), err)
	}
	defer lock.Release()
	f := readRemoteNudgeFile(path)
	for _, r := range results {
		sent := r.sentAt
		if sent.IsZero() {
			sent = at.UTC()
		}
		if prior, ok := f.Remotes[r.Name]; ok && (prior.At.After(sent) || r.runID != "" && prior.RunID == r.runID) {
			continue
		}
		rec := RemoteNudgeRecord{Remote: r.Name, AskedVersion: asked, Outcome: nudgeOutcomeName(r.Outcome), At: sent, RunID: r.runID}
		rec.OK = r.Outcome != NudgeOutcomeFailed && r.Err == nil
		if r.Err != nil {
			rec.Error = nudgeError(r.Err.Error())
		}
		f.Remotes[r.Name] = rec
	}
	return writeRemoteNudgeFile(path, f)
}

// PendingRemoteNudge reports whether remote name has an unsettled fire-and-
// forget nudge whose outcome should be checked from the remote's update.log
// on the next controller poll.
func PendingRemoteNudge(name string, now time.Time) (RemoteNudgeRecord, bool) {
	f := readRemoteNudgeFile(RemoteNudgesPath())
	rec, ok := f.Remotes[name]
	if !ok {
		return RemoteNudgeRecord{}, false
	}
	if !rec.OK || !ValidNudgeRunID(rec.RunID) || rec.At.IsZero() || now.Before(rec.At) || now.Sub(rec.At) > remoteNudgePollWindow {
		return RemoteNudgeRecord{}, false
	}
	switch rec.Outcome {
	case "nudged", "fallback", "retrying", "running":
		return rec, true
	}
	return RemoteNudgeRecord{}, false
}

// PollRemoteNudgeOutcome performs no SSH while holding the record lock.
// A slow poll may only advance the same run and never undo a terminal state.
func PollRemoteNudgeOutcome(ctx context.Context, name string, fetcher RemoteUpdateLogFetcher, now time.Time) (RemoteNudgeRecord, bool) {
	pending, ok := PendingRemoteNudge(name, now)
	if !ok || fetcher == nil {
		return RemoteNudgeRecord{}, false
	}
	data, err := fetcher.FetchNudgeOutcome(ctx, pending.RunID)
	if err != nil || len(data) > maxRemoteUpdateLogBytes {
		return pending, false
	}
	next, event := parseNudgeLog(data, pending)
	if event.Msg == "" {
		return pending, false
	}
	path := RemoteNudgesPath()
	lock, err := AcquireConfigFileLockTimeout(path, remoteNudgeLockWait)
	if err != nil {
		return pending, false
	}
	defer lock.Release()
	f := readRemoteNudgeFile(path)
	cur := f.Remotes[name]
	if cur.RunID != pending.RunID || !cur.At.Equal(pending.At) || isTerminalRemoteOutcome(cur.Outcome) ||
		next.RemoteAt.Before(cur.RemoteAt) || (cur.Outcome == "retrying" && next.Outcome == "running") || cur == next {
		return cur, false
	}
	f.Remotes[name] = next
	if writeRemoteNudgeFile(path, f) != nil {
		return pending, false
	}
	return next, true
}

// Only fixed controller-owned labels cross the logging, storage and CLI
// boundaries. Older records are filtered by the same rules on read.
func nudgeError(raw string) string {
	if raw == "" {
		return ""
	}
	return nudgeFailureLabels[nudgeFailureCode(raw)]
}

var nudgeFailureLabels = map[string]string{
	"rate_limit": "GitHub API rate limit exceeded",
	"timeout":    "Operation timed out",
	"exit_1":     "exit status 1",
	"error":      "remote update failed",
}

func nudgeFailureCode(raw string) string {
	switch {
	case strings.Contains(raw, "rate limit"):
		return "rate_limit"
	case strings.Contains(raw, "Operation timed out") || raw == "context deadline exceeded":
		return "timeout"
	case raw == "exit status 1":
		return "exit_1"
	default:
		return "error"
	}
}

func nudgeDetail(s string) string {
	switch s {
	case "current", "auto_install_off", "homebrew", "lock_busy", "publishing", "rate_limit", "error", "already_installed":
		return s
	}
	return ""
}

var installedReleaseVersion = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+$`)

func nudgeVersion(v string) string {
	if len(v) <= 64 && installedReleaseVersion.MatchString(v) {
		return v
	}
	return ""
}

// The wire format deliberately has no field for diagnostics. Both ends
// validate the event name, launch identity, trigger, time and payload.
type nudgeEvent struct {
	At        time.Time `json:"time"`
	RunID     string    `json:"run_id"`
	Trigger   string    `json:"trigger"`
	Msg       string    `json:"msg"`
	Installed string    `json:"installed,omitempty"`
	Reason    string    `json:"reason,omitempty"`
}

// ExportNudgeOutcome runs on the remote. A missing log or unmatched launch
// produces no output. Never send the audit bytes or read an unbounded file.
func ExportNudgeOutcome(w io.Writer, path, runID string) error {
	if !ValidNudgeRunID(runID) {
		return errors.New("invalid nudge run ID")
	}
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return err
	}
	start := max(int64(0), stat.Size()-maxRemoteUpdateLogBytes)
	data, err := io.ReadAll(io.NewSectionReader(f, start, stat.Size()-start))
	if err != nil {
		return err
	}
	_, event := parseNudgeLog(data, RemoteNudgeRecord{RunID: runID})
	if event.Msg == "" {
		return nil
	}
	return json.NewEncoder(w).Encode(event)
}

// Parse only events bearing the random identity of this SSH launch.
// Old hosts that don't echo it keep their launch status. PID reuse, clock
// drift and interleaved timer or nudge runs cannot select another run.
func parseNudgeLog(data []byte, rec RemoteNudgeRecord) (RemoteNudgeRecord, nudgeEvent) {
	var event nudgeEvent
	for raw := range bytes.SplitSeq(data, []byte{'\n'}) {
		var e struct {
			nudgeEvent
			Err string
		}
		if json.Unmarshal(raw, &e) != nil || e.RunID != rec.RunID || e.At.IsZero() || e.At.Before(rec.RemoteAt) || (e.Trigger != "nudge" && e.Trigger != "nudge-fallback") {
			continue
		}
		var status, version, detail, failure string
		switch e.Msg {
		case "unattended_update_done":
			version = nudgeVersion(e.Installed)
			if version == "" {
				continue
			}
			status = "installed"
		case "unattended_skipped":
			status = "skipped"
			detail = nudgeDetail(e.Reason)
			if detail == "current" {
				status = "current"
			}
		case "unattended_check_failed", "unattended_lock_failed", "unattended_preflight_failed", "unattended_install_failed", "unattended_hygiene_failed", "unattended_pending_drain_failed", "unattended_check_retry_gave_up":
			status = "failed"
			failure = e.Reason
			if _, ok := nudgeFailureLabels[failure]; !ok {
				failure = nudgeFailureCode(e.Err)
			}
		case "unattended_check_retry_scheduled":
			status = "retrying"
			detail = nudgeDetail(e.Reason)
		case "unattended_update_start":
			if rec.Outcome == "retrying" {
				continue
			}
			status = "running"
		default:
			continue
		}
		rec.Outcome, rec.RemoteOutcome, rec.OK = status, status, status != "failed"
		rec.RemoteVersion, rec.RemoteDetail, rec.Error = version, detail, nudgeFailureLabels[failure]
		rec.RemoteAt = e.At.UTC()
		event = nudgeEvent{At: rec.RemoteAt, RunID: rec.RunID, Trigger: e.Trigger, Msg: e.Msg, Installed: version, Reason: detail}
		if failure != "" {
			event.Reason = failure
		}
		if isTerminalRemoteOutcome(status) {
			break
		}
	}
	return rec, event
}

// LoadRemoteNudges returns every remote's latest nudge outcome, sorted by
// remote. A missing or unreadable file is no records.
func LoadRemoteNudges() []RemoteNudgeRecord {
	f := readRemoteNudgeFile(RemoteNudgesPath())
	out := make([]RemoteNudgeRecord, 0, len(f.Remotes))
	for _, rec := range f.Remotes {
		rec.RunID = "" // Private correlation data is not part of --check --json.
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Remote < out[j].Remote })
	return out
}

func writeRemoteNudgeFile(path string, f remoteNudgeFile) error {
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return writeFileDurable(path, append(data, '\n'), 0o600)
}

func readRemoteNudgeFile(path string) remoteNudgeFile {
	var f remoteNudgeFile
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &f)
	}
	if f.Remotes == nil {
		f.Remotes = map[string]RemoteNudgeRecord{}
	}
	for name, rec := range f.Remotes {
		f.Remotes[name] = rec.sanitized()
	}
	return f
}

// Public returns a display-safe copy without the private launch identity.
func (rec RemoteNudgeRecord) Public() RemoteNudgeRecord {
	rec.RunID = ""
	return rec.sanitized()
}

func (rec RemoteNudgeRecord) sanitized() RemoteNudgeRecord {
	rec.Error = nudgeError(rec.Error)
	rec.RemoteVersion = nudgeVersion(rec.RemoteVersion)
	rec.RemoteDetail = nudgeDetail(rec.RemoteDetail)
	switch rec.Outcome {
	case "nudged", "fallback", "installed", "current", "skipped", "failed", "retrying", "running":
	default:
		rec.Outcome = "failed"
		rec.OK = false
	}
	if rec.RemoteOutcome != rec.Outcome {
		rec.RemoteOutcome = ""
	}
	return rec
}
