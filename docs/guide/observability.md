# Observability: what every session is doing

[Back to the README](../../README.md) . [Guide index](README.md)

`agent-deck stats` answers "what is every session doing, what did it use and
cost, and how long has it been in its state" for one profile, from local data
only. It is read-only, needs no network and never calls tmux. Flags and the
JSON schema: [stats reference](../reference/stats.md).

```bash
agent-deck stats                 # one line per session, sorted by status then activity
agent-deck stats costs           # tokens and estimated cost per project, account and tool
agent-deck stats status          # sessions per status, time in each status today
agent-deck stats --json          # the whole record, schema agent-deck.stats/v1
agent-deck -p work stats --tool claude --since 24h --markdown
```

## What is captured, per harness

agent-deck learns about a session through hooks (or the pane, for tools
without hooks), and reads token usage from the tool's own transcript. What
each harness gives today:

| harness | status and transitions | tokens and model | cost | "working on" | capture path |
|---|---|---|---|---|---|
| Claude | hooks (exact) | transcript usage | priced estimate; subscription accounts also show plan limit % | title (task description for auto-named sessions), substate, branch | hooks + transcript |
| Codex | hooks + notify | transcript `token_count` | priced estimate | title (task description for auto-named sessions) | hooks + transcript |
| Gemini | hooks | transcript usage | priced estimate | title | hooks + transcript |
| Hermes | hooks | transcript usage | depends on the provider; may be tokens only | title | hooks + transcript |
| Pi | hooks | transcript usage | depends on the provider | title | hooks + transcript |
| OpenCode | SSE | transcript usage | priced estimate | title | SSE + transcript |
| Antigravity | pane status | none yet | none | title | pane |
| Kimi | hooks | none yet | none | title | hooks |
| Cursor, Copilot | pane | none | none | title | pane |
| custom tools, shell, others | pane | none | none | title | pane |

Token counts reach `stats` through the cost store (`cost_events` in the
profile's `state.db`). Where a harness has no usage source, its sessions show
`n/a`, never `0` or `$0`: unknown is not zero. A session that did report usage
but none in a window shows a real `0` for that window.

## Privacy

`stats` shows numbers and metadata only:

- "Working on" is built from the session title, the task description
  agent-deck captured for auto-named sessions, the substate (for example a
  permission prompt) and the git branch. Never prompt text, tool input or
  output, transcript lines, file contents or environment values.
- Every string `stats` prints from `state.db` (id, title, description,
  tool, group, account, project path, status, substate, branch and status
  history) passes the trace scrubber, which redacts secret-shaped strings
  (API keys, tokens, JWTs, long opaque blobs) with `[redacted]`, and has
  control characters removed.
- The JSON record is a fixed Go struct (no free-form maps), so every field it
  can carry is listed in the [reference](../reference/stats.md).

## How to read `stats`

The first line is the summary for this box and profile: session counts per
status, tokens today and over 7 days (input + output), the estimated 7-day
cost, and how many sessions have no usage data.

Each session row then shows:

| column | meaning |
|---|---|
| STATUS | waiting, error, running, starting, queued, idle, stopped (this is also the sort order) |
| FOR | how long the session has been in that status |
| TOOL, TITLE, GROUP, ACCOUNT, BRANCH | session metadata |
| WORKING ON | task description (or title), substate and branch |
| TOKENS TODAY, TOKENS 7D | input + output tokens; `n/a` when the harness reports none |
| COST 7D | estimated cost at API prices; `sub` marks a subscription account, where the figure is what the tokens would cost, not what you pay |
| LIMIT 5H/7D | Claude sessions only: plan usage of the session's account from the quota cache (`agent-deck hooks install` wires the feed); a Claude session with no account slot reads the default login's cache, as `agent-deck limits` does; `(stale)` when older than 30 minutes |
| ACTIVE | time since the last activity (creation, access, send, status change); FOR and ACTIVE print `future` for a stored time after the report time |

`stats costs` groups the same numbers by project path, account and tool,
including cache read/write tokens. `stats status` counts sessions per status
(every status is listed, at 0 when no session has it) and, when the profile's `state.db` has status history, the time all selected
sessions spent in each status since local midnight. Without status history
that column is `n/a`.

Archived sessions are left out unless you pass `--all`.

## Retention

| data | kept |
|---|---|
| `cost_events` (tokens, cost) | 90 days by default (`[costs] retention_days`) |
| `status_changes` (latest status per session) | while the session exists |
| `status_history` (every status change) | 30 days (coming with status history) |
| security signals | 90 days after last seen (coming next) |
| session links and errors | 90 days (coming next) |
| trace spans and events (`trace.db`) | 30 days (coming next) |
| `snapshot.json` | latest only; fleet copies 7 days (coming next) |

`stats` itself stores nothing.

## Coming next

- **Security signals**: logins, new SSH keys, new listening ports and secret
  files with wide permissions, metadata only, as `stats security`.
- **Session links and errors**: PR and review URLs a session produced and the
  kinds of errors it hit, shown per session.
- **Harness coverage**: `stats harnesses`, the table above generated from a
  registry that CI keeps in step with the supported tools.
- **Fleet snapshots**: `stats collect` writes a scrubbed snapshot per box;
  `stats --fleet` merges every box's snapshot with its freshness.
- **Status history**: an append-only record of every status change, which
  fills the time-in-state columns.
