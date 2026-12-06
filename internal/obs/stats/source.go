package stats

import (
	"database/sql"
	"fmt"
	"sort"
	"strconv"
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

// readUsage sums cost_events per session for today and the last 7 days,
// both ending at now (an event dated after the report time, from a clock
// ahead of the reader, is not usage yet). cost_events timestamps are
// RFC3339 strings (internal/costs writes whole seconds in UTC; other
// writers may add fractional seconds, an offset or a space separator), so
// a plain string comparison against the bounds is wrong at the edges:
// "...:00.5Z" sorts before "...:00Z". Each row's time is therefore decoded
// with julianday() and compared numerically. A string pre-filter on the
// bare date, widened by more than any UTC offset, keeps the timestamp
// index useful. The bool is false when the table is missing or lacks a
// column.
//
// With price (the cost store's pricer) and a model column, each window's
// events are priced per model: the stored cost is ignored (an older binary
// stored $0 for models it had no price for), and the tokens of a model
// without a price are counted as UnpricedTokens, never as $0. Without
// price, the stored cost is summed and nothing is counted as unpriced.
func readUsage(q Querier, dayStart, weekStart, now time.Time, price PriceFunc) (map[string]usageRow, bool, error) {
	cols, err := tableColumns(q, "cost_events")
	if err != nil || cols == nil {
		return nil, false, err
	}
	for _, c := range usageColumns {
		if !cols[c] {
			return nil, false, nil
		}
	}
	if dayStart.Before(weekStart) {
		dayStart = weekStart
	}
	const boundLayout = "2006-01-02T15:04:05.000Z"
	day := dayStart.UTC().Format(boundLayout)
	week := weekStart.UTC().Format(boundLayout)
	end := now.UTC().Format(boundLayout)
	// A bare date: every written form of a time on that day ("T" or space
	// separated, any fraction or offset) sorts at or after it.
	pre := weekStart.Add(-usagePrefilterSlack).UTC().Format("2006-01-02")
	// The model is a bound-free constant expression or the column itself.
	modelExpr := "''"
	if price != nil && cols["model"] {
		modelExpr = "COALESCE(model, '')"
	}
	//nolint:gosec // G202: modelExpr is one of two literals above
	rows, err := q.Query(`SELECT session_id, m,
			SUM(CASE WHEN jd >= julianday(?1) THEN input_tokens ELSE 0 END),
			SUM(CASE WHEN jd >= julianday(?1) THEN output_tokens ELSE 0 END),
			SUM(CASE WHEN jd >= julianday(?1) THEN cache_read_tokens ELSE 0 END),
			SUM(CASE WHEN jd >= julianday(?1) THEN cache_write_tokens ELSE 0 END),
			SUM(CASE WHEN jd >= julianday(?1) THEN 1 ELSE 0 END),
			SUM(CASE WHEN jd >= julianday(?1) THEN cost_microdollars ELSE 0 END),
			SUM(input_tokens), SUM(output_tokens), SUM(cache_read_tokens), SUM(cache_write_tokens),
			COUNT(*), SUM(cost_microdollars)
		FROM (SELECT session_id, `+modelExpr+` AS m, julianday(timestamp) AS jd, input_tokens, output_tokens,
				cache_read_tokens, cache_write_tokens, cost_microdollars
			FROM cost_events WHERE timestamp >= ?3)
		WHERE jd >= julianday(?2) AND jd <= julianday(?4) GROUP BY session_id, m`, day, week, pre, end)
	if err != nil {
		return nil, false, fmt.Errorf("reading cost_events: %w", err)
	}
	defer rows.Close()
	usage := map[string]usageRow{}
	for rows.Next() {
		var id, model string
		var td, l7 TokenWindow
		if err := rows.Scan(&id, &model,
			&td.Input, &td.Output, &td.CacheRead, &td.CacheWrite, &td.Events, &td.CostMicrodollars,
			&l7.Input, &l7.Output, &l7.CacheRead, &l7.CacheWrite, &l7.Events, &l7.CostMicrodollars); err != nil {
			return nil, false, fmt.Errorf("reading cost_events: %w", err)
		}
		if price != nil {
			priceWindow(&td, model, price)
			priceWindow(&l7, model, price)
		}
		u := usage[id]
		addWindow(&u.today, &td)
		addWindow(&u.last7, &l7)
		usage[id] = u
	}
	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("reading cost_events: %w", err)
	}
	return usage, true, nil
}

// PriceFunc prices one model's tokens in microdollars; ok is false when the
// model has no known price. The CLI passes the cost store's pricer
// (internal/costs), so stats and `agent-deck costs` agree.
type PriceFunc func(model string, input, output, cacheRead, cacheWrite int64) (microdollars int64, ok bool)

// priceWindow replaces w's stored cost by price's estimate for model, or
// moves its tokens to UnpricedTokens when the model has no price.
func priceWindow(w *TokenWindow, model string, price PriceFunc) {
	if c, ok := price(model, w.Input, w.Output, w.CacheRead, w.CacheWrite); ok {
		w.CostMicrodollars = c
		return
	}
	w.CostMicrodollars = 0
	w.UnpricedTokens = w.Input + w.Output + w.CacheRead + w.CacheWrite
}

// usagePrefilterSlack widens readUsage's string pre-filter beyond the
// largest UTC offset (+-14h), so a timestamp stored with an offset is never
// cut before its exact numeric check.
const usagePrefilterSlack = 15 * time.Hour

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

