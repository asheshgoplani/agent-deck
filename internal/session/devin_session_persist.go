// Devin session-id persistence.
//
// Devin mints a native session id per conversation and records it in
// ~/.local/share/devin/cli/sessions.db (see devin_discovery.go). The id this
// instance's run created is captured after spawn (PostStartSync, the status
// pass) or at restart (devinResumeTarget) and resumed with
// `devin --resume <id>`.
//
// The id lives in the tool_data extras zone (key devin_session_id), so no
// schema change is needed and older binaries carry it forward untouched —
// the same slot hermes_session_id uses.
package session

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

const toolDataDevinSessionIDKey = "devin_session_id"

// WriteDevinSessionIDToToolData merges the entry's Devin session id into
// tool_data. An empty id omits the key: MergeToolDataExtras then keeps the
// value already on disk, so a writer that never observed the binding cannot
// wipe it.
func WriteDevinSessionIDToToolData(td json.RawMessage, sessionID string) json.RawMessage {
	if strings.TrimSpace(sessionID) == "" {
		return td
	}
	return editToolData(td, func(m toolDataFields) bool { return applyDevinSessionID(m, sessionID) })
}

func applyDevinSessionID(m toolDataFields, sessionID string) bool {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return false
	}
	raw, err := json.Marshal(sessionID)
	if err != nil {
		return false
	}
	m[toolDataDevinSessionIDKey] = raw
	return true
}

// WriteDevinDetectedAtToToolData merges the detection timestamp into
// tool_data under devin_detected_at (unix seconds). A zero time omits the
// key, same omission/carried-forward rule as the id.
func WriteDevinDetectedAtToToolData(td json.RawMessage, at time.Time) json.RawMessage {
	if at.IsZero() {
		return td
	}
	return editToolData(td, func(m toolDataFields) bool { return applyDevinDetectedAt(m, at) })
}

func applyDevinDetectedAt(m toolDataFields, at time.Time) bool {
	if at.IsZero() {
		return false
	}
	raw, err := json.Marshal(at.Unix())
	if err != nil {
		return false
	}
	m["devin_detected_at"] = raw
	return true
}

// ReadDevinSessionIDFromToolData returns the recorded Devin session id, or ""
// for rows that never recorded one.
func ReadDevinSessionIDFromToolData(td json.RawMessage) string {
	if len(td) == 0 {
		return ""
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(td, &m); err != nil {
		return ""
	}
	var id string
	if err := json.Unmarshal(m[toolDataDevinSessionIDKey], &id); err != nil {
		return ""
	}
	return strings.TrimSpace(id)
}

// ReadDevinDetectedAtFromToolData returns when the binding was recorded, or
// zero.
func ReadDevinDetectedAtFromToolData(td json.RawMessage) time.Time {
	if len(td) == 0 {
		return time.Time{}
	}
	var blob struct {
		At int64 `json:"devin_detected_at"`
	}
	if json.Unmarshal(td, &blob) != nil || blob.At == 0 {
		return time.Time{}
	}
	return time.Unix(blob.At, 0).UTC()
}

// persistDevinSessionCleared writes an explicit empty binding straight to
// the owning statedb for RestartFresh. An omission-write would be resurrected
// by MergeToolDataExtras carrying the old extras key forward, so the clear
// must land an explicit empty value, and its failure is returned: the fresh
// restart must not report success while the discarded id is still stored.
// (Bindings are written by statedb.ClaimDevinSessionBinding.)
func (i *Instance) persistDevinSessionCleared() error {
	err := i.withOwningStateDB(func(db *statedb.StateDB) error {
		return db.WriteDevinSessionBinding(i.ID, "", time.Now())
	})
	if errors.Is(err, errNoStateDB) {
		return nil
	}
	return err
}
