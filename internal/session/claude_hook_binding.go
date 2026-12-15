package session

import (
	"encoding/json"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// BoundClaudeSessionID returns the claude_session_id the state DB binds to
// the instance, or "" when the instance is unknown, is not a Claude-compatible
// tool, or the DB cannot be read. The DB is opened read-only and is never
// created. The hook handler uses it as the fallback proof that a hook comes
// from the instance's own Claude conversation (issue #3617).
func BoundClaudeSessionID(instanceID string) string {
	claude, sid := claudeHookBinding(instanceID)
	if !claude {
		return ""
	}
	return sid
}

// IsClaudeInstance reports whether the state DB stores the instance as a
// Claude-compatible tool. False when unknown or unreadable. The hook handler
// uses it to refuse another agent's payload shape the inbox (issue #3617).
func IsClaudeInstance(instanceID string) bool {
	claude, _ := claudeHookBinding(instanceID)
	return claude
}

func claudeHookBinding(instanceID string) (claude bool, sessionID string) {
	if strings.TrimSpace(instanceID) == "" {
		return false, ""
	}
	path, err := GetDBPathForProfile(GetEffectiveProfile(""))
	if err != nil {
		return false, ""
	}
	db, err := statedb.OpenReadOnlyNoCreate(path)
	if err != nil {
		return false, ""
	}
	defer func() { _ = db.Close() }()
	row, err := db.LoadInstanceByID(instanceID)
	if err != nil || row == nil || !IsClaudeCompatible(row.Tool) {
		return false, ""
	}
	var td struct {
		ClaudeSessionID string `json:"claude_session_id"`
	}
	if len(row.ToolData) == 0 || json.Unmarshal(row.ToolData, &td) != nil {
		return true, ""
	}
	return true, strings.TrimSpace(td.ClaudeSessionID)
}
