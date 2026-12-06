# `agent-deck stats` reference

[Back to the README](../../README.md) . [Observability guide](../guide/observability.md) . [CLI reference](cli.md)

```text
agent-deck [-p profile] stats [sessions|costs|status] [flags]
```

Read-only. Opens the profile's `state.db` with a read-only, `query_only`
handle and reads the quota cache from disk. No network, no tmux. A profile
with no `state.db` yet gives an empty record (exit 0).

## Views

| view | shows |
|---|---|
| `sessions` (default) | one line per session, sorted by status then last activity, with a summary line for the box and profile |
| `costs` | tokens and estimated cost per project path, account and tool |
| `status` | sessions per status, and time in each status today when status history exists |

## Flags

| flag | meaning |
|---|---|
| `--json` | the whole record as JSON (`agent-deck.stats/v1`); the same for every view |
| `--markdown` | Markdown tables instead of the aligned text table |
| `--tool <list>` | only these tools, comma-separated (`claude,codex`) |
| `--group <list>` | only these groups and their subgroups (`work` matches `work` and `work/api`) |
| `--account <list>` | only these accounts |
| `--status <list>` | only these statuses (`waiting,error`) |
| `--all` | include archived sessions |
| `--since <dur>` | only sessions active within this duration: a Go duration (`30m`, `24h`) or whole days (`7d`, at most `36500d`) |

Filters match the values as printed (control characters removed), so a
value copied from the output selects its sessions.

Exit status: 0 on success, 2 for a bad flag or view, 1 when the `state.db`
cannot be read.

## JSON schema `agent-deck.stats/v1`

Fields can be added within v1; consumers ignore unknown fields. A rename,
removal or change of meaning moves the schema to v2. Times are RFC 3339 UTC.
`null` means unknown, never zero.

```json
{
  "schema": "agent-deck.stats/v1",
  "box": "deckbox",
  "profile": "default",
  "generated_at": "2026-12-06T12:00:00Z",
  "filter": { "tools": ["claude"], "include_archived": false, "since_seconds": 86400 },
  "sources": {
    "state_db": true, "status_changes": true, "substates": true,
    "status_history": false, "cost_events": true, "quota": true
  },
  "sessions": [ { "...": "see Session" } ],
  "totals": {
    "sessions": 4, "archived": 0, "with_usage": 3, "without_usage": 1,
    "usage": { "known": true, "today": { "...": "TokenWindow" }, "last_7d": { "...": "TokenWindow" } }
  },
  "costs": { "by_project": [], "by_account": [], "by_tool": [] },
  "status": { "history_available": false, "counts": [ { "status": "waiting", "sessions": 1, "seconds_today": null } ] }
}
```

### Session

Every string field read from `state.db` (here and in `history`, `costs` and
`status`) has control characters removed and secret-shaped substrings
replaced by `[redacted]` (the trace scrubber).

| field | type | meaning |
|---|---|---|
| `id`, `title`, `tool`, `group` | string | session metadata |
| `account` | string, optional | named account slot; empty for a session on the default login |
| `project_path` | string | project directory |
| `status` | string | `waiting`, `error`, `running`, `starting`, `queued`, `idle`, `stopped` |
| `status_since` | time, optional | when the status last changed |
| `substate` | string, optional | last observed substate (for example a permission prompt) |
| `description` | string, optional | auto-name task description |
| `working_on` | string | description (or title), then substate in parentheses, then `on <branch>`; metadata only, never prompt text |
| `branch` | string, optional | worktree branch |
| `archived` | bool | archived session (only with `--all`) |
| `last_activity` | time, optional | latest of creation, last access, last send, last status change (and today's last status history row) |
| `usage` | Usage | token use |
| `billing` | string | `subscription` (account reports plan limits), `estimate` (usage, no subscription evidence), `unknown` (no usage events) |
| `limit` | Limit, optional | plan usage of the account |
| `history` | History, optional | absent when `state.db` has no status history |

### Usage and TokenWindow

`usage` is `{ "known": bool, "today": TokenWindow|null, "last_7d": TokenWindow|null }`.
`known` is false when the session has no usage events at all, or when
`state.db` has no `cost_events` table with the token and cost columns
(`sources.cost_events` is then false); both windows are then `null`. "today" starts at local midnight; "last_7d" is the 7 days
before `generated_at`. Both windows end at `generated_at`: an event dated
later (a clock ahead of the reader) is left out.

TokenWindow: `input`, `output`, `cache_read`, `cache_write`, `events`,
`cost_microdollars` (integers; 1 USD = 1,000,000 microdollars, an estimate at
API prices).

### Limit

`five_hour_pct`, `seven_day_pct` (number or `null`), `stale` (bool, older
than 30 minutes), `updated_at` (time, optional). From the quota cache the
Claude statusLine ingester fills, the same source as `agent-deck limits`.
It holds Claude plan usage only, so only Claude sessions have a `limit`;
another tool on a named account has none (billing `estimate`).
A Claude session with no account slot reads the cache of the default login
(the slot `limits` marks `"default": true`).

### History

`transitions`: today's last five status changes, oldest first, each
`{ "status", "at" }`. `time_today`: `{ "status", "seconds" }` per status since
local midnight, largest first. Time before the first row today goes to the
last status before midnight (from status history within 7 days, else from
`status_changes` when the session's status last changed before midnight);
when neither is known it is left out. Status history timestamps may be Unix
seconds or milliseconds, even mixed in one table. A row dated after
`generated_at` (a clock ahead of the reader) is left out.

### Costs

`by_project`, `by_account`, `by_tool`: lists of
`{ "key", "sessions", "with_usage", "subscription", "usage" }`, highest 7-day
cost first, groups without usage last. An empty `key` is a session with no
account (or project).

### Status

`history_available` (bool) and `counts`: `{ "status", "sessions",
"seconds_today" }` in status order, one entry for every known status (at 0
when no session has it) plus any other status a session has;
`seconds_today` is `null` without status history.
