package session

import (
	"encoding/json"
	"strings"
)

// Issue #3639: a fork records the session it was forked from, so the TUI can
// show "fork of <origin>" and highlight the origin row, and `session show
// --json` / `list --json` can expose the link. The fork stays where forks go
// today: ForkedFrom is a label, never a tree parent, so grouping, sorting,
// filtering and comms routing are unchanged.
//
// The id is set once, at fork time, and never cleared: the title is resolved
// live by id wherever it is shown, so a rename of the origin follows and a
// deleted origin reads as "(deleted)". It lives in the tool_data extras zone
// (no SQL column, no migration): rows written before #3639, and every
// session that was not forked, read as "".

const toolDataForkedFromKey = "forked_from"

// markForkOf records source as the session forked was forked from.
func markForkOf(forked, source *Instance) {
	if forked == nil || source == nil || forked.ID == source.ID {
		return
	}
	forked.ForkedFrom = strings.TrimSpace(source.ID)
}

// applyForkedFrom records forked_from in the blob. The link is never
// cleared, so an empty value omits the key and MergeToolDataExtras carries a
// stored value forward (a save from a copy that never loaded it cannot erase
// it).
func applyForkedFrom(m toolDataFields, value string) bool {
	return applyToolDataString(m, toolDataForkedFromKey, strings.TrimSpace(value))
}

// ReadForkedFromFromToolData returns forked_from, or "" for missing,
// malformed or legacy rows.
func ReadForkedFromFromToolData(td json.RawMessage) string {
	if len(td) == 0 {
		return ""
	}
	var blob struct {
		ForkedFrom string `json:"forked_from"`
	}
	_ = json.Unmarshal(td, &blob)
	return strings.TrimSpace(blob.ForkedFrom)
}
