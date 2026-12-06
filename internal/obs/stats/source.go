package stats

import (
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Querier is the read side of *sql.DB, *sql.Tx and *sql.Conn. Every query
// here is a fixed string; nothing a user types reaches SQL text.
type Querier interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

// tableColumns returns the columns of table, or nil when it does not exist.
// table is always a literal from this package.
func tableColumns(q Querier, table string) (map[string]bool, error) {
	rows, err := q.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return nil, fmt.Errorf("reading columns of %s: %w", table, err)
	}
	defer rows.Close()
	var cols map[string]bool
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("reading columns of %s: %w", table, err)
		}
		if cols == nil {
			cols = map[string]bool{}
		}
		cols[strings.ToLower(name)] = true
	}
	return cols, rows.Err()
}

// instanceRow is one instances row with the columns stats reads.
type instanceRow struct {
	id, title, tool, group, account, status, branch, description, project string
	createdAt, lastAccessed, lastSentAt, archivedAt                       int64
}

// instanceColumns are read when present; an older state.db that lacks one
// reads its default instead of failing.
var instanceColumns = []struct{ name, fallback string }{
	{"id", "''"},
	{"title", "''"},
	{"tool", "''"},
	{"group_path", "''"},
	{"account", "''"},
	{"status", "''"},
	{"worktree_branch", "''"},
	{"auto_name_description", "''"},
	{"project_path", "''"},
	{"created_at", "0"},
	{"last_accessed", "0"},
	{"last_sent_at", "0"},
	{"archived_at", "0"},
}

