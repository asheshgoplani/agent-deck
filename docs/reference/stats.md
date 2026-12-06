# `agent-deck stats` reference

[Back to the README](../../README.md) . [Observability guide](../guide/observability.md) . [CLI reference](cli.md)

```text
agent-deck [-p profile] stats [sessions|costs|status|security|harnesses|errors] [flags]
agent-deck [-p profile] stats collect [--print]
agent-deck [-p profile] stats --fleet [--from DIR] [--json|--markdown]
```

`stats collect` (probe, scan transcripts, prune, write the scrubbed
`<profile>/obs/snapshot.json`) and `stats --fleet` (every box's snapshot
merged) are described in the [fleet reference](obs-fleet.md).

Read-only, except `stats security` and `stats collect`. Opens the profile's `state.db` and
`trace.db` with read-only, `query_only` handles (never creating either) and
reads the quota cache from disk. No network. Each session's status is the
one `agent-deck status` and `list --json` report: resolved now from tmux
and the hook files (tmux is only queried, nothing is written), because the
status stored in `state.db` is only as fresh as its last writer (the TUI,
the notify daemon, a lifecycle command) and goes stale when none of them
runs. When tmux is missing the stored status is shown. A profile with no
`state.db` yet gives an empty record (exit 0); one with no `trace.db`, or a
`trace.db` from before schema v2, has no security, link or error data.

`stats security` is the one view that probes and writes: it runs the host
security probes, stores the signals in `trace.db` (creating it, or migrating
it to schema v2, when needed) and the option digest key in
`<profile>/obs/security-digest.key`, then prints the record. Every other
view reads what the last probe run stored.

A new `trace.db` is created `0600` without following a link at its own path
(an existing one is tightened to `0600`, anything other than a regular file is
refused). The profile directory itself is trusted like `state.db` beside it:
a process of the same user that replaces the profile directory, or a parent of
it, with a symlink can redirect where `trace.db` is opened. That needs write
access the user's own processes already have, and crosses no user or
privilege boundary.

## Views

| view | shows |
|---|---|
| `sessions` (default) | one line per session, sorted by status then last activity, with a summary line for the box and profile |
| `costs` | tokens, estimated cost (`est.`) and unpriced tokens per project path, account and tool |
| `status` | sessions per status, and time in each status today when status history exists |
| `security` | probes the host now; then the UNSAFE block, what changed since the last run (`NEW`), the probe outcomes and every signal the run saw. The first run is the baseline: nothing in it is new or unsafe |
| `harnesses` | the capture coverage registry: per harness, the mode of each signal (exact, sse, transcript, pane, none) and how many sessions use it |
| `errors` | sessions with recorded error kinds or PR/issue/review links: kinds with counts, time since the last error, links as `owner/repo#N` |

`stats errors`, and the `links` and `errors` of each session in the JSON,
only read what is already stored in `trace.db`'s `obs_session_link` and
`obs_session_error`. `agent-deck stats collect` fills them (its transcript
scan of live Claude and Codex sessions); until it has run, they stay
empty, and `stats errors` says so.

The default view starts with an `UNSAFE` block when a security signal is
active: severity `high`, first seen after the baseline run and within the
alert window (`[observability] security_alert_hours`, 24 by default), and
still seen by the latest run (a login, one moment in time, stays active for
the whole window). The sessions view prints `n/a` for tokens and cost when
the coverage registry says the session's harness cannot report them, and
adds a TIME TODAY column (the two longest states since midnight) when the
profile has status history.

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
| `--fleet` | the fleet view (`agent-deck.fleet/v1` with `--json`) instead of this profile's sessions; no view or filters |
| `--from <dir>` | with `--fleet`: read box snapshots from this directory instead of `<profile>/obs/fleet` |

Filters match the values as printed (control characters removed), so a
value copied from the output selects its sessions.

Exit status: 0 on success, 2 for a bad flag or view, 1 when the `state.db`
or `trace.db` cannot be read (or, for `stats security`, written).

## `GET /api/stats`

The web server (`agent-deck web`) serves the same JSON record for its
profile at `GET /api/stats`, behind the same auth as `/api/costs/*` (bearer
token or signed-in cookie; never a query-string token; 401 without it). Only
`GET`. A `POST`, `PUT`, `PATCH` or `DELETE` passes the server's cross-origin
guard first: when a token is set and the request carries no matching
`Origin` or `Referer`, it gets 403 (`CROSS_ORIGIN_BLOCKED`); one that passes
the guard gets 405. It never probes. The status of each session is the one
`/api/menu` shows (the same snapshot, so no tmux beyond a menu refresh). Query parameters mirror the
flags: `tool`, `group`, `account`, `status` (comma-separated), `all`
(`1`/`true`) and `since` (`30m`, `24h`, `7d`); a bad value is a 400. Without a
stats source (a server built without one) the answer is 503.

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
    "status_history": false, "cost_events": true, "quota": true,
    "trace_db": true, "security_signals": true, "session_links": true
  },
  "sessions": [ { "...": "see Session" } ],
  "totals": {
    "sessions": 4, "archived": 0, "with_usage": 3, "without_usage": 1,
    "usage": { "known": true, "today": { "...": "TokenWindow" }, "last_7d": { "...": "TokenWindow" } }
  },
  "costs": { "by_project": [], "by_account": [], "by_tool": [] },
  "status": { "history_available": false, "counts": [ { "status": "waiting", "sessions": 1, "seconds_today": null } ] },
  "security": { "...": "see Security; absent without security signals" },
  "harnesses": [ { "...": "see Harnesses" } ]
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
| `status_since` | time, optional | when the status last changed; absent when the live status differs from the stored one (when it changed is unknown) |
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
| `links` | list of Link, optional | GitHub links seen in the session's transcript |
| `errors` | list of ErrorCount, optional | error kinds the session's transcript recorded |

