package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

const toolDataKimiSessionIDKey = "kimi_session_id"
const kimiOwnedSessionSuffix = ".kimi-session"

var kimiSessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func normalizeKimiSessionID(sessionID string) (string, bool) {
	sessionID = strings.TrimSpace(sessionID)
	return sessionID, kimiSessionIDPattern.MatchString(sessionID)
}

type kimiOwnedSession struct {
	ID  string `json:"id"`
	Cwd string `json:"cwd,omitempty"`
	At  int64  `json:"at"`
}

func WriteKimiOwnedSessionID(instanceID, sessionID, cwd string, cwdRoots []string) error {
	if !hermesHookInstanceIDPattern.MatchString(instanceID) || strings.Contains(instanceID, "..") {
		return fmt.Errorf("invalid instance id %q", instanceID)
	}
	sessionID, ok := normalizeKimiSessionID(sessionID)
	if !ok {
		return fmt.Errorf("invalid Kimi session id %q", sessionID)
	}
	cwd = strings.TrimSpace(cwd)
	if cwd != "" && len(cwdRoots) > 0 && !pathUnderAny(cwd, cwdRoots) {
		return nil
	}
	path := filepath.Join(hermesHookScope(instanceID, false), instanceID+kimiOwnedSessionSuffix)
	if current, ok := readKimiOwnedSession(path); ok && current.ID == sessionID && current.Cwd == cwd {
		return nil
	}
	return atomicHermesJSON(path, kimiOwnedSession{ID: sessionID, Cwd: cwd, At: time.Now().UnixNano()})
}

func readKimiOwnedSession(path string) (kimiOwnedSession, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return kimiOwnedSession{}, false
	}
	var record kimiOwnedSession
	if json.Unmarshal(data, &record) != nil {
		return kimiOwnedSession{}, false
	}
	id, ok := normalizeKimiSessionID(record.ID)
	record.ID = id
	return record, ok
}

func (i *Instance) kimiOwnedSession() (kimiOwnedSession, bool) {
	if !hermesHookInstanceIDPattern.MatchString(i.ID) || strings.Contains(i.ID, "..") {
		return kimiOwnedSession{}, false
	}
	sandboxed := i.IsSandboxed()
	for _, dir := range []string{hermesHookScope(i.ID, sandboxed), hermesHookScope(i.ID, !sandboxed)} {
		if record, ok := readKimiOwnedSession(filepath.Join(dir, i.ID+kimiOwnedSessionSuffix)); ok {
			if i.hermesHookCwdIsForeign(record.Cwd) {
				sessionLog.Warn("kimi_owned_session_cwd_foreign", slog.String("instance_id", i.ID), slog.String("candidate", record.ID))
				continue
			}
			return record, true
		}
	}
	return kimiOwnedSession{}, false
}

func (i *Instance) prepareKimiResume() {
	record, ok := i.kimiOwnedSession()
	if !ok {
		return
	}
	at := time.Unix(0, record.At).UTC()
	i.mu.Lock()
	if i.KimiSessionID != "" && i.KimiSessionID != record.ID && !at.After(i.kimiBoundAt) {
		i.mu.Unlock()
		return
	}
	changed := i.KimiSessionID != record.ID || !i.kimiBoundAt.Equal(at)
	i.KimiSessionID = record.ID
	i.kimiBoundAt = at
	i.mu.Unlock()
	if changed {
		i.persistKimiSessionBinding(record.ID, at)
	}
}

func (i *Instance) clearKimiOwnedSessionID() {
	if !hermesHookInstanceIDPattern.MatchString(i.ID) || strings.Contains(i.ID, "..") {
		return
	}
	for _, dir := range []string{hermesHookScope(i.ID, false), hermesHookScope(i.ID, true)} {
		_ = os.Remove(filepath.Join(dir, i.ID+kimiOwnedSessionSuffix))
	}
}

func WriteKimiSessionIDToToolData(td json.RawMessage, sessionID string) json.RawMessage {
	if _, ok := normalizeKimiSessionID(sessionID); !ok {
		return td
	}
	return editToolData(td, func(m toolDataFields) bool { return applyKimiSessionID(m, sessionID) })
}

func applyKimiSessionID(m toolDataFields, sessionID string) bool {
	sessionID, ok := normalizeKimiSessionID(sessionID)
	if !ok {
		return false
	}
	raw, err := json.Marshal(sessionID)
	if err != nil {
		return false
	}
	m[toolDataKimiSessionIDKey] = raw
	return true
}

func ReadKimiSessionIDFromToolData(td json.RawMessage) string {
	if len(td) == 0 {
		return ""
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(td, &m); err != nil {
		return ""
	}
	var id string
	if err := json.Unmarshal(m[toolDataKimiSessionIDKey], &id); err != nil {
		return ""
	}
	id, ok := normalizeKimiSessionID(id)
	if !ok {
		return ""
	}
	return id
}

func ReadKimiDetectedAtFromToolData(td json.RawMessage) time.Time {
	if len(td) == 0 {
		return time.Time{}
	}
	var blob struct {
		At int64 `json:"kimi_detected_at"`
	}
	if json.Unmarshal(td, &blob) != nil || blob.At == 0 {
		return time.Time{}
	}
	return time.Unix(blob.At, 0).UTC()
}

func (i *Instance) persistKimiSessionBinding(sessionID string, detectedAt time.Time) {
	err := i.withOwningStateDB(func(db *statedb.StateDB) error {
		return db.WriteKimiSessionBinding(i.ID, sessionID, detectedAt)
	})
	if errors.Is(err, errNoStateDB) {
		return
	}
	if err != nil {
		sessionLog.Warn("kimi_session_bind_persist_failed",
			slog.String("instance_id", i.ID),
			slog.String("new_id", sessionID),
			slog.String("error", err.Error()))
	}
}

// bindKimiSessionFromHook binds only the managed process's SessionStart payload.
// Caller holds i.mu.
func (i *Instance) bindKimiSessionFromHook(sessionID, hookSource, hookEvent, clientType, cwd string, at time.Time) bool {
	sessionID, ok := normalizeKimiSessionID(sessionID)
	if !ok || hookSource != "hook_payload" || hookEvent != "SessionStart" || clientType != "kimi_code_cli" {
		return true
	}
	if sessionID == i.KimiSessionID {
		if at.After(i.kimiBoundAt) {
			i.kimiBoundAt = at
			i.persistKimiSessionBinding(sessionID, at)
		}
		return true
	}
	if i.hermesHookCwdIsForeign(cwd) {
		_ = WriteSessionIDLifecycleEvent(SessionIDLifecycleEvent{
			InstanceID: i.ID, Tool: i.Tool, Action: "reject",
			Source: hookSource, OldID: i.KimiSessionID, Candidate: sessionID,
			HookEvent: hookEvent, Reason: "candidate_cwd_outside_instance_paths",
		})
		return false
	}
	if i.KimiSessionID != "" && at.Before(i.kimiBoundAt) {
		return true
	}
	action := "bind"
	if i.KimiSessionID != "" {
		action = "rebind"
	}
	_ = WriteSessionIDLifecycleEvent(SessionIDLifecycleEvent{
		InstanceID: i.ID, Tool: i.Tool, Action: action,
		Source: hookSource, OldID: i.KimiSessionID, NewID: sessionID,
		HookEvent: hookEvent,
	})
	i.KimiSessionID = sessionID
	i.kimiBoundAt = at
	i.persistKimiSessionBinding(sessionID, at)
	return true
}
