# Observability: what every session is doing

[Back to the README](../../README.md) . [Guide index](README.md)

`agent-deck stats` answers "what is every session doing, what did it use and
cost, how long has it been in its state, which PRs did it touch, what went
wrong, and is anything on this host unsafe" for one profile, from local data
only. Every view except `stats security` is read-only and needs no network;
the status column is the live one `agent-deck status` shows (tmux is only
queried). Flags and the JSON schema: [stats reference](../reference/stats.md).

```bash
agent-deck stats                 # one line per session; an UNSAFE block first when needed
agent-deck stats costs           # tokens and estimated cost per project, account and tool
agent-deck stats status          # sessions per status, time in each status today
agent-deck stats security        # probe the host now, store the signals, show what is new
agent-deck stats harnesses       # what each harness can report
agent-deck stats errors          # error kinds and PR/issue/review links per session
agent-deck stats --json          # the whole record, schema agent-deck.stats/v1
agent-deck -p work stats --tool claude --since 24h --markdown
```

The web server serves the same record at `GET /api/stats` (see
[Web API](#web-api)).

## Where the data lives

Each profile keeps two local SQLite files; nothing leaves the machine.

| store | holds | written by |
|---|---|---|
| `state.db` (0600) | sessions, `cost_events` (tokens and cost), `status_changes` (latest status), `status_history` (every status change) | agent-deck as it runs |
| `trace.db` (0600) | trace spans and events, and since schema v2 the security signals (`obs_security_signal`) and session links and errors (`obs_session_link`, `obs_session_error`) | `trace ingest`, `stats security`, the link scanner |

A `state.db` that an earlier release created 0644 is set to 0600 the next
time agent-deck opens it to write.

`trace.db` moves from schema v1 to v2 the first time a writer opens it (an
additive, forward-only migration that only creates tables). `stats` opens
both files read-only and never creates them, so an older `trace.db` simply
shows no security, link or error data until something writes to it.

## What is captured, per harness

agent-deck learns about a session through hooks (or the pane, for tools
without hooks), and reads token usage from the tool's own transcript.
`agent-deck stats harnesses` prints the registry behind this, with how many
sessions use each harness; the full table and its CI drift gate are in
[harness coverage](../reference/obs-harness-coverage.md).

| harness | status and transitions | tokens and model | cost | links | errors |
|---|---|---|---|---|---|
| Claude | hooks (exact) | transcript usage | priced estimate; subscription accounts also show plan limit % | transcript | transcript |
| Codex | hooks + notify | transcript `token_count` | priced estimate | transcript | transcript |
| Gemini, Pi | hooks | transcript usage | priced estimate (Pi: depends on the provider; may be tokens only) | transcript | transcript |
| Hermes | hooks | usage from its own store | depends on the provider; may be tokens only | none yet | none |
| OpenCode | SSE | transcript usage | priced estimate | none yet | none |
| Antigravity | hooks | none yet | none | none | none |
| Kimi | hooks | transcript usage | priced estimate | none | none |
| Cursor | hooks | none yet | none | none | none |
| Copilot, custom tools, shell, others | pane | none | none | none | none |

Errors are error kinds and counts from the transcript scan; the pane shows an
error status at most, so harnesses without a scanned transcript show errors
as `n/a`.

"Working on" is always built from metadata: the title (the task
description for auto-named sessions), substate and branch.

Unknown is not zero. A session whose harness cannot report tokens or cost
(the registry says `none`) prints `n/a` in those columns, whatever rows
exist; so does a session with no usage events at all. A session that did
report usage but none in a window shows a real `0` for that window.
User-defined tools are not forced to `n/a`, because a wrapper declared with
`compatible_with` reports like the harness it wraps.

## How to read `stats`

The first line is the summary for this box and profile: session counts per
status, tokens today and over 7 days (input + output), the estimated 7-day
cost (`est.`), the unpriced tokens when there are any, and how many
sessions have no usage data. When a new high security
signal is active, an `UNSAFE` block comes before it (see
[Security signals](#security-signals)).

Each session row then shows:

| column | meaning |
|---|---|
| STATUS | waiting, error, running, starting, queued, idle, stopped (this is also the sort order) |
| FOR | how long the session has been in that status |
| TOOL, TITLE, GROUP, ACCOUNT, BRANCH | session metadata |
| WORKING ON | task description (or title), substate and branch |
| TOKENS TODAY, TOKENS 7D | input + output tokens; `n/a` when the harness reports none |
| EST. COST 7D | estimated cost at API prices, from the same price table as `agent-deck costs`; `+unpriced` (or `unpriced` alone) when some tokens are of a model with no known price, which are never counted as $0; a subscription session shows its plan's 7-day limit use (`63% 7d`) or `-` instead of a price; `n/a` when the harness has no cost |
| LIMIT 5H/7D | Claude sessions only: plan usage of the session's account from the quota cache (`agent-deck hooks install` wires the feed); a Claude session with no account slot reads the default login's cache, as `agent-deck limits` does; `(stale)` when older than 30 minutes |
| ACTIVE | time since the last activity (creation, access, send, status change); FOR and ACTIVE print `future` for a stored time after the report time |
| TIME TODAY | only when the profile has status history: the two states the session spent longest in since local midnight, e.g. `running 9h55m, idle 2h00m` |

`stats costs` groups the same numbers by project path, account and tool,
including cache read/write tokens and unpriced tokens; a subscription
account shows `-` for cost. `stats status` counts sessions per status
(every status is listed, at 0 when no session has it) and, with status
history, the time all selected sessions spent in each status since local
midnight. Without status history that column is `n/a`.

Archived sessions are left out unless you pass `--all`.

## Status history

Every status change is appended to `state.db`'s `status_history` by SQLite
triggers, so `stats` can show the last transitions and the time in each
state today (`history` in each session's JSON, the TIME TODAY column, the
status view). A session's first row (no previous status, written e.g. by
the first save after an upgrade for every existing session) only records
the status it was in: it is not counted as a transition or as activity, so
upgrading does not make dormant sessions look active. Details:
[status history](../reference/obs-status-history.md).

## Security signals

`agent-deck stats security` runs the host probes once and stores what they
found in the profile's `trace.db`:

- SSH logins since the last run, by source class (loopback, Tailscale,
  private, public), and failed logins per hour;
- `authorized_keys` keys by fingerprint, with their options class;
- listening TCP ports by bind class and owning process name;
- secret files (SSH private keys, agent-deck config and databases, Claude
  and Codex credentials) readable or writable by others, by path and mode.

Only metadata is stored: classes, counts, fingerprints, modes. Never file
contents, key material, raw addresses or env values. What each probe reads
on Linux and macOS, the severities and the diffing rules:
[security signals reference](../reference/obs-security-signals.md).

The first run is the baseline: it records the host as it is and reports
nothing as new or unsafe. Each later run lists what changed (`NEW since the
last run`: a new key, a new port bound to every address, a key whose access
widened, a file whose mode got wider, a login from a public address).

Only `stats security` probes. Every other view, and `GET /api/stats`, reads
the signals the last run stored. When a high signal is active, the default
view starts with an `UNSAFE` block. Active means all of these:

- severity `high`;
- first seen after the baseline run;
- first seen within the alert window, 24 hours by default
  (`[observability] security_alert_hours`);
- still seen by the latest run. A login is a single moment that no later run
  sees again, so it stays active for the whole window. When a probe cannot
  read its source (the port table, say), what it saw before is unknown, not
  cleared: its signals stay listed until a run that can read the source no
  longer sees them.

To be warned, run `agent-deck stats security` on a schedule (a cron job or a
systemd user timer, every 15 minutes is plenty). The digest key that lets a
run notice changed `authorized_keys` options is kept in
`<profile>/obs/security-digest.key` (0600), outside `trace.db`.

## Session links and errors

For each session, agent-deck can record the GitHub pull requests, issues and
reviews its transcript mentions, and how often it hit each error kind
(`api_error`, `rate_limit`, `auth`, `tool_error`). A link is kept as owner,
repo and number, with a URL rebuilt from them; an error as a kind, a count
and two times. Never the message or the transcript line. How transcripts are
read (read-only, incrementally, only inside the tool's transcript roots):
[session links reference](../reference/obs-session-links.md).

`agent-deck stats errors` lists the sessions with errors or links, and every
session's JSON carries `links` and `errors`. The scanner that fills these
tables runs from the collector, `agent-deck stats collect` (live local Claude,
Codex, Gemini, Pi and OpenCode sessions); the view reads whatever it stored.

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
- Security signals carry kinds, keys (a key fingerprint, `tcp4/any/22`,
  `~/.ssh/id_ed25519@0644`), severities and times. Signal keys pass the
  scrubber too, except an `authorized_key` key that is exactly a
  `SHA256:` fingerprint as `ssh-keygen -l` prints it: that is the hash of
  a public key, not a secret, and is shown as it is. The metadata blob (key
  option digests, process names) stays in `trace.db` and is not in the
  record.
- Links are rebuilt from owner, repo and number; errors are enum kinds.
- The fleet snapshot is narrower still: never a title, group, branch or
  "working on" (there is no opt-in), project paths reduced to a class under
  your home, no signal keys, no link URLs, every field held to a strict
  allow-list
  ([fleet reference](../reference/obs-fleet.md#privacy)).
- The JSON record is a fixed Go struct (no free-form maps), so every field it
  can carry is listed in the [reference](../reference/stats.md).

## Web API

`GET /api/stats` returns the same `agent-deck.stats/v1` JSON as
`agent-deck stats --json` for the web server's profile. It sits behind the
web server's auth exactly like `/api/costs/*` (a bearer token or the signed-in
cookie; a token in the query string is refused), answers only `GET`, and
never probes: its security block is what the last `stats security` run
stored. The CLI filters are query parameters: `tool`, `group`, `account`,
`status` (comma-separated), `all=1` and `since` (`30m`, `24h`, `7d`).
The record carries metadata only, but that includes each session's project
path (as the web session list already does) and the host's stored security
signals (listening ports, key fingerprints, login users): give the web
server a token whenever it listens beyond loopback.

```bash
curl -s -H "Authorization: Bearer $TOKEN" 'http://127.0.0.1:8420/api/stats?tool=claude&since=24h'
```

## Retention

agent-deck prunes once when the TUI or web server starts, in the same place
as the cost-event purge. One-shot commands such as `agent-deck stats` never
prune. The prune runs in the background, so a large `trace.db` does not
slow startup. One entry point applies every window below; each key takes
days (`0` or unset: the default; a negative value turns that prune off;
values above 36500, which is 100 years, count as 36500).

| data | kept | key |
|---|---|---|
| `cost_events` (tokens, cost) | 90 days | `[costs] retention_days` |
| `status_changes` (latest status per session) | while the session exists | |
| `status_history` (every status change) | 30 days; each live session keeps its newest row | `[observability] status_history_days` |
| security signals | 90 days after a run last saw them | `[observability] security_days` |
| session links and errors | 90 days (links by first seen, kept while their session is still scanned; errors by last seen) | `[observability] links_days` |
| trace spans and events (`trace.db`) | 30 days | `[observability] trace_days` |

```toml
[observability]
status_history_days  = 30
security_days        = 90
links_days           = 90
trace_days           = 30
security_alert_hours = 24
```

The prune opens `trace.db` only when it already exists. Read-only `stats`
views store nothing.

## Reference pages

- [`agent-deck stats` reference](../reference/stats.md): every flag, view and JSON field.
- [Status history](../reference/obs-status-history.md): the `status_history` table and its API.
- [Security signals](../reference/obs-security-signals.md): probes, sources per OS, severities, diffing, privacy.
- [Session links and errors](../reference/obs-session-links.md): transcript scanning, link and error kinds.
- [Harness coverage](../reference/obs-harness-coverage.md): capture mode per harness and signal, the CI drift gate.
- [Snapshots and the fleet view](../reference/obs-fleet.md): `stats collect`, the snapshot schema and privacy classes, `stats --fleet`, timers.
- [Config keys](../reference/config-keys.md) and the [config reference](../../skills/agent-deck/references/config-reference.md#observability-section) for `[observability]`.

## Fleet: every box in one view

Each box can write a small scrubbed snapshot of its record, and one box can
show all of them:

```bash
agent-deck stats collect            # probe, scan links/errors, prune, write <profile>/obs/snapshot.json
agent-deck stats --fleet            # this box + every <profile>/obs/fleet/<box>.json
agent-deck stats --fleet --from ~/snapshots --json
```

- `stats collect` is idempotent and meant for a timer every 10 minutes (a
  systemd user timer or a launchd agent; examples in the
  [fleet reference](../reference/obs-fleet.md#run-stats-collect-every-10-minutes)).
  Nothing installs one for you.
- The snapshot (`agent-deck.snapshot/v1`, mode 0600, in a 0700 `obs`
  directory) carries numbers and metadata only: session ids, tools,
  statuses, account slots, a project path class (`~/<last two segments>`
  under your home, `(outside-home)` for anything else), tokens, unpriced
  tokens and estimated cost, error kinds, PR repo and number, security
  signal kinds, severities and changes with counts. Never a title,
  "working on", description, group, branch or substate, and no setting
  adds one. Every field has a privacy class pinned by a golden test, and
  is checked against a strict allow-list before the file is written.
- `stats --fleet` reads local files only (never ssh, never network): one
  line per box with the age of its snapshot, boxes older than 30 minutes
  marked `stale`, tokens and cost summed over all boxes, any box's
  unsafe security signal at the top and boxes with a high signal first.
  Snapshot files are checked field by field when read: one field outside
  the allow-list, a symlink, or a file others can read or write rejects
  the whole file with a fixed reason, so a foreign file cannot put free
  text into the view. If this box's own record cannot be built, it shows
  as an error; an old snapshot never stands in.
- Copying the snapshots between boxes is up to you; the reference shows a
  forced-command ssh key that can only print the snapshot.
