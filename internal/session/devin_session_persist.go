// Devin session-id persistence.
//
// Devin mints a native session id per conversation and records it in
// ~/.local/share/devin/cli/sessions.db (see devin_discovery.go). The id this
// instance's run created is captured after spawn (startDevinDetection) or at
// restart (devinResumeTarget) and resumed with `devin --resume <id>`.
//
// The id lives in the tool_data extras zone (key devin_session_id), so no
// schema change is needed and older binaries carry it forward untouched —
// the same slot hermes_session_id uses.
package session

import (
	"encoding/json"
	"errors"
	"log/slog"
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
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return td
	}
	m := map[string]json.RawMessage{}
	if len(td) > 0 {
		_ = json.Unmarshal(td, &m)
	}
	raw, err := json.Marshal(sessionID)
	if err != nil {
		return td
	}
	m[toolDataDevinSessionIDKey] = raw
	out, err := json.Marshal(m)
	if err != nil {
		return td
	}
	return out
}

// WriteDevinDetectedAtToToolData merges the detection timestamp into
// tool_data under devin_detected_at (unix seconds). A zero time omits the
// key, same omission/carried-forward rule as the id.
func WriteDevinDetectedAtToToolData(td json.RawMessage, at time.Time) json.RawMessage {
	if at.IsZero() {
		return td
	}
	m := map[string]json.RawMessage{}
	if len(td) > 0 {
		_ = json.Unmarshal(td, &m)
	}
	raw, err := json.Marshal(at.Unix())
	if err != nil {
		return td
	}
	m["devin_detected_at"] = raw
	out, err := json.Marshal(m)
	if err != nil {
		return td
	}
	return out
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

// persistDevinSessionBinding writes the binding straight to the owning
// statedb, mirroring persistHermesSessionBinding. Needed on two paths: the
// async detection binds in memory only, so an immediate targeted write keeps
// a crash between detection and the next full save from losing the id; and
// RestartFresh clears the binding, where an omission-write would be
// resurrected by MergeToolDataExtras carrying the old extras key forward —
// the write must land an explicit empty value instead.
func (i *Instance) persistDevinSessionBinding(sessionID string) {
	now := time.Now()
	err := i.withOwningStateDB(func(db *statedb.StateDB) error {
		return db.WriteDevinSessionBinding(i.ID, sessionID, now)
	})
	if errors.Is(err, errNoStateDB) {
		return
	}
	if err != nil {
		sessionLog.Warn("devin_session_bind_persist_failed",
			slog.String("instance_id", i.ID),
			slog.String("new_id", sessionID),
			slog.String("error", err.Error()))
	}
}
