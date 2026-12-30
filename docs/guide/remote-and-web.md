# Remote machines and the web UI

[Back to the README](../../README.md) . [Guide index](README.md)

## Remote Instances

Manage agent-deck instances running on remote SSH servers from your local terminal. Remote sessions report coarse live status and use the same nested group layout as local sessions; remote groups can be collapsed, and `K`/`J` reorder sessions within a remote group. Session identity includes its location, so the same title can safely exist locally and on different remote host/path pairs.

Fresh, unselected remote sessions use bold titles for running and waiting sessions and underlined titles for errors, matching local rows.

```bash
# Register a remote
agent-deck remote add dev user@dev-box

# agent-deck is installed automatically if missing on the remote
agent-deck remote add prod user@prod-server --agent-deck-path /usr/local/bin/agent-deck

# List configured remotes
agent-deck remote list

# Browse sessions across active remotes (or one specific remote)
agent-deck remote sessions
agent-deck remote sessions dev

# Attach to a remote session
agent-deck remote attach dev my-session

# Pull finished/stalled reports from a remote into this machine's inbox
agent-deck remote drain dev

# Keep remote binaries up to date
agent-deck remote update --all    # every active remote older than this controller
agent-deck remote update dev      # specific remote
agent-deck remote list            # includes each remote's version, ↑ when behind
```

Before shutting down a dev box, run `agent-deck remote pause dev`. This keeps its settings and skips new status polls, update nudges, automatic deployments and scheduled talkback. `agent-deck remote list` shows `paused` and `--json` includes `"paused": true`. Neither `--retry` nor `--check` clears the pause. Run `agent-deck remote resume dev` when the box is back. Both commands work offline.

A pause applies to this controller. One-off requests already in progress can finish. The web server checks the pause setting once a second during an active status stream. It disconnects that mirror on pause and resyncs it on resume. You can still contact the host explicitly with a command such as `agent-deck remote sessions dev`. The fleet-wide forms of `remote sessions` and `remote update` skip it.

By default the controller pushes its version to older remotes on its own: after `agent-deck update`, and in the background on startup (`[updates] auto_update_remotes = false` in `config.toml` opts out). The TUI shows `v1.15.0 ↑` on a remote header that is behind; `u` on that header updates it after a confirmation. A remote whose binary lives in a directory its user cannot write (a root-owned `/usr/local/bin`) is updated through passwordless `sudo -n` when the remote grants it; otherwise the update reports `install path <path> is not writable by <user>` and the fix: move the binary to `~/.local/bin` behind a symlink at the old path, or run the update with sudo. That symlink layout is supported by the deploy itself: the install path is resolved through symlinks on the remote first, the file behind the link is what gets replaced (owner and mode kept, sudo only if *that* directory is unwritable), a symlink is never overwritten by a regular file, and afterwards `command -v agent-deck` must resolve to the deployed file. If the remote's `$PATH` binary and `agent_deck_path` are different files, both are updated and the report says so.

