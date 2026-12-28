package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Issue #2348: a heartbeat is a new user turn on the conductor's long-lived
// session, so every delivered tick pays a cache read of the WHOLE conversation
// (the reporter measured ~885k tokens per request, 221M tokens a day). The old
// OS heartbeat sent the same "check everything, re-read the rules file" prompt
// every tick, whether or not anything had changed, so the cost tracked uptime.
//
// BuildHeartbeatTick makes a tick delta-only: it returns an empty message (the
// caller sends nothing, so the conversation is never touched) unless something
// actionable CHANGED since the last delivered tick, and it asks for the rules
// file to be re-read only when that file changed.

// heartbeatTickStateFile is written next to meta.json in the conductor's home.
const heartbeatTickStateFile = "heartbeat-tick.json"

// heartbeatTickPendingFile holds the state of the last printed tick until
// heartbeat.sh confirms its send with --commit-message. Issue #2944: the send
// itself drains the inbox, so the commit cannot rebuild the tick to recover
// that state; it must reuse what the printing call computed.
const heartbeatTickPendingFile = "heartbeat-tick.pending.json"

type heartbeatTickPending struct {
	MessageSHA256 string             `json:"message_sha256"`
	State         HeartbeatTickState `json:"state"`
}

// HeartbeatSessionView is the slice of a child session a tick looks at.
type HeartbeatSessionView struct {
	Title  string
	Status Status
	Path   string
}

// HeartbeatTickInput is everything one tick observes. Nothing in it grows with
// the conductor's conversation, which is what bounds the tick's size.
type HeartbeatTickInput struct {
	Name         string
	Sessions     []HeartbeatSessionView // the ones ConductorSupervision counts for it
	InboxPending int                    // undrained records in the conductor's inbox
	InboxDigest  string                 // distinguishes replacement records at the same count
	InboxError   bool                   // unreadable inbox must not silently suppress a tick
	RulesPath    string                 // resolved HEARTBEAT_RULES.md, "" if none
	RulesStamp   string                 // size+mtime of RulesPath, "" if none
}

// heartbeatListLimit bounds how many waiting (and how many errored) sessions a
// tick names. The counts and the fingerprint always cover all of them, so the
// limit never hides a change; conductor_bridge.py uses the same number.
const heartbeatListLimit = 20

// Escape only separators so ordinary persisted fingerprints stay compatible.
var heartbeatEscape = strings.NewReplacer("%", "%25", ";", "%3B", "|", "%7C")

func heartbeatBucket(entries []string) string {
	encoded := make([]string, len(entries))
	for i, entry := range entries {
		encoded[i] = heartbeatEscape.Replace(entry)
	}
	return strings.Join(encoded, ";")
}

// heartbeatList joins the sorted entries for the message. Past the limit the
// entries the last delivered tick did not have come first, so a tick always
// names what woke the conductor.
func heartbeatList(entries []string, prevBucket string) string {
	if len(entries) <= heartbeatListLimit {
		return strings.Join(entries, ", ")
	}
	previous := make(map[string]bool)
	for _, entry := range strings.Split(prevBucket, ";") {
		previous[entry] = true
	}
	ordered := make([]string, 0, len(entries))
	var known []string
	for _, e := range entries {
		if previous[heartbeatEscape.Replace(e)] {
			known = append(known, e)
		} else {
			ordered = append(ordered, e)
		}
	}
	ordered = append(ordered, known...)
	return fmt.Sprintf("%s and %d more (see `agent-deck session children`)",
		strings.Join(ordered[:heartbeatListLimit], ", "), len(entries)-heartbeatListLimit)
}

// HeartbeatTickState is what the previous delivered tick left behind.
type HeartbeatTickState struct {
	Fingerprint string `json:"fingerprint,omitempty"`
	RulesStamp  string `json:"rules_stamp,omitempty"`
}

