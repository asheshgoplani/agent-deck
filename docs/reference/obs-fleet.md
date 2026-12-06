# Snapshots and the fleet view (`internal/obs/fleet`)

[Back to the README](../../README.md) . [Observability guide](../guide/observability.md) . [`stats` reference](stats.md)

Part of the observability layer. Each box writes one small, scrubbed
snapshot of its `agent-deck stats` record; `agent-deck stats --fleet` merges
the snapshots of every box into one view. Getting the files from one box to
another is left to you (an ops collector over a forced-command ssh key, a
shared folder, `scp`): agent-deck itself never opens a network connection or
runs ssh for this.

```text
agent-deck [-p profile] stats collect [--print]
agent-deck [-p profile] stats --fleet [--from DIR] [--json|--markdown]
```

## `stats collect`

One idempotent run, usually from a timer every 10 minutes:

1. Probes the host security signals and stores them in `trace.db`, exactly
   like `stats security` ([security signals](obs-security-signals.md)).
2. Scans the transcript of every live (not archived) local Claude or Codex
   session for PR/issue/review links and error kinds, incrementally and
   read-only ([session links](obs-session-links.md)). Transcript paths come
   from the stored session ids, without pane access.
3. Runs the retention prune (the `[observability]` keys) over `state.db` and
   `trace.db`.
4. Builds the profile's stats record (read-only) and writes
   `<profile>/obs/snapshot.json`: mode 0600, in a 0700 directory, written to a
   temp file in the same directory and renamed over the old one. A symlink
   at that path is replaced, not followed.

A failed probe, scan or prune does not stop the run: the snapshot is still
written, its `collect.problems` names the step (`security`, `links`,
`retention`) and a warning goes to stderr. Exit 1 only when the profile
cannot be resolved, its session storage cannot be opened, the record cannot
be built or the file cannot be written.

The snapshot's `box` is the host name, made safe for a file name: a
character outside `A-Z a-z 0-9 . _ -` becomes `-`, a name over 64
characters is cut to its first label (then to 64), and an empty one is
`local`.

`--print` also writes the snapshot JSON to stdout, and nothing else, so a
forced command can run `agent-deck stats collect --print` instead of `cat`.
Without it, one summary line goes to stdout.

## Snapshot schema `agent-deck.snapshot/v1`

A fixed Go struct (`fleet.Snapshot`), no maps and no free-form values. Every
field has a privacy class in a `privacy:"..."` struct tag, and
`TestSnapshotPrivacyClasses` compares the full list with the reviewed
`internal/obs/fleet/testdata/privacy_classes.golden`: adding a field without
a class, or without updating the golden, fails the test. Fields may be added
within v1 (readers ignore unknown fields); a rename, removal or change of
meaning moves the schema to v2.

| class | meaning | fields |
|---|---|---|
| `metadata` | enums, ids and names agent-deck sets | `schema`, `box`, `profile`, `titles_included`, session `id`, `tool`, `status`, `substate`, `account` (slot name), `archived`, `billing`, usage `known`, limit `stale`, link `kind` and `repo` (`owner/repo`), error `kind`, status names, signal `kind`, `severity`, `change`, `collect.security_probed`, `collect.problems` |
| `number` | counts, tokens, cost | token windows (`input`, `output`, `cache_read`, `cache_write`, `events`, `cost_microdollars`), limit percentages, link `number`, error `count`, session totals, signal counts, `collect` counters |
| `time` | timestamps (UTC) | `taken_at`, `status_since`, `last_activity`, error `last_at`, signal `first_seen` / `last_seen`, `security.last_run_at` |
| `path_class` | a path reduced to its last two segments | session `project` |
| `owner_redacted` | free text the user wrote | session `title`, `group`, `branch` |

Shape:

