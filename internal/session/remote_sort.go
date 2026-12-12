package session

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// Sorting remote session rows by the same within-group mode the local tree
// uses.
//
// Remote rows are RemoteSessionInfo values fetched over SSH, not Instances, so
// they cannot be sorted by SortInstancesByActionable. They carry the same
// three facts the comparator needs, though — status, CreatedAt and
// WaitingSince/LastActivityAt (see docs in ssh.go) — so one mode switch orders
// local and remote rows alike. A remote too old to send a timestamp degrades
// like any other unknown: it sorts after the rows whose time is known, never
// into the past.
//
// The manual overlay (ui.remoteOrder) is the "creation" mode for remote rows:
// it replays the order the user arranged with K/J, and it is applied by the
// caller only while the mode is `creation`. Any other mode replaces it — the
// row order is then a property of the data, not of the overlay.

// remoteTimestamp parses one of a remote row's RFC3339 timestamps. ok is false
// when the field is absent, unparseable (an older remote), or the zero instant
// ("0001-01-01T00:00:00Z", which older rows carry for "never"): callers treat
// all three as "unknown" rather than as "the oldest possible time".
func remoteTimestamp(raw string) (time.Time, bool) {
	if raw == "" {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil || parsed.IsZero() {
		return time.Time{}, false
	}
	return parsed, true
}

// remoteStartedAt is when the remote session was created (zero when unknown).
func remoteStartedAt(r RemoteSessionInfo) time.Time {
	if t, ok := remoteTimestamp(r.CreatedAt); ok {
		return t
	}
	return time.Time{}
}

// remoteAttentionSince is the remote twin of attentionSince: the session's
// last real activity, with its creation time as the last resort.
//
// It deliberately does not prefer WaitingSince even for a waiting row. Local
// rows are ranked on last activity too, because the tmux waiting stamp is
// reset on every unacknowledged refresh — one clock for both sides keeps a
// remote row and its local twin in the same order.
func remoteAttentionSince(r RemoteSessionInfo) (time.Time, bool) {
	if t, ok := r.LastActivity(); ok && !t.IsZero() {
		return t, true
	}
	if t, ok := remoteTimestamp(r.CreatedAt); ok {
		return t, true
	}
	return time.Time{}, false
}

// SortRemoteSessionInfos orders infos in place for the active group sort mode.
// In `creation` mode it does nothing: the caller's order is the remote's own
// listing order, and the manual overlay is applied on top of it.
func SortRemoteSessionInfos(infos []RemoteSessionInfo) {
	mode := currentGroupSortMode()
	if mode == GroupSortCreation || len(infos) < 2 {
		return
	}

	type key struct {
		tier     int
		at       time.Time
		atKnown  bool
		access   time.Time
		accKnown bool
		started  time.Time
		title    string
	}
	type row struct {
		info RemoteSessionInfo
		key  key
	}
	// The tier function follows the active mode: attention ranks idle above
	// running, actionable (issue #857) ranks running above idle. Reusing one
	// function for both made a remote row disagree with its local twin.
	tierOf := attentionPriority
	if mode == GroupSortActionable {
		tierOf = actionablePriority
	}
	rows := make([]row, len(infos))
	for i := range infos {
		k := key{
			tier:  tierOf(Status(infos[i].Status)),
			title: strings.ToLower(infos[i].Title),
		}
		k.at, k.atKnown = remoteAttentionSince(infos[i])
		k.access, k.accKnown = infos[i].LastAccess()
		k.started = remoteStartedAt(infos[i])
		rows[i] = row{info: infos[i], key: k}
	}

	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i].key, rows[j].key
		switch mode {
		case GroupSortAlphabetical:
			if a.title != b.title {
				return a.title < b.title
			}
		case GroupSortActionable:
			// Same keys as the local comparator (#857): status tier, then the
			// attach time, most recent first. Attach and activity are different
			// facts — attaching to a quiet session is a peek, not activity —
			// and each remote row now carries its own last_accessed_at.
			if a.tier != b.tier {
				return a.tier < b.tier
			}
			if a.accKnown != b.accKnown {
				return a.accKnown
			}
			if a.accKnown && !a.access.Equal(b.access) {
				return a.access.After(b.access)
			}
		case GroupSortAttention:
			if a.tier != b.tier {
				return a.tier < b.tier
			}
			// Running/starting rows hold their position (tier 3): their clock
			// advances constantly and they are not waiting on anyone.
			if a.tier == 3 || a.tier == 5 {
				return false // stable sort keeps the remote's stored order
			}
			if a.atKnown != b.atKnown {
				return a.atKnown
			}
			if a.atKnown && !a.at.Equal(b.at) {
				return a.at.Before(b.at) // longest waiting first
			}
		case GroupSortStarted:
			if !a.started.IsZero() && !b.started.IsZero() && !a.started.Equal(b.started) {
				return a.started.After(b.started) // newest started first
			}
			if a.started.IsZero() != b.started.IsZero() {
				return !a.started.IsZero() // a known start outranks an unknown one
			}
		}
		// Deterministic tie-break: title, then ID. Without it two rows with the
		// same key would keep the remote's fetch order, which changes between
		// polls and would make the list jitter.
		if a.title != b.title {
			return a.title < b.title
		}
		return rows[i].info.ID < rows[j].info.ID
	})

	for i := range rows {
		infos[i] = rows[i].info
	}
}

// RemoteDisplayOrder returns the order for one visible remote group. A poll
// can change the input sequence, so compare structural facts in ID order.
// The UI applies these IDs to the latest rows, keeping their live status.
func RemoteDisplayOrder(remote, group string, infos []RemoteSessionInfo, indices []int) []string {
	if len(indices) < 2 {
		return nil
	}
	mode := currentGroupSortMode()
	now := time.Now()
	key := displayGroupKey{remote: remote, path: group}
	var signature strings.Builder
	signature.WriteString(mode)
	byID := slices.Clone(indices)
	sort.Slice(byID, func(i, j int) bool { return infos[byID[i]].ID < infos[byID[j]].ID })
	key.bucket = infos[byID[0]].ID
	for _, idx := range byID {
		r := &infos[idx]
		fmt.Fprintf(&signature, "|%q:%q:%q:%q", r.ID, r.Title, r.CreatedAt, r.ParentSessionID)
	}
	if ids := heldDisplayIDs(key, signature.String(), now); ids != nil {
		return ids
	}
	rows := make([]RemoteSessionInfo, len(indices))
	for i, idx := range indices {
		rows[i] = infos[idx]
	}
	SortRemoteSessionInfos(rows)
	ids := make([]string, len(rows))
	for i := range rows {
		ids[i] = rows[i].ID
	}
	rememberDisplayIDs(key, signature.String(), now, ids)
	return ids
}