func readInstances(q Querier, includeArchived bool) ([]instanceRow, error) {
	cols, err := tableColumns(q, "instances")
	if err != nil {
		return nil, err
	}
	if cols == nil {
		return nil, nil
	}
	sel := make([]string, len(instanceColumns))
	for i, c := range instanceColumns {
		if cols[c.name] {
			sel[i] = "COALESCE(" + c.name + ", " + c.fallback + ")"
		} else {
			sel[i] = c.fallback
		}
	}
	query := "SELECT " + strings.Join(sel, ", ") + " FROM instances"
	if !includeArchived && cols["archived_at"] {
		query += " WHERE archived_at = 0"
	}
	rows, err := q.Query(query)
	if err != nil {
		return nil, fmt.Errorf("reading instances: %w", err)
	}
	defer rows.Close()
	var out []instanceRow
	for rows.Next() {
		var r instanceRow
		if err := rows.Scan(&r.id, &r.title, &r.tool, &r.group, &r.account, &r.status, &r.branch,
			&r.description, &r.project, &r.createdAt, &r.lastAccessed, &r.lastSentAt, &r.archivedAt); err != nil {
			return nil, fmt.Errorf("reading instances: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// readStatusChanges returns when each session's status last changed.
func readStatusChanges(q Querier) (map[string]time.Time, bool, error) {
	cols, err := tableColumns(q, "status_changes")
	if err != nil || cols == nil || !cols["id"] || !cols["changed_at"] {
		return nil, false, err
	}
	rows, err := q.Query(`SELECT id, changed_at FROM status_changes`)
	if err != nil {
		return nil, false, fmt.Errorf("reading status_changes: %w", err)
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var id string
		var v int64
		if err := rows.Scan(&id, &v); err != nil {
			return nil, false, fmt.Errorf("reading status_changes: %w", err)
		}
		out[id] = epochTime(v)
	}
	return out, true, rows.Err()
}

// readSubstates returns each session's last observed substate.
func readSubstates(q Querier) (map[string]string, bool, error) {
	cols, err := tableColumns(q, "session_substates")
	if err != nil || cols == nil || !cols["id"] || !cols["substate"] {
		return nil, false, err
	}
	rows, err := q.Query(`SELECT id, substate FROM session_substates WHERE substate != ''`)
	if err != nil {
		return nil, false, fmt.Errorf("reading session_substates: %w", err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, sub string
		if err := rows.Scan(&id, &sub); err != nil {
			return nil, false, fmt.Errorf("reading session_substates: %w", err)
		}
		out[id] = sub
	}
	return out, true, rows.Err()
}

// usageRow is one session's usage windows from cost_events.
type usageRow struct {
	today, last7 TokenWindow
}

// usageColumns are the cost_events columns readUsage sums. A table without
// one of them (an older or partial schema) leaves usage unavailable.
var usageColumns = []string{"session_id", "timestamp", "input_tokens", "output_tokens",
	"cache_read_tokens", "cache_write_tokens", "cost_microdollars"}

// readUsage sums cost_events per session for today and the last 7 days.
// cost_events timestamps are RFC3339 UTC strings (internal/costs), so the
// bounds are compared as strings in the same format, as the costs store
// does. The bool is false when the table is missing or lacks a column.
func readUsage(q Querier, dayStart, weekStart time.Time) (map[string]usageRow, bool, error) {
	cols, err := tableColumns(q, "cost_events")
	if err != nil || cols == nil {
		return nil, false, err
	}
	for _, c := range usageColumns {
		if !cols[c] {
			return nil, false, nil
		}
	}
	day := dayStart.UTC().Format(time.RFC3339)
	week := weekStart.UTC().Format(time.RFC3339)
	if day < week {
		day = week
	}
	rows, err := q.Query(`SELECT session_id,
			SUM(CASE WHEN timestamp >= ?1 THEN input_tokens ELSE 0 END),
			SUM(CASE WHEN timestamp >= ?1 THEN output_tokens ELSE 0 END),
			SUM(CASE WHEN timestamp >= ?1 THEN cache_read_tokens ELSE 0 END),
			SUM(CASE WHEN timestamp >= ?1 THEN cache_write_tokens ELSE 0 END),
			SUM(CASE WHEN timestamp >= ?1 THEN 1 ELSE 0 END),
			SUM(CASE WHEN timestamp >= ?1 THEN cost_microdollars ELSE 0 END),
			SUM(input_tokens), SUM(output_tokens), SUM(cache_read_tokens), SUM(cache_write_tokens),
			COUNT(*), SUM(cost_microdollars)
		FROM cost_events WHERE timestamp >= ?2 GROUP BY session_id`, day, week)
	if err != nil {
		return nil, false, fmt.Errorf("reading cost_events: %w", err)
	}
	defer rows.Close()
	usage := map[string]usageRow{}
	for rows.Next() {
		var id string
		var u usageRow
		if err := rows.Scan(&id,
			&u.today.Input, &u.today.Output, &u.today.CacheRead, &u.today.CacheWrite, &u.today.Events, &u.today.CostMicrodollars,
			&u.last7.Input, &u.last7.Output, &u.last7.CacheRead, &u.last7.CacheWrite, &u.last7.Events, &u.last7.CostMicrodollars); err != nil {
			return nil, false, fmt.Errorf("reading cost_events: %w", err)
		}
		usage[id] = u
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("reading cost_events: %w", err)
	}
	return usage, true, nil
}

// knownChunk bounds the bound parameters of one knownUsage query, well under
// SQLite's limit.
const knownChunk = 500

// knownUsage returns which of ids have any cost_events row at all, so a
// session whose events all predate the window reads as known zeros. Only
// the report's sessions are asked about, through the session_id index.
func knownUsage(q Querier, ids []string) (map[string]bool, error) {
	known := map[string]bool{}
	for len(ids) > 0 {
		n := min(len(ids), knownChunk)
		chunk := ids[:n]
		ids = ids[n:]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		marks := strings.TrimSuffix(strings.Repeat("?,", len(chunk)), ",")
		//nolint:gosec // G202: only "?" placeholders are joined into the SQL text
		rows, err := q.Query(`SELECT DISTINCT session_id FROM cost_events WHERE session_id IN (`+marks+`)`, args...)
		if err != nil {
			return nil, fmt.Errorf("reading cost_events sessions: %w", err)
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, fmt.Errorf("reading cost_events sessions: %w", err)
			}
			known[id] = true
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, fmt.Errorf("reading cost_events sessions: %w", err)
		}
	}
	return known, nil
}

// HistoryColumns names the columns of a status_history table: the session
// id, the status entered and when (Unix milliseconds or seconds), and the
// status left when the table records it.
type HistoryColumns struct {
	ID     string
	Status string
	At     string
	// Prev is the column holding the status left ("" when the table has
	// none). A row whose Prev is NULL is a seed: the first row recorded for
	// a session, written when it is created or first saved after the table
	// appeared, so it states a status but is not a change of it.
	Prev string
}

// Accepted column names, most specific first. status_history is created by
// a newer agent-deck (status history slice); reading it by detected names
// keeps this reader working on any of the plausible shapes, and the names
// come only from these lists, never from the database.
var (
	historyIDColumns     = []string{"instance_id", "session_id", "id"}
	historyStatusColumns = []string{"status", "to_status", "new_status"}
	historyAtColumns     = []string{"changed_at", "at", "ts", "created_at"}
	historyPrevColumns   = []string{"prev_status", "from_status", "old_status"}
)

// DetectHistory reports whether the state.db has a status_history table
// this reader understands, and its columns.
func DetectHistory(q Querier) (HistoryColumns, bool, error) {
	cols, err := tableColumns(q, "status_history")
	if err != nil || cols == nil {
		return HistoryColumns{}, false, err
	}
	pick := func(names []string) string {
		for _, n := range names {
			if cols[n] {
				return n
			}
		}
		return ""
	}
	// instance_id/session_id win over "id", which next to them is a row id.
	h := HistoryColumns{ID: pick(historyIDColumns), Status: pick(historyStatusColumns), At: pick(historyAtColumns),
		Prev: pick(historyPrevColumns)}
	if h.ID == "" || h.Status == "" || h.At == "" {
		return HistoryColumns{}, false, nil
	}
	return h, true, nil
}

// historyEntry is one status_history row. seed marks a row with no status
// left (see HistoryColumns.Prev): it says what the status was at that time,
// not that it changed then.
type historyEntry struct {
	status string
	at     time.Time
	seed   bool
}

// historyLookback bounds the search for the status a session was in at
// midnight: the last row before the day, within this window. A session
// whose last change is older than that has its time before today's first
// change left unattributed rather than costing a scan of all history.
const historyLookback = 7 * 24 * time.Hour

// readHistory returns, per session, the status in force at dayStart (the
// last row before it, within historyLookback) and the rows from dayStart
// on, oldest first. The time column may hold Unix seconds or milliseconds,
// even mixed in one table, so every bound is checked in both units (the
// ranges cannot overlap: seconds stay below epochMillisFloor, milliseconds
// above it) and rows are ordered by their decoded time, not the raw value.
// Each query is a plain range on the time column, so an index on it (or on
// id, time) bounds it to the window.
func readHistory(q Querier, h HistoryColumns, dayStart time.Time) (map[string]string, map[string][]historyEntry, error) {
	daySec, dayMs := dayStart.Unix(), dayStart.UnixMilli()
	from := dayStart.Add(-historyLookback)

	// A table without a status-left column has no seeds: every row counts.
	seedExpr := "0"
	if h.Prev != "" {
		seedExpr = h.Prev + " IS NULL"
	}
	//nolint:gosec // G201: column names come from DetectHistory's fixed allow-lists
	todayQ := fmt.Sprintf(`SELECT %[1]s, %[2]s, %[3]s, %[4]s FROM status_history
		WHERE (%[3]s >= ?1 AND %[3]s < ?2) OR %[3]s >= ?3 ORDER BY %[1]s, %[3]s`, h.ID, h.Status, h.At, seedExpr)
	rows, err := q.Query(todayQ, daySec, epochMillisFloor, dayMs)
	if err != nil {
		return nil, nil, fmt.Errorf("reading status_history: %w", err)
	}
	today := map[string][]historyEntry{}
	for rows.Next() {
		var id, st string
		var v int64
		var seed bool
		if err := rows.Scan(&id, &st, &v, &seed); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("reading status_history: %w", err)
		}
		today[id] = append(today[id], historyEntry{status: st, at: epochTime(v), seed: seed})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, fmt.Errorf("reading status_history: %w", err)
	}
	rows.Close()
	for _, entries := range today {
		sort.SliceStable(entries, func(i, j int) bool { return entries[i].at.Before(entries[j].at) })
	}

	// SQLite returns the bare status column from the row holding MAX(). One
	// query per unit; the later of the two wins.
	//nolint:gosec // G201: column names come from DetectHistory's fixed allow-lists
	priorQ := fmt.Sprintf(`SELECT %[1]s, %[2]s, MAX(%[3]s) FROM status_history
		WHERE %[3]s >= ?1 AND %[3]s < ?2 GROUP BY %[1]s`, h.ID, h.Status, h.At)
	type priorRow struct {
		status string
		at     time.Time
	}
	prior := map[string]priorRow{}
	for _, r := range [][2]int64{{from.Unix(), daySec}, {from.UnixMilli(), dayMs}} {
		if err := func() error {
			rows, err := q.Query(priorQ, r[0], r[1])
			if err != nil {
				return fmt.Errorf("reading status_history: %w", err)
			}
			defer rows.Close()
			for rows.Next() {
				var id, st string
				var v int64
				if err := rows.Scan(&id, &st, &v); err != nil {
					return fmt.Errorf("reading status_history: %w", err)
				}
				if at := epochTime(v); at.After(prior[id].at) {
					prior[id] = priorRow{status: st, at: at}
				}
			}
			return rows.Err()
		}(); err != nil {
			return nil, nil, err
		}
	}
	before := make(map[string]string, len(prior))
	for id, p := range prior {
		before[id] = p.status
	}
	return before, today, nil
}

// epochMillisFloor splits stored Unix timestamps by unit: values below it
// are seconds, values at or above it milliseconds (it is March 1973 in
// milliseconds and the year 5138 in seconds).
const epochMillisFloor = 100_000_000_000

// epochTime reads a Unix timestamp stored as milliseconds or seconds.
func epochTime(v int64) time.Time {
	if v <= 0 {
		return time.Time{}
	}
	if v < epochMillisFloor {
		return time.Unix(v, 0).UTC()
	}
	return time.UnixMilli(v).UTC()
}
