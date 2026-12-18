# Switch to a session

`agent-deck switch <query>` shows a session in the AgentDeck Mac app, from any
terminal, host or tool (voice skill: `skills/agent-deck/references/switch.md`).

```bash
agent-deck switch "api server"            # title, part of one, or group words
agent-deck switch d00d                    # id or unique id prefix
agent-deck switch "voice 0956" --json     # scripts and voice: one JSON object
agent-deck switch docs --no-attach --wait 5s
agent-deck switch "api server" --viewer   # in the terminal where you read me
agent-deck switch "api server" --viewer-of docs --json
```

## Matching

In order: exact id, unique id prefix (at least 4 characters), exact title
(case-insensitive), then a fuzzy score ported from the voice daemon's strict
`matchSession`: token overlap and edit distance over the title, with the group
path as extra words; threshold 0.55; a running or waiting session gets +0.02;
the best must lead the next by 0.15. A number in the query must appear exactly
("0956" never matches "0955"). Archived sessions are left out. It never
guesses: close scores, duplicate titles or a shared id prefix list up to five
choices (exit 3). No match exits 2.

## Delivery

1. On the Mac itself (macOS, not over SSH): `/usr/bin/open agentdeck://focus?session=<id>`.
2. Elsewhere, or when that fails: a `macapp.switch` frame on the profile's
   events bus, `session_id` = the session, data
   `{request_id, requested_at, host}`; the CLI waits `--wait` (default 2s,
   at most 2m) for `macapp.switch.ack` `{request_id, focused, error?}`. A box
   reaches the app over its events follow; the app answers through
   `agent-deck remote <name> events publish --kind macapp.switch.ack`.
3. No app reached: in a terminal (no `--json`, no `--no-attach`) it attaches
   there (`switch-client` inside tmux). Otherwise it reports `queued`: the
   frame stays for an app that connects later.

Both kinds publish without `[macapp] plugins`. The app acks a frame older
than 30 s with `{focused:false, error:"expired"}` and does not move.

## In the terminal you are reading

`--viewer` shows the session in the terminal where the user reads the
calling session (an agent in session A brings B up there). `--viewer-of S`
does the same for the terminal reading S (id or title, the same name rules
as other session verbs). The app is not used, and no other terminal moves.

- The terminal is the most recently active one viewing that session, and only
  one of your own user. Nothing moves when there is none: status
  `no_viewer`, exit 4.
- Same tmux server: that one client switches, as the notification bar's
  `Ctrl+b 1-9` jump does. A TUI paused in that client follows.
- Other tmux server, the agent-deck TUI's client: the TUI is told to open
  the session (its focus request) and that client detaches, so the TUI comes
  back and attaches it.
- Other tmux server, a plain terminal: the client is replaced by
  `agent-deck session attach <id>` of the session.

`--viewer` outside an agent-deck session, or a `--viewer-of` that names no
session, exits 2. The session to show must be running. Without these flags
`switch` works as above (Mac app first).

Known limitations:

- Control-mode clients (`tmux -CC`, as iTerm2's tmux integration uses) are
  never picked: they cannot be told apart from agent-deck's own pipes, so a
  session you read through iTerm2 integration reports `no_viewer`.
- The web terminal and the Mac app's bridge terminals are ordinary tmux
  clients. If one was the most recently active viewer, it is the one that
  moves, not the terminal you are looking at.
- Of several viewers with the same activity second, the lowest client name
  (tty path) is moved.

For notification clicks, `agent-deck session focus --attach --all-clients`
opts out of picking one terminal: every terminal on the target's tmux server
switches, as before.

Security: only tmux clients of the user running the command are moved, and
only to sessions of your profile.

## JSON

```json
{"status":"switched","query":"api servr","session":{"id":"a1b2c3d4-1700000001","title":"api-server","group":"work/backend","path":"/src/api","status":"running"},"via":"app","elapsed_ms":41}
{"status":"queued","query":"docs","session":{"id":"f2f2f2f2-1700000006","title":"docs","group":"work/backend","path":"/src/docs","status":"stopped"},"via":"none","elapsed_ms":2013}
{"status":"ambiguous","query":"voice test","via":"none","candidates":[{"id":"c0ffee00-1700000003","title":"voice test 0956","group":"lab","status":"waiting","score":0.92},{"id":"a1b2ffff-1700000002","title":"Voice Test 0955","group":"lab","status":"idle","score":0.9}],"elapsed_ms":3}
{"status":"not_found","query":"kubernetes","via":"none","elapsed_ms":3}
{"status":"switched","query":"api server","session":{"id":"a1b2c3d4-1700000001","title":"api-server","group":"work/backend","path":"/src/api","status":"running"},"via":"terminal","viewer_of":{"id":"f2f2f2f2-1700000006","title":"docs"},"client":"/dev/pts/3","elapsed_ms":12}
{"status":"no_viewer","query":"api server","session":{"id":"a1b2c3d4-1700000001","title":"api-server","group":"work/backend","path":"/src/api","status":"running"},"via":"none","viewer_of":{"id":"f2f2f2f2-1700000006","title":"docs"},"elapsed_ms":9}
```

`status` is `switched`, `queued`, `attached` (terminal only, never with
`--json`), `ambiguous`, `not_found` or `no_viewer` (`--viewer` only); `via`
is `app`, `terminal`, `tui` (`--viewer` moved the TUI's client) or `none`.
`session` is present only for one match, `candidates` only when ambiguous,
`viewer_of` (`{id, title}`) only with `--viewer`/`--viewer-of`, `client` (the
moved terminal's tty) only when one moved.
