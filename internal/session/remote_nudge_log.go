package session

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
// controller's next poll also reads a bounded tail of the remote's own
// update.log and updates the record with the remote's actual outcome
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

// RemoteUpdateLogFetcher reads a bounded tail of a remote's update.log.
// *SSHRunner satisfies it; tests substitute a stub.
type RemoteUpdateLogFetcher interface {
	FetchUpdateLogTail(ctx context.Context) ([]byte, error)
}

type remoteNudgeFile struct {
	Remotes map[string]RemoteNudgeRecord `json:"remotes"`
}

const (
	// remoteNudgeLockWait bounds how long a recorder waits for another one.
	remoteNudgeLockWait = 5 * time.Second
	// maxRemoteUpdateLogBytes caps how much of a remote's update.log the
	// controller reads and parses (64 KiB).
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
	data, err := fetcher.FetchUpdateLogTail(ctx)
	if err != nil || len(data) > maxRemoteUpdateLogBytes {
		return pending, false
	}
	next, found := parseNudgeLog(data, pending)
	if !found {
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
	switch {
	case raw == "":
		return ""
	case strings.Contains(raw, "rate limit"):
		return "GitHub API rate limit exceeded"
	case strings.Contains(raw, "Operation timed out") || raw == "context deadline exceeded":
		return "Operation timed out"
	case raw == "exit status 1":
		return "exit status 1"
	default:
		return "remote update failed"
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

// Parse only events bearing the random identity of this SSH launch.
// Old hosts that don't echo it keep their launch status. PID reuse, clock
// drift and interleaved timer or nudge runs cannot select another run.
func parseNudgeLog(data []byte, rec RemoteNudgeRecord) (RemoteNudgeRecord, bool) {
	found := false
	for raw := range bytes.SplitSeq(data, []byte{'\n'}) {
		var e struct {
			At                                   time.Time `json:"time"`
			RunID                                string    `json:"run_id"`
			Msg, Trigger, Installed, Reason, Err string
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
			failure = nudgeError(e.Err)
			if failure == "" {
				failure = "remote update failed"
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
		rec.RemoteVersion, rec.RemoteDetail, rec.Error = version, detail, failure
		rec.RemoteAt = e.At.UTC()
		found = true
		if isTerminalRemoteOutcome(status) {
			break
		}
	}
	return rec, found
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
