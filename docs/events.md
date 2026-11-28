# Event bus (`internal/events`)

CORE-PLAN slice 4. Additive only: every existing producer keeps writing its
own on-disk format exactly as before (events/ directory, inbox jsonl,
per-parent outbox, state.db); the bus is a second, independent tap.

## Frame shape

`{cursor, event_id, ts, kind, session_id, data}`, one per NDJSON line,
canonical JSON (keys sorted lexicographically at every level, compact, no
trailing spaces).

| Field | Type | Meaning |
|---|---|---|
| `cursor` | uint64 | Durable, monotonic, per-profile. Never reused. 0 means "no frame". |
| `event_id` | string | Random request/ack correlation and deduplication ID. Not the ordering key. |
| `ts` | int64 | Unix milliseconds. |
| `kind` | string | Producer-defined, dotted (`session.status`, `tmux.output`, ...). |
| `session_id` | string | The instance/session this event is about, when applicable. |
| `data` | object | Producer-defined payload. Omitted when empty. |

## Producers (Phase A: additive tap only)

| File | Publishes | Kind |
|---|---|---|
| `internal/session/event_writer.go` | No live bus tap (the events/ file format is unchanged). | — |
| `internal/statedb` `WriteStatus` via `internal/session/status_bus.go` (only with `[macapp] status_events = true`) | every status row transition, from whichever process owns the status (TUI poller, notify daemon); one frame per edge, even when two owners write the same transition | `session.status` |
| same | entering `running` / leaving `running` | `session.turn` |
| `internal/session/transition_daemon.go` (only with `[macapp] transcript_events = true`) | a live session's native transcript grew | `session.transcript` |
| `agent-deck open` | Browser request | `macapp.open` |
| `agent-deck events publish --kind macapp.open.ack` | Built-in Browser acknowledgment | `macapp.open.ack` |
| `agent-deck open` (file under the session's roots, or a URL) | a page joined the session's page list for the phone: `{page_id, kind, title, name, path, url, opened_at}` (docs/macapp-open.md "On the phone") | `page.opened` |
| `agent-deck switch` (docs/switch.md) | show a session in the app: `{request_id, requested_at, host}` | `macapp.switch` |
| `agent-deck events publish --kind macapp.switch.ack` | the app's switch reply: `{request_id, focused, error?}` (no plugin opt-in) | `macapp.switch.ack` |
| `agent-deck events publish --kind macapp.browser.response\|macapp.app.focus` | the Mac app's browser reply and focus claim (no plugin opt-in) | same kind |
| `agent-deck ask secret\|choice\|text` (in process only; `events publish` refuses the kind) | a request for the owner's dialog (docs/ask.md) | `macapp.ask` |
| `agent-deck events publish --kind macapp.ask.seen`, or the TUI in process | a dialog shows an ask request, with its nonce (no plugin opt-in) | `macapp.ask.seen` |
| `agent-deck ask deliver\|cancel` and the asker on expiry or interrupt (host only; `events publish` refuses the kind) | an ask request ended: `{request_id, ask_event_id, status, answered_by, replaced}` | `macapp.ask.ack` |
| `agent-deck events publish --kind macapp.browser.request` (requires `[browser] enabled = true` for the profile, else exit 2 with code `BROWSER_DISABLED`, and `[macapp] plugins = true`; both opt-ins, not security boundaries) | a browser request | `macapp.browser.request` |
| `internal/session.CleanupRemovedSession`, run by every path that deletes a session row (`remove`, `session remove` incl. `--all-errored` and `cleanup`, `worktree finish`, `conductor teardown`, TUI delete and worktree finish, web delete and worktree finish), once per deleted row; and a profile migration (`session move`, `group move`, conductor migrate) on the source profile | a session left this profile's bus, best effort, so a following Mac app forgets its Browser state: `{reason:"removed"}` or `{reason:"moved"}` | `macapp.session.closed` |
| `internal/todos.Publish`: `agent-deck todo add\|done\|undo\|remove`, `POST /api/todos` and `/api/todos/{id}/done\|undo\|remove`, the TUI to-dos panel (docs/todos.md) | the owner's to-do list changed: `{action, id, open, by}` (never the text; re-read the list), on the bus of every profile on the host; `session_id` is the item's session id or empty | `todo.changed` |
| `agent-deck events publish` (other kinds require `[macapp] plugins = true`) | a client/plugin frame | `macapp.*` |
| `internal/session/transition_notifier.go` | `NotifyTransition` | `session.transition` |
| `internal/session/transition_daemon_turns.go` | a top-level conductor's own turn, dropped (`self_conductor`) before the notifier; one frame per turn or observed flip | `session.transition` |
| `internal/session/transition_notifier.go` | `NotifyFinished` | `session.finished` |
| `internal/tmux/pipemanager.go` | tmux `%output`, only while a follower demands it (see below) | `tmux.output` |
| `internal/watcher/engine.go` | `writerLoop` (new persisted event) | `watcher.event` |
| `internal/watcher/engine.go` | `healthLoop` (health snapshot) | `watcher.health` |
| `cmd/agent-deck/session_queue_cmd.go` | the queue worker answered `session queue release` or `cancel` | `queue.released`, `queue.cancelled` |
| `internal/voicestream` producer: `agent-deck voice relay` (next to the voice daemon), `agent-deck voice mirror-in` (on a stream host, fed by the relay over ssh) and `agent-deck web`; one per profile at a time (lock `voice-producer.lock` in the bus dir) | the voice state changed (phase, extras, mic target, flags), once at producer start, and `off` when the daemon died, stopped beating or turned off | `voice.state` |
| `voicestream.PublishResult` (the voice desk) | what the desk wants every screen to show (`show`, confirm card without its token) | `voice.result` |
| `internal/triggers/store.go` (from `session send`, `triggers scan\|mute\|unmute` and the daily rescan in `triggers list`) | a trigger fired, was muted or unmuted, or the unit scan stored a result (docs/triggers.md) | `session.trigger` |

Frame data for the session kinds (`session_id` is the agent-deck session id):

| Kind | `data` |
|---|---|
| `session.status` | `{from, to, tool, tmux_session, substate, changed_at, host}` (`changed_at` RFC 3339, the frame `ts` is the same instant in ms) |
| `session.turn` | `{phase: "started"}` or `{phase: "ended", to, duration_ms}` (duration measured by the publishing process; omitted when it did not see the start) |
| `session.transcript` | `{path, bytes_appended, size}` |
| `queue.released` | `{id, state, outcome, reason}` (`outcome` as `session queue release --json` reports it) |
| `queue.cancelled` | `{id, state: "cancelled"}` |
| `session.trigger` | a fire: `{trigger_id, source, kind, outcome, health}` (`session_id` is the receiving session, `""` for a dead target); a mute change: `{trigger_id, mute: "muted"\|"unmuted"}`; a scan: `{scan: "<units found>"}`. Clients refetch `triggers --json` on any of them. |
| `voice.state` | `{host, on, phase, extra, rawPhase, phaseSince, phaseSinceMs, muted, micReleased, hibernating, fallingBack, target: {id, title, host, profile} \| null, switching: {id, title, host, profile} \| null, source, from, origin, reason, updatedAt}`. `switching` is the session the mic is moving to during a spoken switch (a hint for "Switching to …" only; `target` stays the holder until the switch is done). `origin` is the machine the daemon runs on, in every frame including an `off`. `phase` is one of listening, hearing, thinking, speaking, resting, off (`voicestate.MapPhase`); `extra` is muted, call or meeting when the daemon's own word was folded into resting; `reason` is start, change, expired or stopped (both published as `off`). `session_id` is the target when it is a session of this host (`target.host == ""`) and of this bus's profile (the voice state is per machine and every profile's bus carries it: check `target.profile` before acting on `target`). Never carries heard or spoken text. |
| `voice.result` | `{host, intent, target, show: {kind, items: [{id, title, host, status}]}, confirm: {kind, prompt, expiresMs} \| null, then: {action, target} \| null, refused, from, at}`; `confirm.prompt` is built from the target only, and items carry no text (only `sessions`, `confirm` and `search` items keep a session's title and host; to-do items and any other kind carry id and status only; the desk's `line`, his dictated message for a tell or the spoken reply for a read, is dropped). `intent`, `refused` and item `status` are single words from a closed set (an unknown refusal reads `unsafe`), never free text. |
| `tmux.output` | none: `session_id` is the tmux session name; the frame has no `data` key (never `"data": null`) |

A producer that passes nil data publishes a frame without `data`; a stored
`data: null` from an older writer is also rendered without it.

`tmux.output` is an on-demand kind: it has no payload, so it is written only
while a live follower asks for it. `events follow` asks when its `--kind`
filter includes `tmux.output` (or it has no filter); a daemon `subscribe`
stream always asks. A follower holds a lease file `want/<kind>.<pid>.<id>`
under the bus dir, touched every 5 s and removed when it stops; a lease older
than 15 s (a follower that died) no longer counts and is swept by the next
follower; a live follower whose late lease was swept (after a sleep or a
stop) recreates it on its next refresh. The producer checks the lease dir at most once per second, so a new
follower starts receiving ticks within about a second. With no follower,
nothing is written (#2481).

The tmux producer calls `PublishDefault` into a bounded in-memory queue.
Transitions call `PublishProfile` with the event's owning profile, including
when one notify daemon walks several profiles. Watcher producers call
`Publish` on the Engine-owned bus for the TUI's effective profile. The writer
groups up to 256 frames under one cross-process file lock and syncs at most
once per second or at close. A normal shutdown drains accepted taps for up to
two seconds; a held disk lock cannot hold the TUI exit path indefinitely.
`CloseDefault` returns `ErrCloseTimeout` when that deadline expires and counts
accepted unwritten frames as drops where the bus handle is available.

### `host`

`session.status`, `voice.state` and `voice.result` carry `data.host`. `""`
means the frame is about the host whose bus is being followed; a name is a
remote as that host's config names it (`[remotes.<name>]`). Session ids are
unique only per host, so a client keys a session by (host, id), never by
title.

### Voice state across hosts

`agent-deck voice relay --to <remote>,... --self <name>` runs on the
machine of the voice daemon. It publishes `voice.state` there and keeps one
ssh link per stream host to `agent-deck voice mirror-in`, which writes that
host's `mirror.json` (schema `claude-code-voice.mirror/v1`, `"relative":
true`: `target.remote` is named from that host, `""` = itself) and publishes
the same frame on its bus. Only the newest state is sent (no queue), every
change plus a refresh every 5 s. The TUI badge reads `mirror.json`, so it
lights up on every stream host. A dead daemon reaches every host as `off`
within one poll (50 ms) plus the link. A relay that stops sends `off` down
every link before it exits; one that is killed, sleeps or loses its link
leaves the mirror to expire 11 s after its last write (it refreshes a live
state every 2 s and pings while off), and the receiver (or `agent-deck web`)
then publishes `off`. The link uses 2 s keepalives and reconnects within a
second. An idle relay (no daemon) never overwrites another daemon's live
mirror. A relay forwards only its own `current.json`, never a mirror. Both flags are
required: `--to` because session titles and ids go there, `--self` because
a target on the daemon's machine is shown under that name on each stream
host (its `[remotes.<name>]`). A producer that stops while the voice is on
publishes `off` with reason `stopped`; another process holding the lock
next republishes the live state at once (`reason: start`). `agent-deck web`
also runs a producer, in read-only mode too (it publishes state, it changes
nothing).

### Web door: `GET /events/state`

Server-sent events on `agent-deck web`, owner auth as `/events/menu`
(`?token=` accepted), served in read-only mode too. Query `kind=` (prefix
list of `session.*` and `voice.*` kinds; default `session.status,session.link,voice.`) and
`after=<cursor>` or the `Last-Event-ID` header. First event `hello`
`{cursor, host, voice}` (the newest cursor and the voice state now); then one
event per matching frame: `id: <cursor>`, `event: <kind>`, `data: <the
canonical frame>`. Reconnecting with the last id resumes with nothing missed
and nothing repeated; `hello.voice` is the state now, the replayed frames
after it are older. A cursor older than the retained log, or newer than
the log ever reached, gets `event: reset` `{reason: "cursor-too-old" |
"cursor-ahead", cursor, voice}` and the stream continues from the newest
frame. `: keepalive` every 15 s.

`agent-deck web --stream-remotes <remote>[,<remote>]` also puts those
remotes' own `session.status` frames on this host's bus, followed over ssh
(`remote <name> events follow --read-only --kind session.status`, an
observer that starts nothing on the remote, resumed by cursor after a drop), with `data.host` = the remote's name and `data.remote_cursor`
= its cursor there. So one `/events/state` stream carries local and remote
status in one cursor order. It starts at the remote's own newest cursor
(`events stats`, no clock comparison) and resumes from the last one after a
drop, retrying within a second (a follow that fails before it delivers a
bus frame (an older remote's "unsupported" line does not count) or stays up for 3 s backs off, doubling to a second, so a broken
remote bus does not flap the link). Each connect publishes `session.link`
`{host, up: true, sessions: [{id, status, title}]}` with the remote's
current statuses (a resync: a change made while this server or the link
was down is not lost). A remote session removed (or moved out of the
remote's profile) while the link is up publishes the host's `session.link`
again, without it (the follow also takes the remote's
`macapp.session.closed`); a client replaces that host's rows on every
`session.link`. Each drop publishes `session.link {host, up:
false}` (until the next up, that host's status may be stale). The follow
uses 2 s keepalives (3 missed = gone), so a dead link is said within about
10 s. The SSE `hello` carries `remotes`, the newest link per remote with
every status forwarded since applied, so a client connecting late gets the
current statuses. A resume
cursor the remote no longer has starts over from its newest cursor with a
resync. A remote's history before the server started is not replayed; frames that already carry a host are not forwarded again (two
hosts that stream each other never loop); a remote's `voice.state` is not
forwarded (each host has its own, from the relay). Only the status fields
cross (`from, to, tool, tmux_session, substate, changed_at`, plus `host` and
`remote_cursor`); anything else in a remote's frame is dropped. The
`session_id` stays the remote's own id: ids are unique only per host, so a
client keys a forwarded frame by (`data.host`, id), and `events follow
--session <id>` here can match a remote's session with the same id (check
`data.host` before acting). A remote named in `--stream-remotes` that cannot
be set up (its config is gone) is published as `session.link {host, up:
false}` and logged.

## On-disk layout

`<data-dir>/bus/<profile>/`, with the data root resolved through
`internal/agentpaths` and the selected profile appended as a validated local
name. Typically:

- `~/.local/share/agent-deck/bus/default/` (XDG), or
- `~/.agent-deck/bus/default/` (legacy root, if already in use).

| File | Meaning |
|---|---|
| `active.ndjson` | The segment currently being appended to. |
| `seg-<start>-<end>.ndjson` | A sealed, immutable segment (cursor range in the name). |
| `writer.lock` | Cross-process advisory lock for cursor assignment and rotation. |
| `cursor.state` | Last sealed cursor, retained even when all sealed segments are compacted. |
| `drops.count` | Cumulative drops from all producers for this profile. |

The log is private to its user: the directory (and `want/`) is mode 0700 and
every file 0600. A log an older core wrote with 0755/0644 is tightened when
it is next opened.

Rotation: the active segment seals (renamed to `seg-*`) on the next sync pass
after it passes 8 MiB or 50,000 frames, and a fresh `active.ndjson` starts.
This keeps file data durable before the sealed cursor range is published. Compaction:
after each rotation, the oldest sealed segments beyond the last 32 are
removed. A `Subscribe(after)` older than every retained segment returns
`events.ErrCursorTooOld` instead of silently skipping frames.

## Durability / degrade behavior

| Condition | Behavior |
|---|---|
| Bus dir unwritable, or `AGENTDECK_EVENTS_BUS=0` | Producer taps and `Subscribe` become no-ops; one `slog.Warn` per process; nothing else in agent-deck depends on the bus. |
| Either queue full (slow disk / producer burst) | Frame dropped; the owning process persists its count asynchronously, and `events stats --json` reads the profile total. |
| Append or sync fails after open | One warning, bus disabled, and the failed append does not advance the cursor. Existing producer writes continue. |
| Process crash before the queued frame is synced | That frame can be lost. A normal CLI or Engine shutdown drains accepted frames; shutdown under a held disk lock stops after two seconds. |
| `events follow` killed and resumed with `--after <cursor>` | Zero lost, zero duplicated — this is the durability proof, asserted in `internal/events/bus_test.go`'s `TestResumeAfterKillLosesNothingAndDuplicatesNothing` and `TestResumeSurvivesProcessRestart`. |

## Go API (small, documented — slice 5's daemon streams this bus)

```go
Open(dir string) (*Bus, error)
OpenAt(dir string, opts Options) (*Bus, error)     // Options{RetainSegments, RetentionDays, MaxSegmentBytes, ReadOnly}
(*Bus) Commit(kind, sessionID string, data any) (Frame, error) // synchronous: fsynced under writer.lock before it returns
(*Bus) ReadOnly() bool
Default() *Bus                                   // process-wide, lazily opened
PublishDefault(kind, sessionID string, data any)  // bounded, no disk on producer path
PublishProfile(profile, kind, sessionID string, data any) // per-profile transition tap
OpenProfile(profile string) *Bus                  // component owned
(*Bus) Publish(kind, sessionID string, data any)  // never blocks
(*Bus) PublishWithID(kind, sessionID string, data any) string // accepted frame ID; Flush confirms durability
(*Bus) Subscribe(ctx, after Cursor) (*Subscription, error)
(*Bus) Cursor() Cursor
(*Bus) Stats() Stats
(*Bus) Flush(timeout time.Duration) bool
(*Bus) Close() error
CloseDefault() error                              // CLI/TUI shutdown
```

`OpenAt` is `Open` with knobs a second log needs. The status bus itself is
unchanged: its recovery still truncates from the first malformed line, its
checkpoint and drops files are still rename-only, its followers tail the
active file without the lock, and `Publish` keeps its contract.
`Options.KeepCorrupt` (recovery leaves a malformed line in place and
readers skip it; a malformed line after the last parseable frame, or a
file of only malformed lines after a rotation, spends its cursor number on
top of the sealed history; a `Commit` rolled back after a failed write or
fsync records its cursor in `spent.cursor` so the number is never reused;
followers read the active file's new bytes under the writer lock, so they
see a frame only after its `Commit` finished; `(*Bus).Ends` reports the
cursor and the newest parseable frame so a reader stops there instead of
waiting for a spent cursor), `Options.Private` (0600 files, 0700 directory, fsynced
checkpoints and directory writes) and `Options.MaxBytes` (`ErrQuota`) are
taken only by the comms ledger. `Commit` is the
synchronous primitive for a record whose loss a consumer could not detect
(the comms ledger, docs/comms.md): it appends and fsyncs under the
cross-process lock and returns the cursor it was assigned; `Publish` keeps
its never-blocks, may-drop contract. `Options.RetentionDays` removes a
sealed segment once its mtime is older than the window, independently of
the segment-count bound. `Options.ReadOnly` opens a follower: no writer
goroutine, no tail repair, `Commit` returns `ErrReadOnly`, `Publish` counts
a drop; the directory must already exist (`ErrNoBus` otherwise).

## CLI

| Command | Output |
|---|---|
| `agent-deck events follow --json [--after <cursor>] [--kind <prefix,...>] [--session <id>] [--bus events\|comms] [--read-only] [--profile <name>]` | NDJSON frames, oldest first, streams live until killed. `--jsonl` and `--since` are aliases of `--json` and `--after`; `agent-deck remote <name> events follow --jsonl --since <cursor>` forwards the same stream from a registered remote (docs/remote-recall.md); that forwarded stream ends with exit 0 as soon as the controller's stdin closes, so stdin from `/dev/null` ends it within seconds with no output, while the local command ignores stdin. `--kind session` matches `session.*`; `--kind macapp.` matches the namespace; filters never change cursors. `--bus comms` follows the comms ledger (read-only; docs/comms.md). `--read-only` observes the events bus of the resolved profile without restarting queued send workers, without a writer handle and without a demand lease, so `tmux.output` frames appear only while another follower asks for them; it exits with an error when no writer has created the bus yet. `--profile` reads another existing profile's log (a missing profile, or a path such as `a/b`, is refused); a forwarded remote command runs with the `-p` fixed by the remote config, so this is how a client reaches another profile on that host. |
| `agent-deck events stats --json [--bus events\|comms] [--read-only]` | `{enabled, dir, cursor, published, written, synced, dropped, queue_len, queue_cap, kinds: {kind: retained count}}`. `--read-only` counts the existing log without opening a writer. |
| `agent-deck events publish --kind macapp.<name> [--session <id>] [--data <json> \| --data-file <path\|->] [--profile <name>] [--json]` | Publishes one frame and waits (≤ 2 s) until it is committed; prints `{ok, kind, session_id, cursor, profile}`. `--kind` must be lowercase: a kind with any uppercase letter (`macapp.myPlugin`, `macapp.Browser.Request`) is refused with exit 2 before the namespace and opt-in checks, so a mixed-case spelling never passes as another kind. Only the `macapp.*` namespace, with `[macapp] plugins = true` required except for the Mac app's own frames `macapp.open`, `macapp.open.ack`, `macapp.switch`, `macapp.switch.ack`, `macapp.browser.response`, `macapp.app.focus` and `macapp.ask.seen` (exit 2 otherwise; `macapp.ask` and `macapp.ask.ack` are always refused: only `agent-deck ask` publishes them; `macapp.browser.request` also needs `[browser] enabled = true`, see docs/macapp-browser.md). `--data-file` payloads are capped at 2 MiB. `--session` defaults to `$AGENTDECK_INSTANCE_ID`; `--profile` publishes on another existing profile's log (a profile name, never a path). See "Remote reply publish" below for `agent-deck remote <name> events publish`. |

### Remote reply publish

`agent-deck remote <name> events publish --kind <reply kind> [--session <id>] --data-file - [--profile <name>] [--json]`
sends the Mac app's reply to a session on a remote host. Checks:

- On the controller, before SSH: only `macapp.open.ack`, `macapp.switch.ack`, `macapp.browser.response`,
  `macapp.app.focus` and `macapp.ask.seen`; the payload on stdin (`--data-file -`), read whole and
  capped at 2 MiB; a closed option set whose values never start with `-` (so no
  help flag can hide in a value and skip the cap). Inline `--data`, file paths
  and every other kind are refused with exit 2.
- Negotiation: the command goes through the same one-round-trip capability
  probe as `remote <name> events follow`, with `--from-remote` added. A host
  whose core predates this answers `unsupported remote command "events publish"`
  (JSON with `--json`) instead of its own flag or gate error, and never runs it.
- On the remote host (`events publish --from-remote`): the same kind and stdin
  rules, and the frame may only reference a session of that host: `--session`
  must name a session in the profile it is published on (exit 2 otherwise).
  Only `macapp.app.focus`, which is about the app, may omit `--session`.
  These box checks are defence in depth on top of the controller's: the
  controller sets `--from-remote`, so they do not authenticate it.

### Mac app checks

The app is the other half of the contract. It must:

- act only on frames read from the host and profile it follows, and treat a
  frame's `session_id` as a session of that host: one the host's own session
  list reported (sessions on other hosts are never addressed through it);
- act on `macapp.browser.request` and `macapp.open` only for those sessions,
  deduplicate by `event_id` (the key; `macapp.open` may also carry
  `request_id`, which is optional, since older CLIs do not send it, and only
  a hint), and answer on the same host and profile;
- publish its replies only with the reply kinds above, and forget a
  session's Browser state on `macapp.session.closed`.

`cursor` and `dropped` reflect the profile across processes. `published`,
`written`, `synced` and queue occupancy describe the process running the
command.

Registered as a plain CLI command on this independent slice-4 branch.
The slice-1 registry bundle and this branch now share `origin/main` at
`3b41e36d`, and both bundles verify. Slice 1 remains a separate branch; its
registry is absent from this branch. Integration belongs to the later branch
that combines the two slices.

### App-side checks (Mac app)

These checks live in the Mac app, not in the CLI, and land in it in steps:
each one applies from the Mac app build that includes it, and older builds do
not have it. Details are in docs/macapp-open.md, "App-side checks (Mac app)".

- Per-session consent for `macapp.browser.request`, keyed by host and
  session: allow once, allow for this session, or deny. No answer is a deny.
  Grants are listed and revocable in Settings and dropped with the session.
- Pages from Boxes is off by default. An upgrade that had it on reads it as
  off until the owner confirms once.
- Box and local sessions both go through the address policy and the
  filtering proxy, with the same allowlist. Loopback, private (`10.0.0.0/8`,
  `172.16.0.0/12`, `192.168.0.0/16`, `fc00::/7`), link-local
  (`169.254.0.0/16`, `fe80::/10`), this Mac's own addresses and networks,
  numeric IPv4 and IPv4-mapped IPv6 forms are refused. Loopback, link-local
  and this Mac's own addresses stay refused whatever the allowlist says.
  On the Chrome panel engine only the first address of an open is checked
  for now.
- One scratch profile per session (host and session), removed with the
  session; "Use My Logins" is a per-session choice in the app.
- The app reads `browser_profile`, and the old `profile` for one release
  (`browser_profile` wins). A remote host naming either is refused.
- The CLI opt-ins (`[browser] enabled`, `[macapp] plugins`) are not a
  security boundary.

Browser requests, acknowledgments, local launch fallback, and remote tar export are documented in [macapp-open.md](macapp-open.md).

## Claude statusline metadata

`usage ingest claude` and the installed `usage statusline-wrap` publish
`usage.statusline` without the Mac app plugins gate. The frame's `session_id`
is the owning agent-deck session ID when the native Claude ID resolves uniquely,
or an empty string when it cannot be resolved. The data object contains only
`claude_session_id`, `captured_at` (UTC RFC3339 with milliseconds), `model`
(`id`, `display_name`), `cwd`, `context_window` (`used_percentage`,
`context_window_size`, `total_input_tokens`, `total_output_tokens`) and
`rate_limits` (`five_hour`, `seven_day`, each with `used_percentage` and epoch
seconds `resets_at`). Unreported objects and numeric fields are null. Two
string fields appear only when known: `account`, the configured Claude account
slot whose config dir the status line ran under (`$CLAUDE_CONFIG_DIR`, else
`~/.claude`), and `permission_mode`, the payload's `permission_mode` or else the
newest `permissionMode` in the last 256 KiB of the transcript. Prompt text,
transcript paths, cost data and additional payload keys are not retained.

Use `usage statusline --session <id|title> --json` to read the current native
conversation's last record. Missing or ambiguous records return
`{"error":"no statusline record"}` with exit 1. Records are replaced per native
ID; a known session retains only its latest native conversation. Registry
removal prunes linked records. At most 128 unlinked records remain per
profile. An unlinked record is kept in the feed profile when that profile
already has a store, otherwise in the configured default profile when it has
one; if neither exists, only the quota cache is written and no event is
published, so a statusline update never creates a profile. The event log keeps
its existing bounded retention.

`events follow --json --kind usage.statusline` streams these records from the
host that ran the ingest. Account-named hook feeds keep their original quota
cache while statusline events go to the owning session's profile bus. The
wrapper is not installed when `[claude] statusline_feed = false`.
