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
    id          INTEGER NOT NULL,  -- per-session tie-breaker, set by a trigger
    instance_id TEXT NOT NULL,     -- the session id (instances.id)
    status      TEXT NOT NULL,     -- the status the session changed to
    prev_status TEXT,              -- the status it left; NULL for its first row
    changed_at  INTEGER NOT NULL,  -- Unix milliseconds, SQLite's clock
    PRIMARY KEY (instance_id, changed_at, id)
) WITHOUT ROWID;
-- Placeholders: empty, never written, kept so a v1.16.44 binary does not
-- recreate the real indexes it had under these names.
CREATE INDEX idx_status_history_instance_changed ON status_history(instance_id, changed_at) WHERE 0;
CREATE INDEX idx_status_history_changed ON status_history(changed_at) WHERE 0;
```

`id` is not a global row id. A `BEFORE INSERT` trigger fills it when an insert
leaves it out: one more than the session's newest row's `id` and than every
`id` the session has at or after the new row's time. It grows with each row of
a session and keeps the key unique when the clock steps back.

v1.16.44 created the table with `id INTEGER PRIMARY KEY AUTOINCREMENT` and two
real indexes. `Migrate` rebuilds such a table into the shape above once,
inside its transaction, keeping every row and its `id`.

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

`prev_status` on an `INSERT` row comes from the session's newest history row,
not from the `instances` row it replaced: `INSERT OR REPLACE` has already
deleted the old row when the trigger runs. In practice:

- After a prune, the session's newest row is always kept (see `Retention`), so
  a status-changing full save still gets the right `prev_status`.
- A session with no history rows (it predates the table) gets its first row,
  with `prev_status` `NULL`, on its next status change or its next full save,
  even if that save keeps the same status.
- A session re-created with the id of a deleted session continues that id's
  history: its first row takes `prev_status` from the deleted session's last
  row, and no row is added if the status is the same as that row's.

The table and triggers are additive (`CREATE ... IF NOT EXISTS` in `Migrate`),
so `SchemaVersion` does not change. An older agent-deck binary sharing the
same `state.db` keeps working, and its status writes fire the triggers too.
Sessions that existed before the table get their first row on their next
status change or full save.

Cost: one extra `INSERT` per status change, inside the same statement as the
write. The insert trigger also runs one indexed lookup (the session's newest
history row) on every full-row `INSERT OR REPLACE` save, even when the status
is unchanged. `BenchmarkWriteStatusStatusHistory` in
`internal/statedb/status_history_test.go` compares a status-changing
`WriteStatus` with and without the triggers: on a desktop SSD the triggers
added about 40 to 65 microseconds per write.

Write volume matters more than time here, because every page a transaction
changes is a 4 KB WAL frame. A status change without the history writes 3
pages. The table is its own per-session index and has no `AUTOINCREMENT`, so
the history adds one leaf page plus its share of B-tree splits: about 1.5 to
1.65 pages per change (`TestStatusHistoryWALFramesPerStatusChangeWithinBudget`
in `internal/statedb/status_history_wal_test.go` holds it under 2). The
v1.16.44 shape added 4.1 to 4.6 (a table leaf, two index leaves and the
`sqlite_sequence` row). There is no index on `changed_at` alone:
`RecentTransitions` and the retention prune scan the table.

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
  its last `Dwell` then runs until now. `Dwell` never runs past now: a row
  dated in the future (clock skew between writers) ends the previous dwell
  at now and has a `Dwell` of 0.
- `TimeInStatus`: total time per status between `since` and now. The status
  in effect at `since` (the session's last change before it) counts from
  `since`, so the totals add up to the time since `since` once the session
  has any history before it. Rows dated after now are ignored, so the totals
  never exceed `now - since`.
- `RecentTransitions`: transitions of every session at or after `since`,
  newest first, at most `limit` (`limit <= 0`: all).
- `PruneStatusHistory`: deletes rows that changed before `olderThan` and
  returns how many. Each session that still exists keeps its newest row even
  when it is older: that row says what the session is in now and since when,
  and the insert trigger dedupes a full save against it.

Readers tolerate a database without the table (an older `state.db` opened
read-only, never migrated): they return no rows and no error, and the prune
deletes nothing. A read-only handle (`OpenReadOnly`) never prunes, even when
the table exists.

## Retention

`[observability] status_history_days` (default `30`) sets how many days to
keep. agent-deck prunes once when the TUI or web server starts, next to the
cost-event purge, in the same retention run that prunes `trace.db`
(`internal/obs/retention`, see the [observability guide](../guide/observability.md#retention)). A process that stays up for weeks does not prune again until
it restarts; the table grows by a few rows per status change, so this is
small. `0` or unset means 30; a negative value turns pruning off.

```toml
[observability]
status_history_days = 30
```

## Privacy

Only status strings, the session id and a millisecond timestamp are stored.
No titles, paths, prompt text, tool input or output, transcript lines or
environment values ever reach this table.
