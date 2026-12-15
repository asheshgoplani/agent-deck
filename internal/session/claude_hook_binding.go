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
	if strings.TrimSpace(instanceID) == "" {
		return ""
	}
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
