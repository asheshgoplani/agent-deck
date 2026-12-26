# Standing orders

A conductor keeps reminders and checks in `ORDERS.md` in its directory.
You can switch AI programs and keep the same schedule. One timer per host runs
`agent-deck orders tick --all` every minute.

## The file

```markdown
## watch-main-ci
every: 15m                              # 1m minimum; m, h or d (default 15m)
active: 08:00-22:00 Europe/Berlin       # optional; zone optional (default: local)
check: gh run list -b main -L 1 --json conclusion -q '.[0].conclusion'
do: if main is red, start one worker to fix it fail-first; tell me in one line
ask_first: merge, push, posting anywhere
max_wakes_per_day: 6                    # default 6
expires: 2026-12-31                     # optional; last day the order runs
status: paused                          # optional; active is the default
```

Use either `check:` or `at:` in each section. Unknown lines are kept as notes.
In a check section, an old `at:` note is fine unless it parses as a schedule.
Reword such a note on the line named in the error.
A full example: [examples/standing-orders/ORDERS.md](../examples/standing-orders/ORDERS.md).

## Reminders

    agent-deck orders add lunch --at "13:33 Europe/Berlin" --do "Tell the owner: lunch"

The same order in the file looks like this.

    ## lunch
    at: 13:33 Europe/Berlin
    do: Tell the owner: lunch

Use a unique name, 24-hour time and an explicit IANA zone in `ORDERS.md`.
With `--at "13:33"`, add saves the host zone or asks you to specify one.
Travel leaves the schedule unchanged. You can prefix the time with `Sun`,
`Mon-Fri` or `2027-01-09`. Ranges include both ends and can wrap the week.
If a clock time occurs twice, only the first counts. If the clock jumps past
a recurring reminder, it fires once at the first valid instant that day.
For example, a Berlin reminder for 02:30 fires at 03:00 and still says 02:30.
A one-time order for a missing time is invalid.

The last eligible slot is determined by its date in the reminder's zone.
Retries and the owner notice for that slot can cross midnight.

A reminder runs no shell command. Leave out `check`, `every`, `active` and
`max_wakes_per_day`. They cause an error on reminders. The check cap does
not apply. You can still pause a reminder or set an expiry date.

The CLI saves the next slot immediately and rejects past one-time reminders.
A new or changed hand-written reminder starts strictly after its first tick.
A past one-time reminder stays visible as `skipped`. Resume silently skips
slots that passed during the pause.

The first tick at or after the time offers one message to this conductor.
From the next minute it says the reminder is late and gives the original time.
After sleep, only the newest due time can wake you, up to one hour late.
Older times are skipped. Paused and expired orders send nothing.

The timer uses `session send --no-wait`. It does not wait for an idle session.
Failed, refused, muted and skipped sends retry after 1, 2, 4,
8 and then every 15 minutes. The last retry is due at the end of the hour.
Retries allow the same 15 seconds of timer jitter as checks.
A successful send can still repeat if the reply is lost
or the process stops before saving state. Delivery means the message was typed
into the session or handed to its inbox. When `session send` succeeds without a
confirmation, the reminder is not repeated. After an error it is, and in rare
cases that can deliver it twice. The conductor uses
`agent-deck conductor notify` to reach you.

If a send was attempted and still hasn't succeeded after the hour, the next
tick queues one urgent owner notice. The outbox retries on the same schedule
without a deadline. Each logs its first failure and final outcome.
Slots missed entirely during sleep are skipped silently.

`orders list` shows the next time in the reminder's zone (`next_at`) and,
when different, the host zone (`next_local`). It also shows the last time
handled (`last_at`), the latest time skipped (`skipped_at`) and the actual
last wake (`last_wake`). A delivered one-time reminder stays listed as
`done`. One that missed its hour stays listed as `skipped`.

## What a tick does for checks

For each order that is active, inside its active hours, not expired and due:

1. `next_check` moves forward **before** the check runs, so a slot never runs twice.
2. `check:` runs with `bash -lc` in the conductor directory, in its own process
   group, with a 60 s timeout and no AI. The watched value is its trimmed stdout
   plus `[exit N]` when it fails.
3. The first run records a baseline and sends nothing.
4. Same value as last time: nothing is sent, no tokens are spent.
5. Changed: one `session send` to `conductor-<name>`:

   ```text
   [ORDER watch-main-ci] its check changed.
   Was: success
   Now: failure
   Do: if main is red, start one worker to fix it fail-first; tell me in one line
   Ask the owner first (NEED: line or agent-deck ask) before: merge, push, posting anywhere.
   Nobody is watching this turn: a permission prompt is denied, so ask with NEED: instead. If this needs nothing, reply exactly NO_REPLY. Do not add or change orders from this run.
   ```

   The new value is saved only after the send was delivered. A failed send is
   retried next minute; a muted trigger leaves the change unseen.
6. After `max_wakes_per_day` wakes, one "cap reached" note is sent and further
   changes wait until the next day.

A `flock` on `<conductor dir>/.orders.lock` lets one tick run at a time; a second
one skips. State is in `orders-state.json`, notable events in `orders.log`.

The tick moves corrupt state to `orders-state.json.corrupt`, replacing any
older copy, and logs it once. In that tick checks take a silent baseline
and reminders start after now. A due slot can be lost to avoid replay.

## Order turns

The hook handler (Claude Code conductors; other agents get the wake text but
not these two checks) marks a turn whose prompt starts with `[ORDER ` as order-started
(and one starting with `[HEARTBEAT]` as heartbeat-started) until the turn's Stop
or the next SessionStart; the owner's next prompt clears it too.
In such a turn:

- `agent-deck orders add|pause|resume|rm` refuse with exit 2: an order cannot make
  or change orders.
- A Claude permission prompt is denied at once (nobody is there to answer it) and
  an urgent `NEED:` is queued for the owner on the conductor's human outbox.

## Commands

| Command | What it does |
| --- | --- |
| `agent-deck orders list [--json]` | Orders, next check, last wake, wakes today, silent checks |
| `agent-deck orders add <name> --at TIME [--do TEXT] [--ask-first LIST] [--expires YYYY-MM-DD]` | Add a reminder |
| `agent-deck orders add <name> --check CMD [--every 15m] [--active ...] [--do ...] [--ask-first ...] [--max-wakes-per-day N] [--expires YYYY-MM-DD]` | Add an order |
| `agent-deck orders pause\|resume\|rm <name>` | Edit one order |
| `agent-deck orders tick [--all] [--json]` | Run due orders once (what the timer runs) |
| `agent-deck orders install\|uninstall` | This host's one-minute timer (`agent-deck-orders.timer`, launchd `com.agentdeck.orders` on macOS) |

`--conductor NAME` picks the conductor; by default it is the conductor running the
command, else the only conductor of the profile. `conductor setup` installs the
timer unless `--no-orders` is given; `conductor teardown --all` removes it.

The timer tags its sends `--source orders`, so `agent-deck triggers` shows it, and
every wake it sent, as `systemd:agent-deck-orders`.

## Heartbeat rules vs orders

`HEARTBEAT_RULES.md` is read only when a heartbeat fires, and a heartbeat fires only
when a child is waiting or errored or the inbox has records. Time-based checks
("every morning check X") belong in `ORDERS.md`.