### Usage and TokenWindow

`usage` is `{ "known": bool, "today": TokenWindow|null, "last_7d": TokenWindow|null }`.
`known` is false when the session has no usage events at all, or when
`state.db` has no `cost_events` table with the token and cost columns
(`sources.cost_events` is then false); both windows are then `null`. "today" starts at local midnight; "last_7d" is the 7 days
before `generated_at`. Both windows end at `generated_at`: an event dated
later (a clock ahead of the reader) is left out.

TokenWindow: `input`, `output`, `cache_read`, `cache_write`, `events`,
`cost_microdollars`, `unpriced_tokens` (integers; 1 USD = 1,000,000
microdollars). The cost is an estimate at API prices from the same price
table and `[costs.pricing]` overrides as `agent-deck costs`: each event is
priced by its model, not by the cost stored with it. `unpriced_tokens` are
the tokens (all four kinds) of models with no known price; they are not in
`cost_microdollars`, so an unknown model never shows as $0.

In the text and markdown views tokens come first and every cost column is
labelled `est.`. A cost cell with unpriced tokens reads `$1.20+unpriced`,
or `unpriced` when no token of the window had a price; the summary line adds
`unpriced tokens 7d`. A subscription session (billing `subscription`) shows
its plan's 7-day limit use (`63% 7d`) in the `est. cost 7d` column, or `-`
without a 7-day figure, never a dollar figure; in the costs view a
subscription account shows `-` for cost. The JSON keeps the estimate for
every session.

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
when neither is known it is left out. When the live status differs from
the stored one, the time after the last stored change is left out too: the
stored status ended then, at an unknown time. Status history timestamps may be Unix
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

### Sources

`state_db`, `status_changes`, `substates`, `status_history`, `cost_events`,
`quota`: which `state.db` inputs and the quota cache were present.
`trace_db`: the profile's `trace.db` exists and was read.
`security_signals`: it has the security signal table (schema v2).
`session_links`: it has the session link and error tables (schema v2).

### Link and ErrorCount

Link: `kind` (`pr`, `issue`, `review`), `owner`, `repo`, `number`, `url`
(rebuilt from owner, repo and number, never copied from the transcript),
`first_seen`. ErrorCount: `kind` (`api_error`, `rate_limit`, `auth`,
`tool_error`), `count`, `first_at`, `last_at`. Never an error message.

### Security

Present when `trace.db` has the security signal table.

| field | type | meaning |
|---|---|---|
| `live` | bool | true when this run probed the host (`stats security`) |
| `last_run_at` | time, optional | when the probes last ran |
| `baseline_at` | time, optional | when the first (baseline) run was |
| `runs` | int | probe runs stored so far (1: only the baseline) |
| `counts` | `{ "high", "warn", "info" }` | signals the latest run saw, per severity |
| `unsafe` | list of SecuritySignal | the active high signals the UNSAFE block shows |
| `new` | list of SecuritySignal, optional | what this run found changed; only when `live` |
| `signals` | list of SecuritySignal | what the latest run saw, highest severity first, newest first |
| `probes` | list of `{ "name", "status", "reason" }`, optional | probe outcomes (`ok`, `unavailable`, `skipped`); only when `live` |
| `failed_logins` | int, optional | failed-login count of a live run, when readable |

SecuritySignal: `kind`, `key`, `severity` (`info`, `warn`, `high`),
`change` (in `new`: `new`, `raised`, `widened`, `narrowed`,
`reappeared`, `unverified`; in `unsafe` always `new`, as every unsafe signal
was first seen after the baseline; absent in `signals`), `first_seen`,
`last_seen`. Kinds and keys are
listed in the [security signals reference](obs-security-signals.md); a
signal's metadata (key option digests, process names) stays in `trace.db`.

### Harnesses

One entry per row of the [coverage registry](obs-harness-coverage.md):
`harness`, then the capture mode of each signal (`status`, `transitions`,
`tokens`, `cost`, `working_on`, `links`, `errors`: `exact`, `sse`,
`transcript`, `pane` or `none`), and `sessions`, how many of the report's
sessions use it (user-defined tools count under `custom`).
