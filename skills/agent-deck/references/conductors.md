# Conductors and Watchers

Long-lived orchestrator sessions, their remote channels, and the watchers that route inbound events to them.

## Conductors

A conductor is a persistent agent-deck session that orchestrates other sessions. It watches the rest of your sessions, auto-responds when confident, escalates to you when ambiguous, and optionally pairs with a remote channel (Telegram or Slack) so you can talk to it from your phone.

Use this section when the user says **"conductor"**, **"set up a conductor"**, **"monitor sessions"**, **"telegram bot for agent-deck"**, **"slack bot for agent-deck"**, or **"remote control my sessions"**.

```bash
# Create a conductor in the default profile
agent-deck conductor setup ops --description "Ops monitor"

# Create on a specific profile (work/personal/etc.)
agent-deck -p work conductor setup infra --description "Infra watcher"

# Use a non-Claude agent for the conductor itself
agent-deck conductor setup review --agent codex --description "Codex reviewer"
# Only inside the isolated disposable lab with AGENTDECK_CHANNEL_LAB set
agent-deck -p channel-test conductor setup triage --agent agy --json --no-heartbeat --no-orders

# Provide custom env (e.g., third-party Anthropic-compatible endpoint)
agent-deck conductor setup glm-bot \
  -env ANTHROPIC_BASE_URL=https://api.z.ai/api/anthropic \
  -env ANTHROPIC_AUTH_TOKEN=<token>

# Status across all conductors
agent-deck conductor status

# List configured conductors
agent-deck conductor list
```

Each conductor lives at `~/.agent-deck/conductor/<name>/` (new installs: `$XDG_DATA_HOME/agent-deck/conductor/<name>/`, default `~/.local/share/agent-deck/conductor/<name>/`) with its own `CLAUDE.md` (or `AGENTS.md` for Codex), `meta.json`, `state.json`, and `task-log.md`. Multiple conductors per profile are supported and each can pair with its own bot.

The bridge (`bridge.py`) keeps the conductor session itself alive on purpose: it runs `session start` on a `stopped` or `error` conductor when the bridge starts, when a chat message arrives, and on a heartbeat tick with something to deliver. So a conductor `/exit` is undone; stop the bridge to keep it down. The bridge never starts workers, and worker recovery (heartbeat rules, watchdog, `fleet recover`) leaves `stopped` sessions alone, so a worker quit with `/exit` (now `stopped`) stays down. Details: [docs/guide/conductor.md](https://github.com/asheshgoplani/agent-deck/blob/main/docs/guide/conductor.md).

### Channels (Telegram / Slack)

Channels are how a conductor talks to you remotely. Each conductor pairs **one-to-one** with its own bot — bots are not shared. `agent-deck conductor setup` interactively walks you through Telegram or Slack pairing during creation.

Key constraints:

- The Telegram plugin must be installed under the conductor's Claude profile, but **never globally enabled** in `settings.json`. Per-session activation happens via the `channels` field on the conductor's session record.
- Bot tokens live at `<channel-state-dir>/.env` (chmod 600). Never committed to git.
- Exactly one bot, one conductor, one chat — the routing is deterministic.
- Watch for the "many competing telegram pollers" gotcha (see [Many competing telegram pollers](gotchas.md#many-competing-telegram-pollers-after-multiple-session-starts)) — child sessions inherit `TELEGRAM_STATE_DIR` and can leak duplicate pollers on the same bot token, causing 409 conflicts.

**See:** [docs/conductor/](https://github.com/asheshgoplani/agent-deck/blob/main/docs/conductor/) for the full quickstart, channel setup, multi-conductor setups, and lifecycle commands.

### Running slash commands from a channel (`/cmd`)

Claude Code client commands (`/model`, `/compact`, `/clear`, `/exit`, any slash command or plugin skill) cannot be run from inside a conversation. The conductor quick command `/cmd <session> <slash command>` runs one on another session and replies on the same channel:

```
/cmd api /model claude-haiku-5-5   -> "api is now on Haiku 5.5 (was Fable 5.1)."
/cmd voice-test /compact           -> "Compacted voice-test."
/cmd api what can I run            -> "42 commands: 30 built in, 4 of yours, plugins voice-mode and superpowers."
```

Path: channel message -> conductor session (the Telegram channel plugin delivers it as a turn; `bridge.py` delivers it with `session send`) -> `session command`:

```bash
agent-deck -p <profile> session command --json --wait-idle 60s <session> '/compact'   # single quotes: no $(...) or backtick expansion
agent-deck -p <profile> session commands --json <session>      # "what can I run"
```

The conductor replies with one line from the JSON (`after` or the first `evidence` entry when `ok`, otherwise `code` and `error`). When the target is the conductor itself, add `--background` (it is busy until its turn ends).

- Never relay a slash command with `session send` or `tmux send-keys`; see [Slash commands typed with session send are unsafe](gotchas.md#slash-commands-typed-with-session-send-are-unsafe).
- Through `bridge.py` (Telegram) the text reaches the conductor with `session send`, so a message starting with `/` is typed into the conductor's own composer as a slash command and can open its picker. Send it as `cmd <session> <slash command>` (no leading slash) on that path. Slack treats a leading `/` as a Slack command, so use `cmd ...` there too; the bridge's `[from:...]` tag keeps the rest safe.
- `unsupported_tool`: only Claude targets are supported for now.

## Watchers

Watchers listen for inbound events (webhooks, push notifications, GitHub events, Slack messages) and route them into conductor sessions. Use them when the user says **"set up a watcher"**, **"listen for webhooks"**, **"route GitHub events to my conductor"**, **"forward ntfy notifications"**, or similar.

Four adapter types are supported:

| Type | Required flag | Typical use |
|------|---------------|-------------|
| `webhook` | `--port` | Generic HTTP listener |
| `github` | secret from `$GITHUB_WEBHOOK_SECRET` or `--secret-file <chmod-600 file>` (an inline `--secret` is refused) | GitHub repo webhooks with HMAC verification |
| `ntfy` | `--topic` or `--random-topic` | ntfy.sh push notifications |
| `slack` | `--topic` or `--random-topic` | Slack (via Cloudflare Worker bridge) |

```bash
agent-deck watcher create <type> --name <name> <adapter-flags...>
agent-deck watcher start <name>
agent-deck watcher list                # health + events/hour
agent-deck watcher test <name>         # synthetic event (verify routing)
```

Full conversational setup flow is available as a separate skill:

```bash
agent-deck watcher install-skill watcher-creator
```

After running the install command, read the installed `watcher-creator/SKILL.md` to walk the user through adapter selection, required settings, and configuring the effective watcher data dir's `clients.json` routing (`${XDG_DATA_HOME:-$HOME/.local/share}/agent-deck/watcher/clients.json` for new users; legacy `~/.agent-deck/watcher/clients.json` when existing watcher state is present).

See `agent-deck watcher --help` for the full command surface and per-adapter examples.