Unattended installs (the daily timer, and any long-running agent-deck's `check_interval` poll — default 90s) work the other way around: the controller *nudges* each active remote to check for the release right now instead of pushing bytes to it, so remotes pull and verify themselves, same as `agent-deck update` on that host would (`[updates] sweep_remotes = true` restores the old push behavior). A remote too old to understand the nudge gets a blocking fallback update instead, so it still ends up current either way.

A conductor that launches workers on another host does not get their completions for free: transition notifications are parent-linked, and a `parent_session_id` cannot point across machines. Run `agent-deck remote drain <name> --into <conductor-session-id>` to pull the remote's records over SSH into that conductor's local inbox. The remote records are not consumed, and repeated drains are deduplicated locally. A new inbox record wakes the heartbeat; the heartbeat does not pull remote records automatically.

Remote polling runs in the background. A failed poll shows its reason (`auth failed`, `timeout`, `host down`, or `poll failed`) beside the remote. An authentication failure pauses automatic polling of that remote for 2 minutes, across restarts; after that the next poll tries once more, so a transient failure (for example an ssh-agent that had not loaded its key yet) heals on its own, while a broken credential is tried only once per 2 minutes. Latency and preview probes stay paused until a poll succeeds. To resume at once, authenticate and run `agent-deck remote list --retry`. This clears cached poll state for all configured remotes without opening SSH; add `--check` for an explicit version check. The next TUI refresh resumes polling.

`remote list --json` includes `last_poll_ms`, `last_poll_status`, and `last_poll_error`. An unobserved remote has `null` latency, status `unknown`, and an empty error. Other statuses are `ok`, `auth_failed`, `timeout`, `host_down`, and `error`. These fields describe the last session-list poll, independently of the version cache. To inspect or reset the remotes configured on another host, use `agent-deck remote exec <host> remote list --json` or append `--retry`.

Remote configuration is stored under `[remotes]` in `$XDG_CONFIG_HOME/agent-deck/config.toml` (default `~/.config/agent-deck/config.toml`). `remote list`, `remote sessions` and `remote drain` support `--json` output for scripting. See the [Remote Commands reference](../../skills/agent-deck/references/cli-reference.md#remote-commands) for flags, security behavior, and examples.

### Send a message

On a remote session row, `o` and `Q` open the same main-menu message composer as on a local row and deliver through the shared remote chat SSH transport (`o` uses `session send --no-wait --json`; `Q` uses `session send --queue --json --idempotency-key=...`, returning at once while keeping the queued message on the remote host). Both probe the remote's `session send --help` for required flags, pass `--message-sha256` with the message on stdin, enforce a 1 MiB local size cap and a two-minute local timeout, and share the remote chat status handling (`sent`, `pending`, `refused`, `unknown`). On timeout the footer names the remote and states that the message may or may not have arrived; it never sends twice on its own. The configured remote profile selects the remote's registry, and no local config or account data crosses the connection. Offline, stopped, and queued remote rows refuse the composer locally, matching attach.

`x` sends session content to another session from either a local or remote row. The picker lists active, unarchived local sessions and active, unarchived sessions on online configured remotes, with the remote host after remote rows, windows the list around the cursor (including at the 12-row minimum height), and re-windows on terminal resize. Cross-host forwarding keeps untrusted output strictly as an unsent draft until you send it: only destinations with a verified draft-capable agent composer are eligible (plain shells and unknown custom tools are excluded and refused at delivery), control and bracketed-paste-end sequences are stripped with no trailing newline, local targets paste through the input gate's framed paste transport under the send lock, and remote targets require `session send --draft --require-input-prompt --require-draft-composer --message-sha256` (older remotes without those flags are refused with an update hint). Remote source reads cap captured bytes and reject a response naming a different `session_id`.

### Chat mode

`alt+c` on a remote session row opens Chat: the session's conversation and a composer, without attaching a terminal (`Enter` still opens Terminal). History is cached on this machine under the profile, so it is there offline; typing makes no remote call, and a message is written to a local outbox first. The TUI then delivers it with `session send --queue` under an idempotency key, so a lost reply or a restart never queues it twice, and a message whose fate is unknown is shown as `uncertain` instead of being sent again. Unsent messages wait while the TUI shows that session in Terminal. Chat syncs only while the TUI runs. The owner host needs an agent-deck that knows `session send --idempotency-key`; an older one is reported, and messages wait until `agent-deck remote update <name>`. `agent-deck remote clear-chat-cache <name> [session]` drops the cache, and `[remote] chat_cache_rows` / `chat_retain_days` size it. Keys and states: [Chat mode](../../skills/agent-deck/references/tui-reference.md#chat-mode-for-remote-sessions).

Pressing `n` on a remote group or session opens the full new-session dialog in **remote mode**: path suggestions come from the remote host, the remote session's group is pre-filled, and the create routes over SSH with your chosen tool — sessions are never accidentally created on localhost.

### Moving a session between local and a remote

`Shift+M` opens the move menu. On a local session it offers the local groups and `Move to remote: <name>` for every attached remote; on a remote session it offers that remote's groups and `Move to this machine (local)`. Selecting a cross-host destination probes the source first: when it is mid-turn or running a foreground command in its shell, a confirmation asks whether to cancel that turn or command before moving. Declining leaves both hosts unchanged. The menu resolves the session that opened it even if the list cursor moves while the menu is open.

The destination is preflighted before the source is stopped: it must be reachable, support the transfer commands, already have the project directory, not already hold that session id, and accept the conversation files within its size and count limits. A cross-host move then stops the source, transfers the session metadata and chat over SSH, and removes the source row only after the destination confirms the import. The moved session is **not started automatically**.

- **OpenCode 2** uses the configured OpenCode launcher on each host to export the selected chat and import it into the destination's OpenCode database. Both hosts need OpenCode 2, and the destination must list the project or a parent directory in `[security] trusted_folders`. The transfer runs OpenCode from a private, empty working directory with project config disabled. The move keeps the chat's session ID and uses the destination's permissions. Separate parent and child chats do not move with it. If the destination already has different history under that ID, the move fails and retains the source session. The legacy OpenCode JSON file transfer is still available for older installations that use it.
- **Claude Code, Codex, Gemini CLI, Pi, and Oh My Pi** transfer their session files. Gemini supports both JSON and JSONL and uses the destination's registered project directory when available. Oh My Pi keeps its most recent chat for `--continue`; moves of chats with external image data are refused to avoid losing that data.
- **Shell** sessions move without a transcript. Agent sessions require supported, discoverable history. If Agent Deck cannot verify the conversation at the destination, it keeps the source.

The destination rebuilds the command from its own tool allow-list and local config, drops conductor/parent/channel/plugin/routing fields, and installs conversation files in locally resolved tool directories without overwriting existing files. New files use mode `0600` (owner read/write); source permissions are not preserved. Agent Deck checks the imported snapshot fingerprint and file count before removing the source.

The project path must already exist as a directory on the destination host, outside Agent Deck and harness data directories. Both hosts need an agent-deck that supports the move; update an older remote with `agent-deck remote update <name>`.

If export fails or the destination confirms the import failed, Agent Deck tries to restart a previously running source. This cannot resume a cancelled turn or shell command.

If Agent Deck cannot verify the import in either direction, **the source stays stopped**. Retry the same move with `--transfer-id <id>` before starting either copy. The TUI keeps the ID visible until you dismiss the notice. CLI `--json` returns `TRANSFER_UNRESOLVED` and `transfer_id`. A restart changes the source generation and prevents reconciliation.

Before deletion Agent Deck rereads the source. If the transcript or exported metadata changed, the source restarted, or tmux cannot confirm its state, Agent Deck keeps the source and reports a warning.

The same operations are available from the CLI:

```bash
agent-deck session move my-session --to-remote lab
agent-deck session move my-session --from-remote lab
agent-deck session move my-session --from-remote lab --force  # also confirms cancelling a busy turn/shell command
agent-deck session move my-session --to-remote lab --transfer-id transfer-...  # reconcile an unknown outcome
```

## Web Mode

Open the left menu + browser terminal UI:

```bash
agent-deck web
# Web server: http://127.0.0.1:8420/?token=<64 hex characters>
# Web owner token: kept in ~/.local/share/agent-deck/web-default-token (reused on restart; delete the file to make a new one)
```

The web server requires an owner token by default. With no `--token` or
`--token-file` on a loopback `--listen` (the default), it generates a random
one (32 bytes from `crypto/rand`, 64 hex characters), keeps it in
`web-default-token` in the agent-deck data directory (`~/.local/share/agent-deck`, or
`~/.agent-deck` on the legacy layout), and prints the `/?token=` link to open
on stdout. The link names the address the server really bound, not the host
you typed: `--listen localhost:9000` binds only `127.0.0.1:9000`, so the link
says `http://127.0.0.1:9000/?token=...` (a `localhost` link could reach
another process on `[::1]:9000` first). The TUI also shows that link on its own footer row until you press
Esc; on a terminal too narrow for the whole link it shows the token file path
instead (never a cut token), and the full link is on the screen the TUI
covers, so quit to see what `agent-deck web` printed. The token is printed
nowhere else: agent-deck's own logs (the TUI debug log and its crash-dump
buffer) show `<redacted>` instead. Standard output is not one of those logs:
if a service manager (systemd, launchd) or a script saves what
`agent-deck web` prints, that saved output holds the link with the token,
so keep it private. With `--push`, notification
links carry the token, encrypted to the subscribed browser.
Open the link once: the browser keeps a 30-day cookie (below).
The file is created with mode 0600 (its directory 0700) and reused on every
start, so signed-in browsers stay signed in and the printed link keeps
working. A missing file, or
one that does not hold a token in the generated format (64 lower-case hex
characters; a hand-written token belongs in `--token-file`), is replaced by
a new token; agent-deck
processes that start at the same time agree on one token. A token file
that is a symlink, not a regular file, group- or world-accessible, or owned by
another user is refused and the server does not start: remove it (a new token
is written), or `chmod 600` it if it is your own file and only its mode is
too open. Delete the file to rotate the token; every
browser then has to open the new link. One file serves every profile and
port, because the auth cookie belongs to the host, not the port.

Scripts that call the web API now need the token, as an
`Authorization: Bearer` header. With a token set, a request that changes
something (POST, PUT, PATCH, DELETE) must also send an `Origin` or `Referer`
header that matches the server, or it gets 403. Assistant tokens minted on
the `/connect` page while the server ran without an owner token are refused
once it has one; mint them again.

To keep the old no-token behaviour on a loopback bind, pass `--no-auth`. It
is unsafe: any local user or process on the machine can read your sessions,
type into them and start new ones. Every start with `--no-auth` prints a
multi-line `WARNING` on stderr and a warning on its own TUI footer row
(until Esc). `--no-auth`
together with `--token` or `--token-file` is an error, and so is `--no-auth`
with a non-loopback `--listen`, with or without `--insecure-bind`.
`--insecure-bind` is unchanged: it only allows a non-loopback bind without a
token, and on a loopback bind it does not turn the generated token off.

Read-only browser mode (output only):

```bash
agent-deck web --read-only
```

Change the listen address (default: `127.0.0.1:8420`):

```bash
agent-deck web --listen 127.0.0.1:9000
```

Protect API + WebSocket access with a bearer token:

```bash
agent-deck web --token my-secret
# then open: http://127.0.0.1:8420/?token=my-secret
```

A valid tokened visit stores an HttpOnly, SameSite=Strict cookie (Secure when
reached over HTTPS, including through a proxy that sends
`X-Forwarded-Proto: https` such as Tailscale Serve) that authenticates the API, the event streams and
the terminal WebSocket, so refreshes and an app installed to the home screen
keep working. The cookie lasts 30 days and each app launch renews it; changing
the token signs every device out. A token containing `"`, `,`, `;`, a
backslash or non-ASCII characters gets no cookie, so use a hex token like the
one below. The server accepts requests addressed to
localhost, loopback IPs, its listen address, and its machine name when bound
to a network interface. A wildcard bind also accepts the machine's current
interface IPs. For a reverse proxy or Tailscale Serve hostname, add
the exact name with `--allowed-host machine.tailnet.ts.net` (repeatable) or
`[web] allowed_hosts`. An entry with a port permits only that port.

For headless deployments, read the token from a file instead so it never
appears in the process arguments, where any local user can read it from
`/proc`. The file must be a regular file that is not group- or world-readable,
and must hold the token on a single line:

```bash
install -m 600 /dev/null ~/.config/agent-deck/web-token
printf '%s' "$(openssl rand -hex 32)" > ~/.config/agent-deck/web-token
agent-deck web --no-tui --listen 0.0.0.0:8420 --token-file ~/.config/agent-deck/web-token
```

Failed sign-ins lock the device that makes them. After 20 failures within
a minute (a request counts one failure per distinct wrong token it carries,
at most 4), every request from that device that carries a token, the right
one included, is answered `429` with `Retry-After`. The first lock lasts a
minute; a device that locks again right after is locked twice as long each
time, up to 15 minutes, and starts at a minute again after 15 quiet
minutes. Refusing the right token too is what makes the lock slow guessing
down. Other devices are not affected, so a phone or script left with an old
token locks only itself and recovers on its own when its lock runs out
(1 to 15 minutes). A device that keeps guessing gets about 80 failed
guesses an hour. A request with more than 2 token cookies, or with several
`Authorization` headers, is refused as a failure without checking any of
them, and a request that mixes a right token with a wrong one counts as
failed.

A device is its IP address (IPv6 grouped by /64). Behind a local reverse
proxy (Tailscale Serve or Funnel, Caddy, nginx) every request comes from
127.0.0.1, so for a loopback peer the device is the last `X-Forwarded-For`
entry, the address that proxy appended. Configure your proxy to append the
client address (Tailscale Serve, Caddy and nginx's
`$proxy_add_x_forwarded_for` do). `X-Forwarded-For` from any other peer is
ignored. A local forwarder that passes the client's own `X-Forwarded-For`
through (`ssh -L`, socat) would let its clients choose their device, and
behind Funnel an IPv6 /48 holds 65,536 devices, so all failed attempts over
loopback, from any loopback address, also share a budget of 100 a minute,
locked and backed off like a device (1 to 15 minutes). While it is locked,
every device that comes through a proxy and has not signed in recently gets
`429`, the right token included, so the lock really stops guessing.

What still works during such a lock:
- This machine. Requests without `X-Forwarded-For` from any loopback
  address are one device, held only to its own lock, so you can always sign
  in on the machine that runs agent-deck.
- Devices that signed in with the right token in the last 30 days. The
  server remembers up to 1024 of them in `web-signed-in.json` in the profile
  directory (mode 0600, addresses and times, no tokens), so a restart or an
  update does not forget your phone. A remembered device that sends a wrong
  token is forgotten, and from then on it is treated like a new one.

What waits: a device the server has not seen sign in, such as a new phone
or a new network address, gets `429` until the lock ends. The lock lasts as
long as someone keeps guessing, so during an attack that can be hours. The
server says so while it happens: a `owner_token_guessing` warning in its
log, a line in the TUI footer, and a notice on the `/connect` page.

If that happens:
1. Keep using this machine or a remembered device; they still work.
2. Switch to a strong token (`openssl rand -hex 32` into the token file)
   and restart `agent-deck web`. No one can guess it, so the attack gets
   nowhere. The old token stops working on every device, so sign each one
   in again with the new sign-in link, once the attack has stopped for the
   ones the server does not remember.
3. To end the attack at once, take the server off the internet
   (`tailscale funnel off`, or stop the proxy) until the token is strong.

A forwarder that sends no `X-Forwarded-For` (`ssh -L`, socat) counts as
this machine too; its clients share that one device's lock.

The server remembers up to 4096 devices. If that many are locked or busy at
once (a flood from many addresses), devices it has no room for share one
overflow budget of 20 failures a minute; past it they are all locked, the
right token included, until the overflow lock ends or the server has room
for them again (expired entries are dropped first). Devices it remembers,
and devices that signed in recently, are not affected.

A stale token cookie (the token was rotated) is cleared on the `401` it
gets. While its device is locked the browser keeps it, and it is cleared on
the first request after the lock ends, or replaced when the sign-in link is
opened. A browser that holds more than 2 token cookies (another site on the
same host can plant extra ones) is refused on every request; clear the
site's cookies in the browser and open the sign-in link again.

The lock does not replace a long random token: a long random token is what
protects a server reachable from other machines, because anyone who can
reach it can try tokens. Behind Tailscale Funnel, which puts the server on
the public internet, always use one (`openssl rand -hex 32` with
`--token-file`, as above). A non-loopback bind requires one (at least 32
characters, at least 8 of them different). A loopback bind accepts a short
token, but Tailscale Serve, Funnel and other proxies make it reachable from
other machines: with such a token the server warns at startup, in the TUI
and, once a request comes through a proxy (a loopback peer that sends
`X-Forwarded-For`), in its log and on the `/connect` page. The owner token
is never accepted on the assistant routes (`/mcp`, `/api/assistant/v1`);
they take assistant tokens only.

`--token` and `--token-file` are mutually exclusive. Binding a non-loopback
address without one of them is refused, because it would expose an
unauthenticated remote-code-execution surface. MCP administration over the
HTTP API is only available when a token is configured; without one those
routes stay unavailable.

Browser push notifications tell you when a session needs you while the tab is
in the background:

```bash
agent-deck web --push
```

Then open the Tweaks panel (gear icon, top right) and turn on
**Notifications**. The browser asks for permission once, subscribes with the
server's VAPID key, and keeps the subscription across reloads; notifications
only fire while the tab is unfocused. The switch is hidden when the server runs
without `--push` or the browser has no Push API. Push needs a secure context:
`http://127.0.0.1` or `localhost`, or HTTPS (for example Tailscale Serve).

The server sends each notification to the endpoint the browser subscribed
with, so it refuses endpoints it should never reach: anything but `https`,
credentials in the URL, `localhost` names, and loopback, private, link-local,
CGNAT and IANA special-purpose addresses, including addresses that wrap an
IPv4 address (NAT64 `64:ff9b::/96`, 6to4, Teredo, ISATAP). It checks when the
browser subscribes, when it loads saved subscriptions, and again at every
connect, so a name that resolves to a private address is refused too. Any port
is allowed, because self-hosted push servers (ntfy, UnifiedPush) often run on
one other than 443. If the host sits behind a NAT64 gateway with its own
prefix, add that prefix to `[web] push_deny_prefixes` in `config.toml`: no
built-in list can know it.

On a touch-only device (a phone, or a tablet without a mouse) the session
terminal is a cropped view of the shared tmux window: it does not resize the
window for desktop viewers of the same session. This needs tmux 3.2 or newer
on the session's socket. On an older tmux the touch device sizes the window
like any other viewer.

To reply to a session from the web UI's Chat tab, set `[web] chat_send = true`
in `config.toml`. It is off by default, so the Chat tab stays read-only even
with `mutations_enabled` on. Web sends count against `[costs.budgets]` like any
other send.

To create, start, stop, restart, delete, or open interactive terminals for
configured SSH remotes from the web UI, set `[web] remote_control = true` in
`config.toml`. It is off by default so configured remotes stay read-only in the
browser unless opted in; remote mutations and remote terminal input also require
`mutations_enabled = true` and a non-`--read-only` server.

The browser UI includes the live Command Center, session terminal, costs, archive, and settings views. See [Command Center](../../docs/COMMAND-CENTER.md) for the fleet view; use `--read-only` when browser clients should not mutate sessions. Opening a waiting session in the browser marks it seen (waiting → idle), as attaching in the TUI does; a `--read-only` server never does.

## Fleet board: semantic status

The web UI's **Fleet** tab shows one card per group by default. Its
**Status | Groups** toggle switches to a kanban of what each session's *work*
is doing, taken from its `status` annotation; the browser remembers the
choice. The kanban is not grouped by whether the agent process is running: a
second row of tiles counts its columns, the Running / Waiting / Error / Idle
tiles stay, and runtime state appears on each card as a small dot (hover for
`process: running` etc.).

```bash
agent-deck session annotate <id> --hint status=needs-input \
  --hint goal="…" --hint state="…" --decision "…" --ticket ENG-123
```

| Column | `status` value | Also accepted |
|---|---|---|
| Needs input | `needs-input` | `needs-you`, `needs-human`, `blocked`, `waiting`, `waiting-on-you`, `waiting-for-input` |
| Ready for review | `ready-for-review` | `review`, `in-review`, `needs-review` |
| In progress | `in-progress` | `working`, `active`, `wip`, `in-flight` |
| Parked | `parked` | `paused`, `on-hold`, `hold`, `deferred`, `backlog` |
| Done | `done` | `complete`, `completed`, `finished`, `closed`, `merged`, `shipped` |
| Untriaged | *(unset or any other value)* | |

Values are case-insensitive, and spaces or underscores count as hyphens. A set
status always wins over runtime state. A parked or done session whose process
has stopped shows only a quiet "process not running" note. Cards show the
`goal`, `state` and `decision` hints as **Goal / Current state / Decision**
(`decision` is a decision already taken, as `--decision` records it), falling
back to `headline`. In the Status view, conductor sessions
are pinned above the board, and their `note` (or `summary`) hint is rendered
there as markdown.