// BuildHeartbeatTick returns the message to send ("" = skip this tick) and the
// state to persist. A tick is delivered only when there is something to act on
// (a waiting or errored session, or undrained inbox records) AND that set
// differs from the last delivered tick.
func BuildHeartbeatTick(in HeartbeatTickInput, prev HeartbeatTickState) (string, HeartbeatTickState) {
	var waiting, errored []string
	counts := map[Status]int{}
	for _, s := range in.Sessions {
		counts[s.Status]++
		entry := fmt.Sprintf("%s (project: %s)", s.Title, s.Path)
		switch s.Status {
		case StatusWaiting:
			waiting = append(waiting, entry)
		case StatusError:
			errored = append(errored, entry)
		}
	}
	sort.Strings(waiting)
	sort.Strings(errored)

	next := HeartbeatTickState{RulesStamp: prev.RulesStamp}
	if len(waiting) == 0 && len(errored) == 0 && in.InboxPending == 0 && !in.InboxError {
		// Nothing to act on. Forget the fingerprint so the same set is
		// delivered again if it comes back after being resolved.
		return "", next
	}

	next.Fingerprint = fmt.Sprintf("w=%s|e=%s|inbox=%d:%s",
		heartbeatBucket(waiting), heartbeatBucket(errored), in.InboxPending, in.InboxDigest)
	if !in.InboxError && next.Fingerprint == prev.Fingerprint {
		return "", next
	}

	prevWaiting, rest, _ := strings.Cut(strings.TrimPrefix(prev.Fingerprint, "w="), "|e=")
	prevErrors, _, _ := strings.Cut(rest, "|inbox=")
	parts := []string{fmt.Sprintf(
		"%s [%s] Status: %d waiting, %d running, %d idle, %d error, %d stopped.",
		ConductorBridgeHeartbeatPrefix, in.Name,
		counts[StatusWaiting], counts[StatusRunning], counts[StatusIdle],
		counts[StatusError], counts[StatusStopped])}
	if len(waiting) > 0 {
		parts = append(parts, "Waiting sessions: "+heartbeatList(waiting, prevWaiting)+".")
	}
	if len(errored) > 0 {
		parts = append(parts, "Error sessions: "+heartbeatList(errored, prevErrors)+".")
	}
	if in.InboxPending > 0 {
		parts = append(parts, fmt.Sprintf("Inbox: %d pending, run `agent-deck inbox drain self` first.", in.InboxPending))
	}
	if in.InboxError {
		parts = append(parts, "Inbox unreadable; inspect the conductor inbox before continuing.")
	}
	switch {
	case in.RulesPath != "" && in.RulesStamp != prev.RulesStamp:
		parts = append(parts, fmt.Sprintf("Read heartbeat rules from %s.", in.RulesPath))
		next.RulesStamp = in.RulesStamp
	case in.RulesPath != "":
		parts = append(parts, fmt.Sprintf("Heartbeat rules unchanged (%s); re-read only if not in context.", in.RulesPath))
	default:
		parts = append(parts, "Check if any need auto-response or user attention.")
	}
	return strings.Join(parts, " "), next
}

// HeartbeatRulesStamp identifies a rules file version without reading it.
func HeartbeatRulesStamp(path string) string {
	if path == "" {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano())
}

func heartbeatTickStatePath(name string) (string, error) {
	dir, err := ConductorNameDir(name)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, heartbeatTickStateFile), nil
}

// LoadHeartbeatTickState returns the zero state when none was saved yet or the
// file is unreadable, so a broken state file costs one extra tick, never a
// silenced heartbeat.
func LoadHeartbeatTickState(name string) HeartbeatTickState {
	var st HeartbeatTickState
	path, err := heartbeatTickStatePath(name)
	if err != nil {
		return st
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return st
	}
	_ = json.Unmarshal(data, &st)
	return st
}

// SaveHeartbeatTickState persists the state for the next tick.
func SaveHeartbeatTickState(name string, st HeartbeatTickState) error {
	path, err := heartbeatTickStatePath(name)
	if err != nil {
		return err
	}
	return writeHeartbeatJSON(path, st)
}

func heartbeatMessageSHA256(msg string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(msg)))
}

// SaveHeartbeatTickPending records the state a printed tick will leave behind
// once its send is confirmed by CommitHeartbeatTickPending.
func SaveHeartbeatTickPending(name, msg string, st HeartbeatTickState) error {
	path, err := heartbeatTickStatePath(name)
	if err != nil {
		return err
	}
	return writeHeartbeatJSON(filepath.Join(filepath.Dir(path), heartbeatTickPendingFile),
		heartbeatTickPending{MessageSHA256: heartbeatMessageSHA256(msg), State: st})
}

// CommitHeartbeatTickPending saves the pending state when msg is exactly the
// message the last printing tick produced. It reports false, saving nothing,
// when there is no pending tick or it belongs to a different message.
func CommitHeartbeatTickPending(name, msg string) (bool, error) {
	path, err := heartbeatTickStatePath(name)
	if err != nil {
		return false, err
	}
	pendingPath := filepath.Join(filepath.Dir(path), heartbeatTickPendingFile)
	data, err := os.ReadFile(pendingPath)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var p heartbeatTickPending
	if json.Unmarshal(data, &p) != nil || p.MessageSHA256 != heartbeatMessageSHA256(msg) {
		return false, nil
	}
	if err := SaveHeartbeatTickState(name, p.State); err != nil {
		return false, err
	}
	// A leftover pending file is harmless: it matches only this same message.
	_ = os.Remove(pendingPath)
	return true, nil
}

// writeHeartbeatJSON replaces path atomically. Each call writes its own temp
// file in the same directory, so two heartbeat-tick processes (a manual run
// racing the timer) never rename each other's half-written file.
func writeHeartbeatJSON(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("creating temp file for %s: %w", path, err)
	}
	tmp := f.Name()
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("writing %s: %w", path, err)
	}
	return nil
}

// InboxSnapshot returns the pending count and content identity in one read.
// A record the session already read the result of (it is withdrawn at the
// next drain, inbox_result_read.go) is not pending; an unparseable line is.
func InboxSnapshot(sessionID string) (int, string, error) {
	data, err := os.ReadFile(InboxPathFor(sessionID))
	if os.IsNotExist(err) {
		return 0, "", nil
	}
	if err != nil {
		return 0, "", err
	}
	reads := loadResultReads(sessionID)
	count := 0
	h := sha256.New()
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var ev TransitionNotificationEvent
		if json.Unmarshal(line, &ev) == nil && reads.covers(ev) {
			continue
		}
		count++
		h.Write(line)
		h.Write([]byte{'\n'})
	}
	if count == 0 {
		return 0, "", nil
	}
	return count, fmt.Sprintf("%x", h.Sum(nil)), nil
}
