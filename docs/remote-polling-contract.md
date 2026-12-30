# Remote polling contract

Every client that polls a remote host for its session list (the TUI, the Mac
app, scripts that call `agent-deck remote sessions --json <name>`) runs
`agent-deck list --json --stats` on that host over SSH. Each listing costs the
host a status pass: a few tmux queries and one pane capture batch, a transcript
tail scan per live Claude session, and a SQLite read. That is cheap once. It
stops being cheap when a client keeps asking while the host is already slow:
the listings start to overlap and every one makes the next one slower.

The incident that prompted this page: a host under memory pressure collected
about 105 concurrent `list --json --stats` processes, started roughly every
30 s by pollers whose earlier calls had timed out on the client side but kept
running on the host. The host only recovered after the stuck listings were
cleared by hand.

A poller must follow these four rules. A new client asks for less on each
poll as well (see "What a poll asks for" below), but the rules hold for every
request it sends.

## 1. Single flight per host

Never start a poll of a host while an earlier poll of the same host is still
running, whatever triggered the new one (timer, push notification, user
refresh, focus retry, a focus refresh of the selected row). Skip it and keep
showing the last good rows. Different
hosts are independent: a slow host must not delay a fast one.

The TUI keys this on the remote name (`beginRemotePoll` / `remotePollActive`
in `internal/ui/remote_poll.go`), and the slot is held until the poll has
really finished.

## 2. Timeout, and stop the remote work with it

Every poll has a deadline, `command_timeout_seconds` for the remote (default
15 s). When the deadline passes the client must end the SSH child process and
not just stop waiting for it. A poll whose SSH child outlives it still loads
the host, and it is invisible to rule 1.

The TUI runs ssh under the poll's context, so the deadline kills the ssh
child. A separate change covers making sure the listing on the host stops
with it.

## 3. Back off when slow or failing

A poll that **fails** (error, timeout, auth failure) adds a strike. The next
automatic poll waits `interval * 2^strikes`, capped at **5 minutes**:

| strikes | wait before next automatic poll (15 s interval) |
|--------:|--------------------------------------------------|
| 0 | 15 s (normal cadence) |
| 1 | 30 s |
| 2 | 60 s |
| 3 | 2 min |
| 4 | 4 min |
| 5+ | 5 min (cap) |

A poll that **succeeds but is slow** (takes longer than half the poll
interval) clears the strikes and rests the host for one interval, so the next
automatic poll waits one extra tick. It never escalates: the host answers, so
its rows must not go stale for minutes. A failure after it starts again at 1
strike.

The first **fast success** (no error, under half the interval) clears the
hold and the normal cadence resumes. While a host is held, show its last good
rows marked as stale. Do not show them as gone.

An explicit user refresh (TUI: Ctrl+R, the retry on an auth failure, or
`session focus --remote` for that host) clears the hold and polls at once,
still subject to rule 1. `remote list --retry` from another process clears it
too, through the poll-state cache. The hold is kept in memory as well, so a
failed write of that cache does not release it.

A host that is always a little slow (a large fleet over a slow link) is polled
every other tick under this rule. Raise its poll interval (`[ui]
remote_session_refresh_secs`) so that a normal poll fits in half of it.

## 4. No new poll while one runs, across processes too

Rule 1 covers one client process. A client that shells out to
`agent-deck remote sessions --json <name>` for each poll (the Mac app does)
must also keep at most one such child per host at a time. It should wait for
the child to exit, or kill it when its own deadline passes, before starting
the next one. It must also apply rule 3 to the child's outcome: a non-zero
exit counts as a strike, and a duration over half the interval rests the host
one interval.

## How the host limits overlapping polls

Independent clients can each obey the single-flight rule and still overload
a host together. Live CLI `list` (including `ls`, `--stats` and `--sync`) and
`status` checks share four slots per user cache directory. This matches the
subprocess limit of a single remote agent. On Linux, when memory pressure
stalls at least one task for 10% or more of the last ten seconds on average
(PSI `some avg10`), a new check needs all four slots. Existing checks may
finish. The next check samples pressure again. Without PSI the limit stays
at four. A cache that cannot be opened or locked disables this safeguard.

A caller that finds all slots busy retries at intervals of 75 to 150 ms for
up to five seconds. Ctrl-C interrupts the wait. If the host is still busy,
ordinary listings and status counts use the stored session states without
checking tmux. They exit successfully and print a warning on stderr.
JSON keeps its usual shape and adds `"live": false` on each list row, on
the status object or on the list result in an envelope. An empty list
stays `[]`, so only stderr signals the fallback in that case. The store
has no reliable time of last observation. Live-only details and timing
statistics may be absent.

Only explicit `list --json --sync` polls return exit code 75 on timeout.
Keep the last good rows and retry under rule 3. Stored rows cannot advance
a sync cursor. The host limits live checks, while external callers still
control how many CLI processes they start.

## What a poll asks for

A client that speaks the sync protocol (`list --json --sync`, see
`internal/session/remote_sync_client.go`) keeps a cursor per host and scope
and asks only for what changed. The TUI applies it this way:

- **Active scope by default.** A poll asks for the sessions that are not
  archived (`--scope active`). Archived rows are asked for (`--scope
  archived`, paged) only while the archived view is open; opening that view
  polls at once. Leaving it keeps the archived rows already held, but polls
  stop asking for them. Every reply carries the remote's active and archived
  totals, so the host preview can say "N archived" without the rows. A
  remote known not to speak `--sync` is asked for everything in one plain
  listing, as before.
- **Focus first.** The first poll of a host in a TUI process starts with a
  focus request (`--focus`) for the rows that matter most, taken from the
  cached rows: the selected row, the voice mic target, and every row that
  was running, waiting or starting, a conductor or a favourite (the remote
  adds its own hot set). Those rows are painted, and drawn as live, before
  the active sync of the same poll runs. Moving the selection onto a remote
  row sends a focus request for that row, at most once per 5 s per row. Both
  hold the host's poll slot (rule 1): a focus refresh is skipped while a
  poll of the host runs or the host is held by backoff (rule 3). A selection
  focus refresh does not count as a poll for the backoff, and a remote not
  known to speak `--sync` gets none (it would be a whole listing).
- **Bare push.** Over the persistent channel the TUI asks the agent for the
  bare feed. Its `changed` events then carry no rows, and each one starts a
  delta poll of that host alone. A push that arrives while that host's poll
  runs is answered by one more poll once it lands. An agent that refuses the
  bare feed keeps pushing listings, which are applied as before.

## What the header says while a poll runs or fails

| state | header | rows |
|---|---|---|
| poll running ≤ 3 s | `· refreshing…` | as last fetched |
| poll running > 3 s | `· updating` | as last fetched |
| last poll timed out, latency probe answered in the last 2 min | `· updating, last good 1m` | last good rows, glyphs dimmed, `· updating, last good 1m` |
| last poll failed otherwise, or timed out with the link down or unmeasured | `· unreachable: <reason>` | `?` and `· last known` |

A row refreshed by a focus request in the last 30 s renders live whatever
the host's state.

## Where this lives

- TUI: `internal/ui/remote_poll.go` (single flight),
  `internal/ui/remote_poll_backoff.go` (backoff) and
  `internal/ui/remote_sync.go` (scopes, focus, bare push, updating state),
  tested by `internal/ui/remote_poll_backoff_test.go` with a fake slow
  fetcher and `internal/ui/remote_sync_tui_test.go` with a fake sync runner.
- Host side: the companion change to `list --json` (perf/list-json-stats)
  captures all live panes with one batched tmux call per socket, so the
  cost of one listing no longer includes one subprocess per live session.
