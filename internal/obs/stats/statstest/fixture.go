// Package statstest writes deterministic state.db fixtures for the stats
// record: a small hand-made one for golden tests and a generated one of any
// size for the performance budget. It is test support; nothing in the
// product imports it.
package statstest

import (
	"database/sql"
	"fmt"
	"regexp"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/obs/stats"
	"github.com/asheshgoplani/agent-deck/internal/statedb"
)

// Now is the fixed report time of the small fixture: Sunday 6 Dec 2026,
// 12:00 UTC.
var Now = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

// FixtureOptions shapes the small fixture.
type FixtureOptions struct {
	// WithHistory keeps a status_history table with hand-made rows. Without
	// it the table and any trigger writing to it are dropped (whether or
	// not this build creates them), so a test sees a state.db from before
	// status history existed.
	WithHistory bool
}

type fixtureSession struct {
	id, title, project, group, tool, status, branch, account, description string
	lastAccessed, statusSince                                             time.Duration // before Now
	archived                                                              bool
	substate                                                              string
}

type fixtureCost struct {
	session                                        string
	ago                                            time.Duration
	input, output, cacheRead, cacheWrite, costUSDm int64
}

type fixtureHistory struct {
	session, status, prev string
	at                    time.Time
}

// Sessions of the small fixture, by id:
//
//	s-alpha  claude      waiting  account acme, usage today and 3 days ago
//	s-beta   codex       running  usage today only
//	s-gamma  antigravity idle     no usage events at all (n/a)
//	s-delta  claude      stopped  ARCHIVED, usage 5 days ago
//	s-eps    shell       error    usage only 10 days ago (known, zero windows)
var fixtureSessions = []fixtureSession{
	{id: "s-alpha", title: "fix login flow", project: "/home/u/src/api", group: "work/api", tool: "claude", status: "waiting",
		branch: "feat/login", account: "acme", description: "Fixing the OAuth login redirect",
		lastAccessed: 10 * time.Minute, statusSince: 5 * time.Minute, substate: "permission"},
	{id: "s-beta", title: "refactor store", project: "/home/u/src/core", group: "work/core", tool: "codex", status: "running",
		lastAccessed: 1 * time.Minute, statusSince: 30 * time.Minute},
	{id: "s-gamma", title: "agy explore", project: "/home/u/src/lab", group: "lab", tool: "antigravity", status: "idle",
		lastAccessed: 3 * time.Hour, statusSince: 3 * time.Hour},
	{id: "s-delta", title: "old archived", project: "/home/u/src/api", group: "work/api", tool: "claude", status: "stopped",
		account: "acme", lastAccessed: 48 * time.Hour, statusSince: 48 * time.Hour, archived: true},
	{id: "s-eps", title: "shell", project: "/home/u/src/lab", group: "lab", tool: "shell", status: "error",
		lastAccessed: 26 * time.Hour, statusSince: 26 * time.Hour},
}

var fixtureCosts = []fixtureCost{
	{session: "s-alpha", ago: 2 * time.Hour, input: 1000, output: 500, cacheRead: 20000, cacheWrite: 3000, costUSDm: 120000},
	{session: "s-alpha", ago: 1 * time.Hour, input: 2000, output: 700, cacheRead: 30000, cacheWrite: 0, costUSDm: 80000},
	{session: "s-alpha", ago: 72 * time.Hour, input: 5000, output: 1500, cacheRead: 0, cacheWrite: 10000, costUSDm: 300000},
	{session: "s-beta", ago: 30 * time.Minute, input: 4000, output: 1000, cacheRead: 0, cacheWrite: 0, costUSDm: 50000},
	{session: "s-delta", ago: 120 * time.Hour, input: 100, output: 100, cacheRead: 0, cacheWrite: 0, costUSDm: 1000},
	{session: "s-eps", ago: 240 * time.Hour, input: 10, output: 10, cacheRead: 0, cacheWrite: 0, costUSDm: 100},
}

func at(h, m int) time.Time { return time.Date(2026, 12, 6, h, m, 0, 0, time.UTC) }

var fixtureHistoryRows = []fixtureHistory{
	{"s-alpha", "running", "idle", at(0, 0).Add(-2 * time.Hour)},
	{"s-alpha", "idle", "running", at(8, 0)},
	{"s-alpha", "running", "idle", at(10, 0)},
	{"s-alpha", "waiting", "running", at(11, 55)},
	{"s-beta", "running", "idle", at(11, 30)},
}