```json
{
  "schema": "agent-deck.snapshot/v1",
  "box": "deckbox",
  "profile": "default",
  "taken_at": "2026-12-06T12:00:00Z",
  "titles_included": false,
  "collect": {"duration_ms": 180, "security_probed": true, "transcripts_scanned": 12, "scan_errors": 0, "pruned": 40},
  "sessions": [
    {"id": "s-1", "tool": "claude", "status": "running", "status_since": "...", "account": "work",
     "project": "~/src/api", "archived": false, "last_activity": "...", "billing": "subscription",
     "usage": {"known": true, "today": {"input": 100, "output": 50, "cache_read": 0, "cache_write": 0, "events": 3, "cost_microdollars": 1500},
               "last_7d": {"...": "..."}},
     "limit": {"five_hour_pct": 42.5, "seven_day_pct": null, "stale": false},
     "links": [{"kind": "pr", "repo": "acme/api", "number": 12}],
     "errors": [{"kind": "rate_limit", "count": 2, "last_at": "..."}]}
  ],
  "totals": {"sessions": 1, "archived": 0, "with_usage": 1, "without_usage": 0, "usage": {"...": "..."},
             "by_status": [{"status": "running", "sessions": 1}]},
  "security": {"last_run_at": "...", "high": 1, "warn": 0, "info": 3,
               "unsafe": [{"kind": "ssh_key", "severity": "high", "change": "new", "first_seen": "...", "last_seen": "..."}]}
}
```

Unknown usage is `"known": false` with `null` windows, never zeros.

### Privacy

- Never in a snapshot: prompt text, tool input or output, transcript lines,
  transcript paths or the link scanner's cursor rows, file contents,
  environment values, key material, security signal keys (fingerprints,
  `tcp4/any/22`, file names) or their metadata, link URLs, the session's
  task description and its "working on" line (both can hold text an
  auto-namer took from a prompt, which the scrubber keeps), not even with
  `snapshot_titles = true`.
- `project` is the project path cleaned and cut to its last two segments:
  `~/src/api` or `~/…/src/api` under the home directory; under another
  account's home the user name is replaced (`/home/…`, `/home/…/api`,
  `/Users/…/src/api`); `/…/y/z` elsewhere. Neither a user name nor the full
  tree leaves the box.
- `title`, `group` and `branch` are empty unless the box owner
  sets `[observability] snapshot_titles = true`. Even then they pass the
  trace scrubber (API keys, tokens, JWTs, long opaque blobs are redacted)
  and lose control characters. The scrubber keeps ordinary words: a title
  is carried as the deck shows it, and with `sync_title` on that can be
  the name Claude gave the session, which may echo words of a prompt.
  Leave `snapshot_titles` off (the default), or lock such titles, if that
  must not leave the box.
- Every string is held to its class when the snapshot is written and again
  when a snapshot file is read: a `metadata` value must be one word of
  letters, digits and `._:@+/=-` (at most 128 characters) or it becomes
  `?`; `collect.problems` keeps only `security`, `links` and `retention`;
  a signal `severity` other than `high`, `warn` or `info` becomes `?`;
  `project` and owner-redacted text are scrubbed, stripped of control
  characters and cut to 256 bytes; owner-redacted fields are emptied when
  `titles_included` is false. So a hand-edited or foreign file cannot put
  free text into any form of `stats --fleet`, `--json` included.

```toml
[observability]
snapshot_titles = false   # default; true adds scrubbed titles, groups, branches
```

## `stats --fleet`

