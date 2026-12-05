package stats

import (
	"database/sql"
	"fmt"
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
	lastAccessed, lastSentAt, archivedAt                                  int64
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
			&r.description, &r.project, &r.lastAccessed, &r.lastSentAt, &r.archivedAt); err != nil {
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

// readUsage sums cost_events per session for today and the last 7 days and
// returns the set of sessions that have any event at all (known usage).
// cost_events timestamps are RFC3339 UTC strings (internal/costs), so the
// bounds are compared as strings in the same format, as the costs store
// does.
func readUsage(q Querier, dayStart, weekStart time.Time) (map[string]usageRow, map[string]bool, bool, error) {
	cols, err := tableColumns(q, "cost_events")
	if err != nil || cols == nil {
		return nil, nil, false, err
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
		return nil, nil, false, fmt.Errorf("reading cost_events: %w", err)
	}
	usage := map[string]usageRow{}
	for rows.Next() {
		var id string
		var u usageRow
		if err := rows.Scan(&id,
			&u.today.Input, &u.today.Output, &u.today.CacheRead, &u.today.CacheWrite, &u.today.Events, &u.today.CostMicrodollars,
			&u.last7.Input, &u.last7.Output, &u.last7.CacheRead, &u.last7.CacheWrite, &u.last7.Events, &u.last7.CostMicrodollars); err != nil {
			rows.Close()
			return nil, nil, false, fmt.Errorf("reading cost_events: %w", err)
		}
		usage[id] = u
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, false, fmt.Errorf("reading cost_events: %w", err)
	}
	rows.Close()

	// Sessions with events only before the window are known too: their
	// windows are real zeros. The session_id index answers this.
	known := map[string]bool{}
	ids, err := q.Query(`SELECT DISTINCT session_id FROM cost_events`)
	if err != nil {
		return nil, nil, false, fmt.Errorf("reading cost_events sessions: %w", err)
	}
	defer ids.Close()
	for ids.Next() {
		var id string
		if err := ids.Scan(&id); err != nil {
			return nil, nil, false, fmt.Errorf("reading cost_events sessions: %w", err)
		}
		known[id] = true
	}
	return usage, known, true, ids.Err()
}

// HistoryColumns names the columns of a status_history table: the session
// id, the status entered and when (Unix milliseconds or seconds).
type HistoryColumns struct {
	ID     string
	Status string
	At     string
}

// Accepted column names, most specific first. status_history is created by
// a newer agent-deck (status history slice); reading it by detected names
// keeps this reader working on any of the plausible shapes, and the names
// come only from these lists, never from the database.
var (
	historyIDColumns     = []string{"instance_id", "session_id", "id"}
	historyStatusColumns = []string{"status", "to_status", "new_status"}
	historyAtColumns     = []string{"changed_at", "at", "ts", "created_at"}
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
	h := HistoryColumns{ID: pick(historyIDColumns), Status: pick(historyStatusColumns), At: pick(historyAtColumns)}
	if h.ID == "" || h.Status == "" || h.At == "" {
		return HistoryColumns{}, false, nil
	}
	return h, true, nil
}

// historyEntry is one status_history row.
type historyEntry struct {
	status string
	at     time.Time
}

// historyLookback bounds the search for the status a session was in at
// midnight: the last row before the day, within this window. A session
// whose last change is older than that has its time before today's first
// change left unattributed rather than costing a scan of all history.
const historyLookback = 7 * 24 * time.Hour

// readHistory returns, per session, the status in force at dayStart (the
// last row before it, within historyLookback) and the rows from dayStart
// on, oldest first. Both queries are plain ranges on the time column, so an
// index on it (or on id, time) bounds them to the window.
func readHistory(q Querier, h HistoryColumns, dayStart time.Time) (map[string]string, map[string][]historyEntry, error) {
	seconds, err := historyInSeconds(q, h)
	if err != nil {
		return nil, nil, err
	}
	bound := func(t time.Time) int64 {
		if seconds {
			return t.Unix()
		}
		return t.UnixMilli()
	}
	day, from := bound(dayStart), bound(dayStart.Add(-historyLookback))

	//nolint:gosec // G201: column names come from DetectHistory's fixed allow-lists
	todayQ := fmt.Sprintf(`SELECT %[1]s, %[2]s, %[3]s FROM status_history
		WHERE %[3]s >= ?1 ORDER BY %[1]s, %[3]s`, h.ID, h.Status, h.At)
	rows, err := q.Query(todayQ, day)
	if err != nil {
		return nil, nil, fmt.Errorf("reading status_history: %w", err)
	}
	today := map[string][]historyEntry{}
	for rows.Next() {
		var id, st string
		var v int64
		if err := rows.Scan(&id, &st, &v); err != nil {
			rows.Close()
			return nil, nil, fmt.Errorf("reading status_history: %w", err)
		}
		today[id] = append(today[id], historyEntry{status: st, at: epochTime(v)})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, fmt.Errorf("reading status_history: %w", err)
	}
	rows.Close()

	// SQLite returns the bare status column from the row holding MAX().
	//nolint:gosec // G201: column names come from DetectHistory's fixed allow-lists
	priorQ := fmt.Sprintf(`SELECT %[1]s, %[2]s, MAX(%[3]s) FROM status_history
		WHERE %[3]s >= ?1 AND %[3]s < ?2 GROUP BY %[1]s`, h.ID, h.Status, h.At)
	prior, err := q.Query(priorQ, from, day)
	if err != nil {
		return nil, nil, fmt.Errorf("reading status_history: %w", err)
	}
	defer prior.Close()
	before := map[string]string{}
	for prior.Next() {
		var id, st string
		var v int64
		if err := prior.Scan(&id, &st, &v); err != nil {
			return nil, nil, fmt.Errorf("reading status_history: %w", err)
		}
		before[id] = st
	}
	return before, today, prior.Err()
}

// historyInSeconds reports whether status_history stores Unix seconds
// rather than milliseconds, judged from its newest row (by rowid, so no
// scan). An empty table, or one without a rowid, reads as milliseconds,
// like status_changes.
func historyInSeconds(q Querier, h HistoryColumns) (bool, error) {
	//nolint:gosec // G201: the column name comes from DetectHistory's fixed allow-lists
	rows, err := q.Query(fmt.Sprintf(`SELECT %s FROM status_history ORDER BY rowid DESC LIMIT 1`, h.At))
	if err != nil {
		// A WITHOUT ROWID table has no rowid: assume milliseconds.
		return false, nil //nolint:nilerr // the unit probe is best effort
	}
	defer rows.Close()
	var v int64
	if rows.Next() {
		if err := rows.Scan(&v); err != nil {
			return false, fmt.Errorf("reading status_history: %w", err)
		}
	}
	return v > 0 && v < 100_000_000_000, rows.Err()
}

// epochTime reads a Unix timestamp stored as milliseconds or seconds.
func epochTime(v int64) time.Time {
	if v <= 0 {
		return time.Time{}
	}
	if v < 100_000_000_000 {
		return time.Unix(v, 0).UTC()
	}
	return time.UnixMilli(v).UTC()
}