// WriteFixture creates the small fixture state.db at path.
func WriteFixture(path string, opts FixtureOptions) error {
	db, err := statedb.Open(path)
	if err != nil {
		return fmt.Errorf("opening fixture state.db: %w", err)
	}
	defer db.Close()
	if err := db.Migrate(); err != nil {
		return fmt.Errorf("migrating fixture state.db: %w", err)
	}
	conn := db.DB()
	for _, s := range fixtureSessions {
		var archivedAt int64
		if s.archived {
			archivedAt = Now.Add(-24 * time.Hour).Unix()
		}
		if err := insertInstance(conn, s.id, s.title, s.project, s.group, s.tool, s.status, s.branch, s.account,
			s.description, Now.Add(-s.lastAccessed).Unix(), archivedAt); err != nil {
			return err
		}
		if _, err := conn.Exec(`INSERT OR REPLACE INTO status_changes (id, status, changed_at) VALUES (?, ?, ?)`,
			s.id, s.status, Now.Add(-s.statusSince).UnixMilli()); err != nil {
			return fmt.Errorf("writing fixture status_changes: %w", err)
		}
		if s.substate != "" {
			if _, err := conn.Exec(`INSERT INTO session_substates (id, substate, detail, changed_at, observed_at) VALUES (?, ?, '', ?, ?)`,
				s.id, s.substate, Now.Add(-4*time.Minute).UnixMilli(), Now.Add(-time.Minute).UnixMilli()); err != nil {
				return fmt.Errorf("writing fixture session_substates: %w", err)
			}
		}
	}
	for i, c := range fixtureCosts {
		if err := insertCost(conn, fmt.Sprintf("ev-%d", i), c.session, Now.Add(-c.ago), c.input, c.output, c.cacheRead, c.cacheWrite, c.costUSDm); err != nil {
			return err
		}
	}
	if !opts.WithHistory {
		return dropHistory(conn)
	}
	cols, err := ensureHistoryTable(conn)
	if err != nil {
		return err
	}
	for _, h := range fixtureHistoryRows {
		if err := insertHistory(conn, cols, h.session, h.status, h.prev, h.at); err != nil {
			return err
		}
	}
	return nil
}

// triggerName is the shape of a trigger name dropHistory will quote into
// DROP TRIGGER (names come from sqlite_master of the fixture's own file).
var triggerName = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// dropHistory makes the fixture a state.db from before status history:
// the status_history table goes, and so does every trigger that writes to
// it. A build whose schema fills status_history from triggers on instances
// (the status history slice) would otherwise leave them behind, and every
// later write to instances would fail with "no such table".
func dropHistory(conn *sql.DB) error {
	rows, err := conn.Query(`SELECT name FROM sqlite_master WHERE type = 'trigger' AND sql LIKE '%status_history%'`)
	if err != nil {
		return fmt.Errorf("listing fixture status_history triggers: %w", err)
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return fmt.Errorf("listing fixture status_history triggers: %w", err)
		}
		names = append(names, name)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return fmt.Errorf("listing fixture status_history triggers: %w", err)
	}
	for _, name := range names {
		if !triggerName.MatchString(name) {
			return fmt.Errorf("fixture trigger %q: unexpected name", name)
		}
		if _, err := conn.Exec(`DROP TRIGGER IF EXISTS "` + name + `"`); err != nil {
			return fmt.Errorf("dropping fixture trigger %s: %w", name, err)
		}
	}
	if _, err := conn.Exec(`DROP TABLE IF EXISTS status_history`); err != nil {
		return fmt.Errorf("dropping fixture status_history: %w", err)
	}
	return nil
}

