package session

import (
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// IsClaudeInstance reports whether the state DB stores the instance as a
// Claude-compatible tool. False when unknown or unreadable. The DB is opened
// read-only and is never created. The hook handler uses it to refuse another
// agent's payload shape the inbox, and to withhold the DSP allow from a hook
// it cannot prove to be the instance's own Claude (issue #3617).
func IsClaudeInstance(instanceID string) bool {
	if strings.TrimSpace(instanceID) == "" {
		return false
	}
	path, err := GetDBPathForProfile(GetEffectiveProfile(""))
	if err != nil {
		return false
	}
	db, err := statedb.OpenReadOnlyNoCreate(path)
	if err != nil {
		return false
	}
	defer func() { _ = db.Close() }()
	row, err := db.LoadInstanceByID(instanceID)
	return err == nil && row != nil && IsClaudeCompatible(row.Tool)
}
