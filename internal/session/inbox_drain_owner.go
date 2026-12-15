package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// Issue #3617: a headless `claude -p` started inside a parent's pane (a Bash
// tool call, a plugin, a hook) inherits AGENTDECK_INSTANCE_ID, so its
// UserPromptSubmit and Stop hooks ran the parent's inbox and ledger drains
// and took the parent's records as their own context. The foreign-session
// guards in Instance.UpdateHookStatus (#1729, candidate_has_no_conversation_data)
// protect status and binding only, and run later in the TUI or daemon.
//
// The hook handler now asks, before any drain, whether the hook's Claude
// session id owns the instance's inbox. The owner is kept in a sidecar,
// <hooks>/<id>.drainsid, so the common case costs one small file read:
//
//   - the hook's id equals the owner                  -> drain
//   - the hook's id equals the instance's bound
//     claude_session_id in the state DB              -> drain, owner := id
//     (covers a restart, a /resume and every rebind the daemon accepts)
//   - no owner and no bound id (an unbound instance)  -> drain, owner := id
//     (behaviour unchanged: there is nothing to compare against; the
//     pane's own Claude fires SessionStart before it can start any child)
//   - anything else                                    -> no drain
//
// A refused hook consumes nothing: the records stay queued for the owner.
// A /clear in the parent starts a new id, and its SessionStart carries
// source "clear", which a headless child never sends: that hook hands the
// ownership to the new id at once (ClaimInboxDrainOnClear). SessionStart is
// async, so at worst the first prompt after /clear runs before the claim
// lands and misses one drain; the same turn's Stop, or the next prompt,
// drains everything, because nothing was consumed in between.

// InboxDrainOwnerSuffix names the sidecar holding the inbox owner's session id.
const InboxDrainOwnerSuffix = ".drainsid"

// maxInboxDrainOwnerBytes bounds the sidecar read: a Claude session id is 36
// bytes, anything longer is not one.
const maxInboxDrainOwnerBytes = 256

// InboxDrainOwnerPath returns the drain-owner sidecar path for one instance.
func InboxDrainOwnerPath(instanceID string) string {
	return filepath.Join(GetHooksDir(), filepath.Base(instanceID)+InboxDrainOwnerSuffix)
}

// ReadInboxDrainOwner returns the session id that owns the instance's inbox,
// or "" when none was recorded.
func ReadInboxDrainOwner(instanceID string) string {
	if strings.TrimSpace(instanceID) == "" {
		return ""
	}
	f, err := os.Open(InboxDrainOwnerPath(instanceID))
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, maxInboxDrainOwnerBytes+1)
	n, _ := f.Read(buf)
	if n > maxInboxDrainOwnerBytes {
		return ""
	}
	return strings.TrimSpace(string(buf[:n]))
}

// WriteInboxDrainOwner records sessionID as the owner of the instance's inbox.
func WriteInboxDrainOwner(instanceID, sessionID string) {
	instanceID, sessionID = strings.TrimSpace(instanceID), strings.TrimSpace(sessionID)
	if instanceID == "" || !validInboxOwnerSessionID(sessionID) {
		return
	}
	hooksDir := GetHooksDir()
	if err := os.MkdirAll(hooksDir, 0o700); err != nil {
		return
	}
	path := InboxDrainOwnerPath(instanceID)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(sessionID), 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

// validInboxOwnerSessionID accepts what may be stored as an owner: a short,
// printable, single-line token. The id comes from hook stdin, which is
// untrusted, and is only ever compared and written as file content.
func validInboxOwnerSessionID(id string) bool {
	if id == "" || len(id) > maxInboxDrainOwnerBytes {
		return false
	}
	for _, r := range id {
		if r <= ' ' || r == 0x7f {
			return false
		}
	}
	return true
}

// InboxDrainVerdict is AuthorizeInboxDrain's answer.
type InboxDrainVerdict struct {
	Allowed bool
	// Reason is a stable snake_case tag for logs and tests.
	Reason string
	// Owner is the id the hook was compared against ("" when unbound).
	Owner string
}

// boundClaudeSessionIDFn reads the instance's bound claude_session_id from the
// state DB. A test seam; a failed read is "" (no evidence).
var boundClaudeSessionIDFn = boundClaudeSessionIDFromDB

// AuthorizeInboxDrain reports whether a Claude hook carrying hookSessionID may
// drain the instance's inbox and ledger. headless (nil: no evidence) is the
// caller's process evidence, asked only when the id is not the owner's, that the hook was fired by a headless `claude -p` (the nearest
// Claude session record names entrypoint "sdk-cli"): it refuses a hook that
// is neither the owner nor the bound id even when the instance is unbound,
// and never refuses the owner itself.
//
// An empty hookSessionID is no evidence and is allowed, as before.
func AuthorizeInboxDrain(instanceID, hookSessionID string, headless func() bool) InboxDrainVerdict {
	sid := strings.TrimSpace(hookSessionID)
	if sid == "" || strings.TrimSpace(instanceID) == "" {
		return InboxDrainVerdict{Allowed: true, Reason: "no_session_id"}
	}
	if !validInboxOwnerSessionID(sid) {
		return InboxDrainVerdict{Allowed: false, Reason: "invalid_session_id"}
	}
	owner := ReadInboxDrainOwner(instanceID)
	if owner != "" && owner == sid {
		return InboxDrainVerdict{Allowed: true, Reason: "owner", Owner: owner}
	}
	bound := strings.TrimSpace(boundClaudeSessionIDFn(instanceID))
	if bound != "" && bound == sid {
		WriteInboxDrainOwner(instanceID, sid)
		return InboxDrainVerdict{Allowed: true, Reason: "bound", Owner: bound}
	}
	if headless != nil && headless() {
		return InboxDrainVerdict{Allowed: false, Reason: "headless_claude", Owner: firstNonEmpty(owner, bound)}
	}
	if owner == "" && bound == "" {
		WriteInboxDrainOwner(instanceID, sid)
		return InboxDrainVerdict{Allowed: true, Reason: "unbound"}
	}
	return InboxDrainVerdict{Allowed: false, Reason: "foreign_session_id", Owner: firstNonEmpty(owner, bound)}
}

// ClaimInboxDrainOnClear hands the inbox to the new session a /clear started
// in the instance's own Claude (SessionStart with source "clear"). headless
// refuses the claim: a `claude -p` never clears, so such a payload is not the
// pane's Claude.
func ClaimInboxDrainOnClear(instanceID, hookSessionID string, headless bool) bool {
	sid := strings.TrimSpace(hookSessionID)
	if headless || !validInboxOwnerSessionID(sid) {
		return false
	}
	WriteInboxDrainOwner(instanceID, sid)
	return true
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// boundClaudeSessionIDFromDB opens the effective profile's state DB read-only
// and returns tool_data.claude_session_id for the instance. Called only when
// the sidecar does not already name the hook's id.
func boundClaudeSessionIDFromDB(instanceID string) string {
	path, err := GetDBPathForProfile(GetEffectiveProfile(""))
	if err != nil {
		return ""
	}
	db, err := statedb.OpenReadOnlyNoCreate(path)
	if err != nil {
		return ""
	}
	defer func() { _ = db.Close() }()
	row, err := db.LoadInstanceByID(instanceID)
	if err != nil || row == nil || !IsClaudeCompatible(row.Tool) {
		return ""
	}
	var td struct {
		ClaudeSessionID string `json:"claude_session_id"`
	}
	if len(row.ToolData) == 0 || json.Unmarshal(row.ToolData, &td) != nil {
		return ""
	}
	return strings.TrimSpace(td.ClaudeSessionID)
}