// WriteLargeFixture creates a state.db with n sessions, eventsPer usage
// events each spread over the last 8 days, four status history rows each
// and a status_changes stamp each, for the performance budget.
func WriteLargeFixture(path string, now time.Time, n, eventsPer int) error {
	db, err := statedb.Open(path)
	if err != nil {
		return fmt.Errorf("opening large fixture state.db: %w", err)
	}
	defer db.Close()
	if err := db.Migrate(); err != nil {
		return fmt.Errorf("migrating large fixture state.db: %w", err)
	}
	conn := db.DB()
	tx, err := conn.Begin()
	if err != nil {
		return fmt.Errorf("beginning large fixture: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	tools := []string{"claude", "codex", "gemini", "shell", "opencode"}
	statuses := []string{"running", "waiting", "idle", "error", "stopped"}
	instStmt, err := tx.Prepare(`INSERT INTO instances (id, title, project_path, group_path, tool, status, created_at, last_accessed,
			worktree_branch, account, auto_name_description, archived_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("preparing fixture instances: %w", err)
	}
	defer instStmt.Close()
	chgStmt, err := tx.Prepare(`INSERT OR REPLACE INTO status_changes (id, status, changed_at) VALUES (?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("preparing fixture status_changes: %w", err)
	}
	defer chgStmt.Close()
	costStmt, err := tx.Prepare(`INSERT INTO cost_events (id, session_id, timestamp, model, input_tokens, output_tokens,
			cache_read_tokens, cache_write_tokens, cost_microdollars)
		VALUES (?, ?, ?, 'fixture-model', ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("preparing fixture cost_events: %w", err)
	}
	defer costStmt.Close()
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("sess-%05d", i)
		status := statuses[i%len(statuses)]
		lastAccessed := now.Add(-time.Duration(i) * time.Minute).Unix()
		if _, err := instStmt.Exec(id, fmt.Sprintf("session %d", i), fmt.Sprintf("/home/u/src/p%d", i%40),
			fmt.Sprintf("g%d", i%12), tools[i%len(tools)], status, lastAccessed-3600, lastAccessed,
			fmt.Sprintf("b%d", i), fmt.Sprintf("acct%d", i%3), "working on item", 0); err != nil {
			return fmt.Errorf("writing fixture instance %s: %w", id, err)
		}
		if _, err := chgStmt.Exec(id, status, now.Add(-time.Duration(i%300)*time.Minute).UnixMilli()); err != nil {
			return fmt.Errorf("writing large fixture status_changes: %w", err)
		}
		for e := 0; e < eventsPer; e++ {
			ts := now.Add(-time.Duration((e*977+i*31)%(8*24*60)) * time.Minute)
			if _, err := costStmt.Exec(fmt.Sprintf("%s-ev-%d", id, e), id, ts.UTC().Format(time.RFC3339),
				1000, 200, 5000, 100, 1234); err != nil {
				return fmt.Errorf("writing fixture cost event %s-ev-%d: %w", id, e, err)
			}
		}
	}
	cols, err := ensureHistoryTable(tx)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM status_history`); err != nil {
		return fmt.Errorf("clearing large fixture status_history: %w", err)
	}
	histStmt, err := prepareInsertHistory(tx, cols)
	if err != nil {
		return err
	}
	defer histStmt.Close()
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("sess-%05d", i)
		prev := "idle"
		for k, st := range []string{"running", "waiting", "running", statuses[i%len(statuses)]} {
			if err := execInsertHistory(histStmt, cols, id, st, prev, now.Add(-time.Duration(4-k)*time.Duration(1+i%7)*time.Hour)); err != nil {
				return err
			}
			prev = st
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing large fixture: %w", err)
	}
	return nil
}

type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
}

func insertInstance(e execer, id, title, project, group, tool, status, branch, account, description string, lastAccessed, archivedAt int64) error {
	_, err := e.Exec(`INSERT INTO instances (id, title, project_path, group_path, tool, status, created_at, last_accessed,
			worktree_branch, account, auto_name_description, archived_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, title, project, group, tool, status, lastAccessed-3600, lastAccessed, branch, account, description, archivedAt)
	if err != nil {
		return fmt.Errorf("writing fixture instance %s: %w", id, err)
	}
	return nil
}

func insertCost(e execer, id, session string, ts time.Time, input, output, cacheRead, cacheWrite, cost int64) error {
	_, err := e.Exec(`INSERT INTO cost_events (id, session_id, timestamp, model, input_tokens, output_tokens,
			cache_read_tokens, cache_write_tokens, cost_microdollars)
		VALUES (?, ?, ?, 'fixture-model', ?, ?, ?, ?, ?)`,
		id, session, ts.UTC().Format(time.RFC3339), input, output, cacheRead, cacheWrite, cost)
	if err != nil {
		return fmt.Errorf("writing fixture cost event %s: %w", id, err)
	}
	return nil
}

// ensureHistoryTable returns the status_history columns, creating the table
// in the status history slice's shape (with its (id, time) index) when
// this build does not create one. Rows the
// build's own triggers wrote while the fixture inserted instances (their
// timestamps come from the real clock) are removed.
func ensureHistoryTable(e execer) (stats.HistoryColumns, error) {
	cols, ok, err := stats.DetectHistory(e)
	if err != nil {
		return cols, err
	}
	if !ok {
		if _, err := e.Exec(`CREATE TABLE status_history (
			seq         INTEGER PRIMARY KEY AUTOINCREMENT,
			instance_id TEXT NOT NULL,
			status      TEXT NOT NULL,
			changed_at  INTEGER NOT NULL
		)`); err != nil {
			return cols, fmt.Errorf("creating fixture status_history: %w", err)
		}
		// The same (id, time) index the status history slice creates.
		if _, err := e.Exec(`CREATE INDEX IF NOT EXISTS idx_status_history_instance_changed
			ON status_history(instance_id, changed_at)`); err != nil {
			return cols, fmt.Errorf("indexing fixture status_history: %w", err)
		}
		if cols, ok, err = stats.DetectHistory(e); err != nil || !ok {
			return cols, fmt.Errorf("detecting fixture status_history: ok=%v: %w", ok, err)
		}
	}
	if _, err := e.Exec(`DELETE FROM status_history`); err != nil {
		return cols, fmt.Errorf("clearing fixture status_history: %w", err)
	}
	return cols, nil
}

// insertHistory writes one row; prev is the status left, stored when the
// table has such a column ("" stores NULL: a seed row).
func insertHistory(e execer, cols stats.HistoryColumns, id, status, prev string, ts time.Time) error {
	v := ts.UnixMilli()
	if cols.Prev == "" {
		//nolint:gosec // G201: column names come from DetectHistory, which only returns names from a fixed allow-list
		q := fmt.Sprintf(`INSERT INTO status_history (%s, %s, %s) VALUES (?, ?, ?)`, cols.ID, cols.Status, cols.At)
		if _, err := e.Exec(q, id, status, v); err != nil {
			return fmt.Errorf("writing fixture status_history: %w", err)
		}
		return nil
	}
	var p any
	if prev != "" {
		p = prev
	}
	//nolint:gosec // G201: column names come from DetectHistory, which only returns names from a fixed allow-list
	q := fmt.Sprintf(`INSERT INTO status_history (%s, %s, %s, %s) VALUES (?, ?, ?, ?)`, cols.ID, cols.Status, cols.At, cols.Prev)
	if _, err := e.Exec(q, id, status, v, p); err != nil {
		return fmt.Errorf("writing fixture status_history: %w", err)
	}
	return nil
}

func prepareInsertHistory(tx *sql.Tx, cols stats.HistoryColumns) (*sql.Stmt, error) {
	var q string
	if cols.Prev == "" {
		//nolint:gosec // G201: column names come from DetectHistory, which only returns names from a fixed allow-list
		q = fmt.Sprintf(`INSERT INTO status_history (%s, %s, %s) VALUES (?, ?, ?)`, cols.ID, cols.Status, cols.At)
	} else {
		//nolint:gosec // G201: column names come from DetectHistory, which only returns names from a fixed allow-list
		q = fmt.Sprintf(`INSERT INTO status_history (%s, %s, %s, %s) VALUES (?, ?, ?, ?)`, cols.ID, cols.Status, cols.At, cols.Prev)
	}
	stmt, err := tx.Prepare(q)
	if err != nil {
		return nil, fmt.Errorf("preparing fixture status_history: %w", err)
	}
	return stmt, nil
}

func execInsertHistory(stmt *sql.Stmt, cols stats.HistoryColumns, id, status, prev string, ts time.Time) error {
	v := ts.UnixMilli()
	if cols.Prev == "" {
		if _, err := stmt.Exec(id, status, v); err != nil {
			return fmt.Errorf("writing fixture status_history: %w", err)
		}
		return nil
	}
	var p any
	if prev != "" {
		p = prev
	}
	if _, err := stmt.Exec(id, status, v, p); err != nil {
		return fmt.Errorf("writing fixture status_history: %w", err)
	}
	return nil
}

// AddHistoryRows appends total status_history rows, spread evenly over the
// n sessions of WriteLargeFixture and over the 7 days before now, to the
// state.db at path: a large retained history table.
func AddHistoryRows(path string, now time.Time, n, total int) error {
	db, err := statedb.Open(path)
	if err != nil {
		return fmt.Errorf("opening large fixture state.db: %w", err)
	}
	defer db.Close()
	conn := db.DB()
	tx, err := conn.Begin()
	if err != nil {
		return fmt.Errorf("beginning large history: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	cols, ok, err := stats.DetectHistory(tx)
	if err != nil || !ok {
		return fmt.Errorf("detecting large fixture status_history: ok=%v: %w", ok, err)
	}
	stmt, err := prepareInsertHistory(tx, cols)
	if err != nil {
		return err
	}
	defer stmt.Close()
	statuses := []string{"running", "waiting", "idle"}
	span := int64(7 * 24 * time.Hour / time.Millisecond)
	for k := 0; k < total; k++ {
		id := fmt.Sprintf("sess-%05d", k%n)
		ts := now.Add(-time.Duration(int64(k)*7919%span) * time.Millisecond)
		if err := execInsertHistory(stmt, cols, id, statuses[k%len(statuses)], statuses[(k+1)%len(statuses)], ts); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing large history: %w", err)
	}
	return nil
}
