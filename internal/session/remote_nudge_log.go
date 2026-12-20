package session

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/termtext"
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

// RemoteNudgeOutcome is the parsed result of a remote's nudge run from its
// update.log audit trail.
type RemoteNudgeOutcome struct {
	// Status is installed | current | skipped | retrying | running | failed.
	Status           string    `json:"status"`
	OK               bool      `json:"ok"`
	InstalledVersion string    `json:"installed_version,omitempty"`
	Detail           string    `json:"detail,omitempty"`
	Error            string    `json:"error,omitempty"`
	At               time.Time `json:"at"`
}

// IsTerminal reports whether Status represents a finished remote nudge run
// (so subsequent controller polls need not re-read update.log).
func (o RemoteNudgeOutcome) IsTerminal() bool {
	return isTerminalRemoteOutcome(o.Status)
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
	// remoteUpdateLogClockSkew tolerates modest clock drift between the
	// controller and the remote when matching update.log entries to a nudge.
	remoteUpdateLogClockSkew = 2 * time.Minute
	// remoteNudgePollWindow bounds how long after a nudge the controller
	// keeps polling update.log for an unsettled remote outcome.
	remoteNudgePollWindow = 24 * time.Hour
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
		rec := RemoteNudgeRecord{Remote: r.Name, AskedVersion: asked, Outcome: nudgeOutcomeName(r.Outcome), At: at.UTC()}
		rec.OK = r.Outcome != NudgeOutcomeFailed && r.Err == nil
		if r.Err != nil {
			rec.Error = r.Err.Error()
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
	if isTerminalRemoteOutcome(rec.RemoteOutcome) {
		return RemoteNudgeRecord{}, false
	}
	switch rec.Outcome {
	case "nudged", "retrying", "running":
	default:
		return RemoteNudgeRecord{}, false
	}
	if !rec.At.IsZero() && now.Sub(rec.At) > remoteNudgePollWindow {
		return RemoteNudgeRecord{}, false
	}
	return rec, true
}

// RecordRemoteNudgeOutcome updates a remote's latest nudge record with the
// outcome observed from its update.log. Only applies if the stored record is
// still the same nudge pass (matching nudgeAt), so a slow poll never
// overwrites a newer nudge.
func RecordRemoteNudgeOutcome(name string, nudgeAt time.Time, outcome RemoteNudgeOutcome) (RemoteNudgeRecord, bool, error) {
	if outcome.Status == "" {
		return RemoteNudgeRecord{}, false, nil
	}
	path := RemoteNudgesPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return RemoteNudgeRecord{}, false, err
	}
	lock, err := AcquireConfigFileLockTimeout(path, remoteNudgeLockWait)
	if err != nil {
		return RemoteNudgeRecord{}, false, fmt.Errorf("lock %s: %w", filepath.Base(path), err)
	}
	defer lock.Release()
	f := readRemoteNudgeFile(path)
	rec, ok := f.Remotes[name]
	if !ok || !rec.At.Equal(nudgeAt.UTC()) {
		return RemoteNudgeRecord{}, false, nil
	}
	status := cleanRemoteLogField(outcome.Status, 32)
	if status == "" {
		return RemoteNudgeRecord{}, false, nil
	}
	rec.Outcome = status
	rec.RemoteOutcome = status
	rec.OK = outcome.OK
	rec.RemoteVersion = cleanRemoteLogField(outcome.InstalledVersion, 64)
	rec.RemoteDetail = cleanRemoteLogField(outcome.Detail, 256)
	if !outcome.At.IsZero() {
		rec.RemoteAt = outcome.At.UTC()
	}
	if !outcome.OK {
		rec.Error = cleanRemoteLogField(outcome.Error, 256)
		if rec.Error == "" {
			rec.Error = "remote update failed"
		}
	} else {
		rec.Error = ""
	}
	f.Remotes[name] = rec
	if err := writeRemoteNudgeFile(path, f); err != nil {
		return RemoteNudgeRecord{}, false, err
	}
	return rec, true, nil
}

// PollRemoteNudgeOutcome checks whether remote name has an unsettled nudge
// and, if so, reads the remote's update.log via fetcher and records the
// remote's own outcome in runtime/remote-nudges.json. Best-effort: returns
// (zero, false) if nothing is pending, the remote cannot be read, or no
// matching nudge log entry has landed yet.
func PollRemoteNudgeOutcome(ctx context.Context, name string, fetcher RemoteUpdateLogFetcher, now time.Time) (RemoteNudgeRecord, bool) {
	if fetcher == nil {
		return RemoteNudgeRecord{}, false
	}
	pending, ok := PendingRemoteNudge(name, now)
	if !ok {
		return RemoteNudgeRecord{}, false
	}
	data, err := fetcher.FetchUpdateLogTail(ctx)
	if err != nil || len(data) == 0 {
		return pending, false
	}
	outcome, found := ParseRemoteUpdateLogOutcome(data, pending.At)
	if !found {
		return pending, false
	}
	updated, saved, err := RecordRemoteNudgeOutcome(name, pending.At, outcome)
	if err != nil || !saved {
		return pending, false
	}
	return updated, true
}

