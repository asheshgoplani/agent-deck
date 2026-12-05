# Session status history (`status_history`)

agent-deck keeps an append-only history of every session status change in the
profile's `state.db`. The `status_changes` table holds only each session's
latest status and when it changed; `status_history` keeps every transition, so
a reader can show the last N transitions of a session and how long it spent in
each status (for example "running 2h10m, waiting 40m today").

The data stays on the machine. The table stores status strings, the session
id and times, nothing else.

## Table

```sql
CREATE TABLE status_history (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    instance_id TEXT NOT NULL,     -- the session id (instances.id)
    status      TEXT NOT NULL,     -- the status the session changed to
    prev_status TEXT,              -- the status it left; NULL for its first row
    changed_at  INTEGER NOT NULL   -- Unix milliseconds, SQLite's clock
);
CREATE INDEX idx_status_history_instance_changed ON status_history(instance_id, changed_at);
CREATE INDEX idx_status_history_changed ON status_history(changed_at);
```

Status values are the ones `instances.status` holds (`running`, `waiting`,
`idle`, `error`, `starting`, `stopped`, ...).

## How rows are written

Two SQLite triggers on `instances`, created next to the `status_changes`
triggers, fill the table. Every write path is covered without code changes:
`WriteStatus`, `WriteStatusIfCurrent`, `PersistInstanceStatusesTx`,
`WriteRestartOutcome`, the full-row `INSERT OR REPLACE` save and the snapshot
merge.

| Event | Row written |
|---|---|
| `UPDATE` that changes `status` | one row, `prev_status` = the old status |
| `UPDATE` that keeps `status` | none |
| `INSERT` (new session, or a full save of an existing one) | one row only when the status differs from the session's newest history row; `prev_status` = that row's status |
| `DELETE` of a session | none, and its rows are kept |

History is an audit trail: deleting a session does not delete its history.
Only the retention prune removes rows.

The table and triggers are additive (`CREATE ... IF NOT EXISTS` in `Migrate`),
so `SchemaVersion` does not change. An older agent-deck binary sharing the
same `state.db` keeps working, and its status writes fire the triggers too.
Sessions that existed before the table get their first row on their next
status change.

Cost: one extra indexed `INSERT` per status change, inside the same statement
as the write. `BenchmarkWriteStatusStatusHistory` in
`internal/statedb/status_history_test.go` compares `WriteStatus` with and
without the triggers.

## Go API (`internal/statedb`)

```go
type StatusTransition struct {
    InstanceID string
    Status     string
    PrevStatus string        // "" for a session's first row
    At         time.Time
    Dwell      time.Duration // until the next transition, or until now
}

func (s *StateDB) StatusHistory(id string, since time.Time) ([]StatusTransition, error)
func (s *StateDB) TimeInStatus(id string, since time.Time) (map[string]time.Duration, error)
func (s *StateDB) RecentTransitions(since time.Time, limit int) ([]StatusTransition, error)
func (s *StateDB) PruneStatusHistory(olderThan time.Time) (int64, error)
```

- `StatusHistory`: one session's transitions at or after `since`, oldest
  first. A deleted session's history is still returned until it is pruned;
  its last `Dwell` then runs until now.
- `TimeInStatus`: total time per status between `since` and now. The status
  in effect at `since` (the session's last change before it) counts from
  `since`, so the totals add up to the time since `since` once the session
  has any history before it.
- `RecentTransitions`: transitions of every session at or after `since`,
  newest first, at most `limit` (`limit <= 0`: all).
- `PruneStatusHistory`: deletes rows that changed before `olderThan` and
  returns how many. Each session that still exists keeps its newest row even
  when it is older: that row says what the session is in now and since when,
  and the insert trigger dedupes a full save against it.

Readers tolerate a database without the table (an older `state.db` opened
read-only, never migrated): they return no rows and no error, and the prune
deletes nothing.

## Retention

`[observability] status_history_days` (default `30`) sets how many days to
keep. agent-deck prunes once when the TUI or web server starts, next to the
cost-event purge. `0` or unset means 30; a negative value turns pruning off.

```toml
[observability]
status_history_days = 30
```

## Privacy

Only status strings, the session id and a millisecond timestamp are stored.
No titles, paths, prompt text, tool input or output, transcript lines or
environment values ever reach this table.
