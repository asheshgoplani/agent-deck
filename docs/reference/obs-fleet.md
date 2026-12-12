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
   This step always runs, so every snapshot answers "is anything unsafe";
   it creates `trace.db` (mode 0600 from the start) when it does not exist
   yet.
2. Scans the transcript of every live (not archived) local Claude, Codex,
   Gemini, Pi or OpenCode session for PR/issue/review links and
   error kinds, incrementally and read-only
   ([session links](obs-session-links.md)). Transcript paths come from the
   stored session ids, without pane access. The scan picks the
   sessions with a supported transcript first; with none it is skipped and
   does not open `trace.db`.
3. Runs the retention prune (the `[observability]` keys) over `state.db` and
   `trace.db`.
4. Builds the profile's stats record (read-only) and writes
   `<profile>/obs/snapshot.json`: mode 0600, written to a temp file in the
   same directory and renamed over the old one. A symlink at that path is
   replaced, not followed. The `obs` directory is made 0700 (an existing
   one is tightened); a symlinked `obs` directory or one owned by another
   user is refused. The snapshot is checked against the allow-list below
   before it is written: one bad field and nothing is written (exit 1 with
   a fixed reason such as `invalid_field`).

A failed probe, scan or prune (or a failed close of the session storage
after the prune, counted as `retention`) does not stop the run: the
snapshot is still written, its `collect.problems` names the step (`security`, `links`,
`retention`) and a warning goes to stderr. Exit 1 only when the profile
cannot be resolved, its session storage cannot be opened, the record cannot
be built or the file cannot be written. Errors and log lines carry only a
fixed reason or step name (`Error: stats collect failed (local_build_failed)`,
`write_failed`, or the allow-list's reason), never an error string: one
can hold a local path, and stderr of a forced-command pull leaves the box.

The snapshot's `box` is the host name, made safe for a file name: a
character outside `A-Z a-z 0-9 . _ -` becomes `-`, a name over 64
characters is cut to its first label (then to 64), and an empty or
secret-shaped one (anything the trace scrubber would redact) is `local`.
A snapshot whose `box` is secret-shaped is refused (`bad_box`).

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
| `metadata` | enums, ids and slot names agent-deck sets | `schema`, `box`, `profile`, session `id`, `tool`, `status`, `account` (slot name), `archived`, `billing`, usage `known`, limit `stale`, link `kind` and `repo` (`owner/repo`), error `kind`, status names, signal `kind`, `severity`, `change`, `collect.security_probed`, `collect.problems` |
| `number` | counts, tokens, cost | token windows (`input`, `output`, `cache_read`, `cache_write`, `events`, `cost_microdollars`, `unpriced_tokens`), limit percentages, link `number`, error `count`, session totals, signal counts, `collect` counters |
| `time` | timestamps (UTC) | `taken_at`, `status_since`, `last_activity`, error `last_at`, signal `first_seen` / `last_seen`, `security.last_run_at` |
| `path_class` | `~/<last two segments>` under the box's home, else `(outside-home)` | session `project` |

Metadata and times beyond ids and counts, all enums, booleans or
timestamps (no text):

- `archived`: whether the session is archived (true/false).
- `billing`: how its cost is counted, `subscription`, `estimate` or
  `unknown`.
- `last_activity`: when the session last did something (UTC).
- `status_since`: when it entered its current status.
- signal `first_seen` / `last_seen`: when the security probe first and last
  saw that signal; `security.last_run_at`: the last probe run.
- error `last_at`: when that error kind was last seen.

There is no free-text class: a snapshot never has a title, "working on",
description, group, branch or substate field, and there is no setting
that adds one.

Shape:

```json
{
  "schema": "agent-deck.snapshot/v1",
  "box": "deckbox",
  "profile": "default",
  "taken_at": "2026-12-06T12:00:00Z",
  "collect": {"duration_ms": 180, "security_probed": true, "transcripts_scanned": 12, "scan_errors": 0, "pruned": 40},
  "sessions": [
    {"id": "s-1", "tool": "claude", "status": "running", "status_since": "...", "account": "work",
     "project": "~/src/api", "archived": false, "last_activity": "...", "billing": "subscription",
     "usage": {"known": true, "today": {"input": 100, "output": 50, "cache_read": 0, "cache_write": 0, "events": 3, "cost_microdollars": 1500, "unpriced_tokens": 0},
               "last_7d": {"...": "..."}},
     "limit": {"five_hour_pct": 42.5, "seven_day_pct": null, "stale": false},
     "links": [{"kind": "pr", "repo": "acme/api", "number": 12}],
     "errors": [{"kind": "rate_limit", "count": 2, "last_at": "..."}]}
  ],
  "totals": {"sessions": 1, "archived": 0, "with_usage": 1, "without_usage": 0, "usage": {"...": "..."},
             "by_status": [{"status": "running", "sessions": 1}]},
  "security": {"last_run_at": "...", "high": 1, "warn": 0, "info": 3,
               "unsafe": [{"kind": "authorized_key", "severity": "high", "change": "new", "first_seen": "...", "last_seen": "..."}]}
}
```

Unknown usage is `"known": false` with `null` windows, never zeros.

### Privacy

- Never in a snapshot: prompt text, tool input or output, transcript lines,
  transcript paths or the link scanner's cursor rows, file contents,
  environment values, key material, security signal keys (fingerprints,
  `tcp4/any/22`, file names) or their metadata, link URLs, and no title,
  "working on" line, task description, group name, branch name or
  substate. There is no opt-in for any of them.
- `project` is a path class. Under the box user's own home (`$HOME`) it is
  `~`, `~/<a>` or `~/<a>/<b>`, the last two segments of the cleaned path;
  each kept segment passes the trace scrubber (a secret-shaped name shows
  as `_redacted_`) and every character outside `A-Z a-z 0-9 . _ @ -`
  becomes `_`. Anything else (another account's home, `/srv/...`, a
  relative path, a path whose `..` leaves home) is `(outside-home)`.
- Every field is held to a strict allow-list when the snapshot is written
  and again when any snapshot file is read:
  - session ids, the account slot, the profile and a link's `owner/repo`
    match `^[A-Za-z0-9._@~/-]{1,128}$` (so no space, control or bidi
    character) and are not secret-shaped (a value the trace scrubber would
    redact, such as an API key or token, is refused); the profile is
    required; `stats collect` writes `unknown` for a slot, profile or repo
    that does not pass; the box
    name is a host name (`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`);
  - `tool` is one of the built-in harness names of the
    [coverage registry](obs-harness-coverage.md) or `custom` (what
    `stats collect` writes for a user-defined tool);
  - `status`, `billing`, link `kind`, error `kind`, signal `kind`,
    `severity`, `change` and `collect.problems` come from fixed sets
    (`stats collect` writes `unknown` for a status or kind it does not know);
  - `project` is one of the path class forms above, and no segment is
    secret-shaped (`stats collect` writes `_redacted_` for a segment that
    is, or becomes so once spaces and other characters are mapped to `_`);
  - every number is finite and not negative; times are within years
    1970-9999.

  One field outside its allow-list rejects the whole file, with a fixed
  reason (`not_json`, `bad_schema`, `bad_box`, `missing_taken_at`,
  `invalid_field`, `too_large`, `not_regular_file`, `symlink`,
  `bad_permissions`, `wrong_owner`, `unreadable`, `box_mismatch`; for this box's own record
  also `local_build_failed` and `write_failed`); the reason never quotes
  the file. Fields this version does not know are ignored and never
  carried. So a hand-edited or foreign file cannot put free text into any
  form of `stats --fleet`, `--json` included.

## `stats --fleet`

Reads every `*.json` file directly in `<profile>/obs/fleet/` (or
`--from DIR`), builds this profile's record now (read-only, like `stats
--json`) and merges them. If this profile's record cannot be built, or
fails the allow-list, the local box is shown as an error with a fixed
reason (`local_build_failed`, or the allow-list's reason); a cached
`snapshot.json` never stands in for it.

- One line per box: profile, age of its snapshot, `fresh` or `stale` (older
  than 30 minutes, or dated more than 5 minutes in the future), sessions,
  sessions per status, tokens today and over 7 days, estimated 7-day cost,
  and the count of high signals its last security run saw, with `(N new)`
  for the active unsafe ones (`-` when that run found none, `n/a` when the
  box has never been probed).
- A summary line with the totals over every box: boxes, stale boxes,
  sessions, tokens and estimated cost. A box with unknown usage adds
  nothing; if no box knows its usage the totals print `n/a`.
- An `UNSAFE` block on top with every box's active new high security signal
  (box, kind, change, first seen); boxes with such a signal sort first,
  then boxes with any other high signal.
- A fleet file must be named `<box>.json` after the `box` inside it;
  any other file is refused with reason `box_mismatch`. That keeps a file
  from standing in for another box; the collector must still choose the
  file name itself (see "Getting snapshots to one box"). One directory
  holds one snapshot per box name: two machines with the same host name,
  or two profiles of one box, cannot both be shown from one directory.
- This box's live record wins over a copy of itself in the directory
  (same box name and profile); the copy is not counted twice.
- The directory must not be a symlink (`stats --fleet` exits 1 with reason
  `symlink`), must be owned by this user (`wrong_owner`) and must not be
  writable by group or others (`bad_permissions`). It is opened once and every file is opened relative to it
  without following a symlink. Files that cannot be used (a symlink, not a
  regular file, owned by another user, readable or writable by group or
  others, larger than 16 MiB, or failing the allow-list) are listed under
  "Unreadable snapshots" with their name (or `(invalid-name)` when the name
  is not a plain `<box>.json` or is secret-shaped) and a fixed reason; they never fail the view
  and add nothing to the totals. A missing directory is an empty fleet.
  Subdirectories and dot files are skipped.
- Every string read from a snapshot is stripped of control and bidi
  characters before it is printed.

Local files only: no ssh, no network. This box's sessions get their live
status as in `stats` (tmux is only queried). On 10 boxes x 200 sessions it
takes well under a second (tested). `--json` prints the `agent-deck.fleet/v1`
record:

| field | meaning |
|---|---|
| `schema`, `generated_at`, `stale_after_seconds` | the view |
| `unsafe[]` | `box`, `kind`, `severity`, `change`, `first_seen`, `last_seen` |
| `boxes[]` | `box`, `profile`, `local`, `taken_at`, `age_seconds`, `stale`, `sessions`, `with_usage`, `usage`, `by_status`, `high_signals` (active unsafe), `security_high` (all high), `security_run_at`, `error` (a fixed reason when the box has no usable record) |
| `totals` | `boxes`, `stale_boxes`, `error_boxes`, `sessions`, `with_usage`, `without_usage`, `usage` |
| `problems[]` | `file`, `reason`; `[]` when every snapshot was readable |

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

  On macOS the path has a space, so quote it inside the command:

  ```text
  restrict,command="/bin/cat '/Users/<user>/Library/Application Support/agent-deck/profiles/default/obs/snapshot.json'" ssh-ed25519 AAAA... hub-obs-fleet
  ```

  `restrict` turns off forwarding and the pty, and the forced command
  ignores whatever the client asks to run. Use the path `stats collect`
  printed.
  `command="agent-deck stats collect --print"` also works and makes the pull
  itself refresh the snapshot.
- On the hub, a collector with a fixed list that maps each ssh alias to
  the box name it expects (the host name `stats collect` on that box
  prints). For each entry it runs `ssh <box-alias>` with no command,
  checks the JSON is `agent-deck.snapshot/v1` and that its `box` field is
  the expected name, and writes it to `<profile>/obs/fleet/<expected>.json`
  (via a temp file and rename); a snapshot naming any other box is dropped,
  never written. The pulled box controls everything in its snapshot, so
  the file name must come from the hub's list, not from the snapshot:
  otherwise a compromised box could overwrite another box's file and hide
  its signals. Write each file with mode 0600 in a directory only it
  can write (`stats --fleet` rejects files that group or others can read
  or write, or that another user owns).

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

[Install]
WantedBy=timers.target
```

```bash
systemctl --user daemon-reload
systemctl --user enable --now agent-deck-stats-collect.timer
systemctl --user list-timers agent-deck-stats-collect.timer
```

`Persistent=` applies only to `OnCalendar=` timers. To catch up on runs
missed while the machine was off, use `OnCalendar=*:0/10` with
`Persistent=true` instead of the two monotonic lines.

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