// ParseRemoteUpdateLogOutcome inspects a bounded slice of JSON lines from a
// remote's update.log and returns the outcome of the latest nudge run at or
// after since (minus clock-skew tolerance). Malformed, truncated, or
// non-nudge lines are safely ignored.
func ParseRemoteUpdateLogOutcome(data []byte, since time.Time) (RemoteNudgeOutcome, bool) {
	if len(data) == 0 {
		return RemoteNudgeOutcome{}, false
	}
	if len(data) > maxRemoteUpdateLogBytes {
		data = data[len(data)-maxRemoteUpdateLogBytes:]
	}
	type auditLine struct {
		Time      string `json:"time"`
		Msg       string `json:"msg"`
		Trigger   string `json:"trigger"`
		PID       int    `json:"pid"`
		Err       string `json:"err"`
		Reason    string `json:"reason"`
		Installed string `json:"installed"`
		Latest    string `json:"latest"`
	}
	type parsedLine struct {
		at   time.Time
		line auditLine
	}

	var cutoff time.Time
	if !since.IsZero() {
		cutoff = since.Add(-remoteUpdateLogClockSkew)
	}

	var matched []parsedLine
	for _, raw := range bytes.Split(data, []byte{'\n'}) {
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 || raw[0] != '{' {
			continue
		}
		var entry auditLine
		if err := json.Unmarshal(raw, &entry); err != nil {
			continue
		}
		if entry.Trigger != "nudge" && entry.Trigger != "nudge-fallback" {
			continue
		}
		var ts time.Time
		if entry.Time != "" {
			if t, err := time.Parse(time.RFC3339Nano, entry.Time); err == nil {
				ts = t
			}
		}
		if !cutoff.IsZero() {
			if ts.IsZero() || ts.Before(cutoff) {
				continue
			}
		}
		matched = append(matched, parsedLine{at: ts, line: entry})
	}
	if len(matched) == 0 {
		return RemoteNudgeOutcome{}, false
	}

	targetPID := matched[len(matched)-1].line.PID
	var out RemoteNudgeOutcome
	have := false
	for _, m := range matched {
		if m.line.PID != targetPID {
			continue
		}
		e := m.line
		switch e.Msg {
		case "unattended_update_done":
			out = RemoteNudgeOutcome{
				Status:           "installed",
				OK:               true,
				InstalledVersion: cleanRemoteLogField(e.Installed, 64),
				At:               m.at,
			}
			have = true
		case "unattended_skipped":
			reason := cleanRemoteLogField(e.Reason, 256)
			status := "skipped"
			if reason == "current" {
				status = "current"
			}
			out = RemoteNudgeOutcome{
				Status: status,
				OK:     true,
				Detail: reason,
				At:     m.at,
			}
			have = true
		case "unattended_check_failed",
			"unattended_lock_failed",
			"unattended_preflight_failed",
			"unattended_install_failed",
			"unattended_hygiene_failed",
			"unattended_pending_drain_failed":
			errMsg := cleanRemoteLogField(e.Err, 256)
			if errMsg == "" {
				errMsg = cleanRemoteLogField(e.Msg, 64)
			}
			out = RemoteNudgeOutcome{
				Status: "failed",
				OK:     false,
				Error:  errMsg,
				At:     m.at,
			}
			have = true
		case "unattended_check_retry_gave_up":
			errMsg := "retry gave up"
			if r := cleanRemoteLogField(e.Reason, 64); r != "" {
				errMsg += " (" + r + ")"
			}
			out = RemoteNudgeOutcome{
				Status: "failed",
				OK:     false,
				Error:  errMsg,
				At:     m.at,
			}
			have = true
		case "unattended_check_retry_scheduled":
			detail := cleanRemoteLogField(e.Err, 256)
			if detail == "" {
				detail = cleanRemoteLogField(e.Reason, 64)
			}
			out = RemoteNudgeOutcome{
				Status: "retrying",
				OK:     true,
				Detail: detail,
				At:     m.at,
			}
			have = true
		case "unattended_update_start":
			if !have {
				out = RemoteNudgeOutcome{
					Status: "running",
					OK:     true,
					At:     m.at,
				}
				have = true
			}
		}
	}
	return out, have
}

func cleanRemoteLogField(s string, maxRunes int) string {
	s = strings.TrimSpace(termtext.CleanField(s))
	if maxRunes <= 0 || len(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes])
	}
	return s
}

// LoadRemoteNudges returns every remote's latest nudge outcome, sorted by
// remote. A missing or unreadable file is no records.
func LoadRemoteNudges() []RemoteNudgeRecord {
	f := readRemoteNudgeFile(RemoteNudgesPath())
	out := make([]RemoteNudgeRecord, 0, len(f.Remotes))
	for _, rec := range f.Remotes {
		// Error and remote-reported fields may quote a remote's own output;
		// sanitize before printing.
		rec.Error = termtext.CleanLines(rec.Error)
		rec.RemoteOutcome = cleanRemoteLogField(rec.RemoteOutcome, 32)
		rec.RemoteVersion = cleanRemoteLogField(rec.RemoteVersion, 64)
		rec.RemoteDetail = cleanRemoteLogField(rec.RemoteDetail, 256)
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
	return writeFileDurable(path, append(data, '\n'), 0o644)
}

func readRemoteNudgeFile(path string) remoteNudgeFile {
	var f remoteNudgeFile
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &f)
	}
	if f.Remotes == nil {
		f.Remotes = map[string]RemoteNudgeRecord{}
	}
	return f
}