Reads every regular `*.json` file directly in `<profile>/obs/fleet/` (or
`--from DIR`), builds this profile's record now (read-only, like `stats
--json`) and merges them:

- One line per box: profile, age of its snapshot, `fresh` or `stale` (older
  than 30 minutes, or dated more than 5 minutes in the future), sessions,
  sessions per status, tokens today and over 7 days, estimated 7-day cost,
  and the count of high signals its last security run saw, with `(N new)`
  for the active unsafe ones.
- A summary line with the totals over every box: boxes, stale boxes,
  sessions, tokens and estimated cost. A box with unknown usage adds
  nothing; if no box knows its usage the totals print `n/a`.
- An `UNSAFE` block on top with every box's active new high security signal
  (box, kind, change, first seen); boxes with such a signal sort first,
  then boxes with any other high signal.
- A box seen twice (by box name and profile) counts once, the newest
  snapshot winning; this box's live record wins over an old copy of itself.
  The match is by name: a copy of this box stored under another name (an
  ssh alias that differs from the host name) shows as a second box, so a
  hub collector should not copy the hub's own snapshot into the fleet
  directory.
- Files that cannot be used (not JSON, wrong schema, no box name or time, a
  symlink, a FIFO, larger than 16 MiB) are listed under "Unreadable
  snapshots" with a short reason; they never fail the view. A missing
  directory is an empty fleet. Subdirectories and dot files are skipped.
- Every string read from a snapshot is stripped of control and bidi
  characters before it is printed.

Local files only: no ssh, no network, no tmux. On 10 boxes x 200 sessions it
takes well under a second (tested). `--json` prints the `agent-deck.fleet/v1`
record:

| field | meaning |
|---|---|
| `schema`, `generated_at`, `stale_after_seconds` | the view |
| `unsafe[]` | `box`, `kind`, `severity`, `change`, `first_seen`, `last_seen` |
| `boxes[]` | `box`, `profile`, `local`, `taken_at`, `age_seconds`, `stale`, `sessions`, `with_usage`, `usage`, `by_status`, `high_signals` (active unsafe), `security_high` (all high), `security_run_at` |
| `totals` | `boxes`, `stale_boxes`, `sessions`, `with_usage`, `without_usage`, `usage` |
| `problems[]` | `file`, `reason` |

`--fleet` takes no view and no session filters; `--from` needs `--fleet`
(exit 2 otherwise).

## Getting snapshots to one box

agent-deck only writes and reads files. A typical setup pulls each box's
snapshot onto one hub box into `<profile>/obs/fleet/<box>.json`:

- On each box, a dedicated read-only key in `~/.ssh/authorized_keys` whose
  forced command can do one thing, print the snapshot:

  ```text
  restrict,command="/bin/cat /home/<user>/.local/share/agent-deck/profiles/default/obs/snapshot.json" ssh-ed25519 AAAA... hub-obs-fleet
  ```

  `restrict` turns off forwarding and the pty, and the forced command
  ignores whatever the client asks to run. Use the path `stats collect`
  printed (macOS keeps it under `~/Library/Application Support/agent-deck/`).
  `command="agent-deck stats collect --print"` also works and makes the pull
  itself refresh the snapshot.
- On the hub, a collector that runs `ssh <box-alias>` with no command, checks
  the JSON is `agent-deck.snapshot/v1`, and writes it to
  `<profile>/obs/fleet/<box>.json` with mode 0600.

## Run `stats collect` every 10 minutes

Nothing is installed for you. Pick one.

### Linux: systemd user timer

`~/.config/systemd/user/agent-deck-stats-collect.service`:

```ini
[Unit]
Description=agent-deck stats collect (observability snapshot)

[Service]
Type=oneshot
ExecStart=%h/.local/bin/agent-deck stats collect
Nice=10
IOSchedulingClass=idle
```

`~/.config/systemd/user/agent-deck-stats-collect.timer`:

```ini
[Unit]
Description=agent-deck stats collect every 10 minutes

[Timer]
OnBootSec=2min
OnUnitActiveSec=10min
RandomizedDelaySec=30s
Persistent=true

[Install]
WantedBy=timers.target
```

```bash
systemctl --user daemon-reload
systemctl --user enable --now agent-deck-stats-collect.timer
systemctl --user list-timers agent-deck-stats-collect.timer
```

Adjust `ExecStart` to where `agent-deck` is installed (`command -v
agent-deck`), and add `-p <profile>` for another profile.

### macOS: launchd agent

`~/Library/LaunchAgents/com.agent-deck.stats-collect.plist`:

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>com.agent-deck.stats-collect</string>
  <key>ProgramArguments</key>
  <array>
    <string>/opt/homebrew/bin/agent-deck</string>
    <string>stats</string>
    <string>collect</string>
  </array>
  <key>StartInterval</key>
  <integer>600</integer>
  <key>RunAtLoad</key>
  <true/>
  <key>LowPriorityIO</key>
  <true/>
  <key>Nice</key>
  <integer>10</integer>
</dict>
</plist>
```

```bash
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.agent-deck.stats-collect.plist
launchctl print gui/$(id -u)/com.agent-deck.stats-collect | head
```

## Not yet

- Gemini and Pi transcripts are not scanned by `stats collect` (no
  path resolver from session metadata yet), so those sessions have no links
  or error kinds yet.
- The running TUI or daemon does not call `stats collect` on its tick; use a
  timer.
- Fleet copies are not pruned by agent-deck: `stats --fleet` shows every
  file in the directory (old ones marked `stale`). Removing copies older
  than 7 days is the collector's job.
- No per-session rows across boxes in the fleet view (one line per box);
  read a box's snapshot for its sessions.