// readHistory returns, per session of ids, the status in force at
// dayStart (the last row before it, within historyLookback) and the rows
// from dayStart up to now (the report time; a row dated later, from a
// skewed clock, is not history yet), oldest first. Only the given sessions are read, in
// chunks of bound parameters, so a narrow filter does not scan a large
// retained history for unrelated sessions (an (id, time) index, which the
// status history slice creates, bounds each lookup). The time column may
// hold Unix seconds or milliseconds, even mixed in one table, so every
// bound is checked in both units (the ranges cannot overlap: seconds stay
// below epochMillisFloor, milliseconds above it) and rows are ordered by
// their decoded time, not the raw value. Statuses are cleaned here, like
// every stored string the record prints.
func readHistory(q Querier, h HistoryColumns, dayStart, now time.Time, ids []string) (map[string]string, map[string][]historyEntry, error) {
	daySec, dayMs := dayStart.Unix(), dayStart.UnixMilli()
	nowSec, nowMs := now.Unix(), now.UnixMilli()
	from := dayStart.Add(-historyLookback)
	// A table without a status-left column has no seeds: every row counts.
	seedExpr := "0"
	if h.Prev != "" {
		seedExpr = h.Prev + " IS NULL"
	}
	today := map[string][]historyEntry{}
	type priorRow struct {
		status string
		at     time.Time
	}
	prior := map[string]priorRow{}

	for len(ids) > 0 {
		n := min(len(ids), knownChunk)
		chunk := ids[:n]
		ids = ids[n:]
		// The time bounds are the first bound parameters; the ids follow.
		idArgs := make([]any, len(chunk))
		for i, id := range chunk {
			idArgs[i] = id
		}

		//nolint:gosec // G201: column names come from DetectHistory's fixed allow-lists; only numbered "?" placeholders are joined in
		todayQ := fmt.Sprintf(`SELECT %[1]s, %[2]s, %[3]s, %[5]s FROM status_history
			WHERE %[1]s IN (%[4]s) AND typeof(%[3]s) = 'integer'
				AND ((%[3]s >= ?1 AND %[3]s <= ?2) OR (%[3]s >= ?3 AND %[3]s <= ?4))
			ORDER BY %[1]s, %[3]s`, h.ID, h.Status, h.At, numberedMarks(5, len(chunk)), seedExpr)
		if err := scanHistory(q, todayQ, append([]any{daySec, nowSec, dayMs, nowMs}, idArgs...), func(id, st string, at time.Time, seed bool) {
			today[id] = append(today[id], historyEntry{status: st, at: at, seed: seed})
		}); err != nil {
			return nil, nil, err
		}

		// SQLite returns the bare status column from the row holding MAX().
		// One query per unit; the later of the two wins.
		//nolint:gosec // G201: column names come from DetectHistory's fixed allow-lists; only numbered "?" placeholders are joined in
		priorQ := fmt.Sprintf(`SELECT %[1]s, %[2]s, MAX(%[3]s), 0 FROM status_history
			WHERE %[1]s IN (%[4]s) AND typeof(%[3]s) = 'integer' AND %[3]s >= ?1 AND %[3]s < ?2
			GROUP BY %[1]s`, h.ID, h.Status, h.At, numberedMarks(3, len(chunk)))
		for _, r := range [][2]int64{{from.Unix(), daySec}, {from.UnixMilli(), dayMs}} {
			if err := scanHistory(q, priorQ, append([]any{r[0], r[1]}, idArgs...), func(id, st string, at time.Time, _ bool) {
				if at.After(prior[id].at) {
					prior[id] = priorRow{status: st, at: at}
				}
			}); err != nil {
				return nil, nil, err
			}
		}
	}
	for _, entries := range today {
		sort.SliceStable(entries, func(i, j int) bool { return entries[i].at.Before(entries[j].at) })
	}
	before := make(map[string]string, len(prior))
	for id, p := range prior {
		before[id] = p.status
	}
	return before, today, nil
}

// numberedMarks returns n numbered placeholders "?first,...", the only text
// joined into a history query besides the allow-listed column names.
func numberedMarks(first, n int) string {
	marks := make([]string, n)
	for i := range marks {
		marks[i] = "?" + strconv.Itoa(first+i)
	}
	return strings.Join(marks, ",")
}

// historyRowHook, when set (tests only), sees the session id of every
// status_history row scanned.
var historyRowHook func(id string)

// scanHistory runs one status_history query and hands each row (id,
// cleaned status, decoded time, seed flag) to fn. Rows whose time is not an integer
// or whose status is NULL are skipped.
func scanHistory(q Querier, query string, args []any, fn func(id, status string, at time.Time, seed bool)) error {
	rows, err := q.Query(query, args...)
	if err != nil {
		return fmt.Errorf("reading status_history: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var st sql.NullString
		var v any
		var seed bool
		if err := rows.Scan(&id, &st, &v, &seed); err != nil {
			return fmt.Errorf("reading status_history: %w", err)
		}
		if historyRowHook != nil {
			historyRowHook(id)
		}
		// The queries keep integer times only; a row that still is not one
		// (or has no status) is skipped rather than failing the report.
		at, ok := v.(int64)
		if !ok || !st.Valid {
			continue
		}
		fn(id, cleanText(st.String), epochTime(at), seed)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("reading status_history: %w", err)
	}
	return nil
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
