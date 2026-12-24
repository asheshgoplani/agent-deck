# Securing your agent-deck setup

agent-deck is a research preview. It is provided as is, under its [license](../../LICENSE), with no warranty. You run it on your own machines, with your own keys, tokens and network, so you are responsible for securing your own environment. We aim for safe defaults and clear warnings, and this guide helps you with the rest.

[Back to the README](../../README.md) . [Guide index](README.md)

## The short version

- Keep `agent-deck web` on loopback (the default). It makes its own token there; never turn that off with **--no-auth**. If anything else can reach it, give it a strong token with `--token-file`.
- Never put a token in a command line, a chat message or a link you share.
- Tailscale Funnel puts the web UI on the public internet. Only use it with a strong token.
- Add remotes by `~/.ssh/config` host alias. Leave host key checking on.
- Chat bridges: allow only your own user ID. Anyone you allow can tell the conductor what to do.
- Keep `config.toml` and every token file at mode `0600`, their folders at `0700`.
- Decide whether you want updates installed unattended. They are by default.
- Review the hooks and MCP servers agent-deck adds to your agent tools.
- Treat a repository or branch you did not write like code you are about to run.

## The web server and its token

`agent-deck web` starts the browser UI. It listens on `127.0.0.1:8420` by default, so only this machine can reach it. The web UI can type into your sessions and start new ones. Anyone who can use it can run commands as you.

### The token agent-deck makes for you

On a loopback address (the default) with no `--token` or `--token-file`, `agent-deck web` makes a token for you. This covers the TUI with the web server and `agent-deck web --no-tui` alike:

- It is 32 random bytes from the operating system (`crypto/rand`), written as 64 hex characters.
- It is kept in `web-default-token` in the data folder (`~/.local/share/agent-deck/web-default-token`, or `~/.agent-deck/web-default-token` on older installs). The file is written at mode `0600`, and a data folder that agent-deck creates gets mode `0700`.
- Every start reuses it, so a signed-in browser stays signed in after a restart and the printed link still works. A missing file, or one that does not hold a token in that format (64 lower-case hex characters), is replaced with a new token. A token you choose yourself belongs in a `--token-file` (below), not in this file. Several agent-deck processes that start at the same time agree on one token.
- agent-deck refuses to start when that file is a symlink, is not a regular file, is group- or world-accessible, or belongs to another user account: someone else may know the token. Delete the file (a new token is written on the next start). If it is your own file and only its mode is too open, `chmod 600` works too.
- At start it prints the link to open on standard output, `Web server: http://127.0.0.1:8420/?token=<token>`, and the line `Web owner token: kept in <file> ...`. The TUI shows the same link on its own footer row until you press Esc. On a terminal too narrow for the whole link, that row names the token file instead and never shows part of the token; quit the TUI to see the link `agent-deck web` printed before it. agent-deck prints the token nowhere else. Its own logs, the debug log and the crash dump, write `<redacted>` in its place. Standard output is not one of those logs: if a service manager (systemd, launchd) or a script saves what `agent-deck web` prints, that saved output holds the link with the token, so keep it private. If you turn on push notifications, their links carry the token, encrypted for the browser that subscribed.
- To change the token, delete the file and restart `agent-deck web`. Every signed-in device is signed out and has to open the new link.

One file serves every profile and port, because the sign-in cookie belongs to the host, not the port. It is a different file from the `web-token` file you create for `--token-file` below, and agent-deck never writes to that one.

A program that calls the web API on loopback without the token now gets HTTP 401. Give it the token from the file, as an `Authorization: Bearer` header. A request that changes something (POST, PUT, PATCH or DELETE) must also send an `Origin` or `Referer` header that matches the server's address, or it gets HTTP 403. Assistant tokens made on the `/connect` page while the server had no token are refused once it has one: make them again.

### Turning the token off: **--no-auth**

**--no-auth** runs a loopback server with no token, the way `agent-deck web` worked before. The server then lets in every request that reaches it: every program and every user account on this machine can read your sessions, type into them and start new ones. Every start with it prints a `WARNING` block on standard error and a warning on its own TUI footer row, until you press Esc. Do not use it on a machine other people log into, or when you run tools you do not fully trust.

**--no-auth** together with `--token` or `--token-file` is an error. So is **--no-auth** with a non-loopback `--listen`, with or without `--insecure-bind`.

agent-deck refuses to listen on a non-loopback address without a token. The MCP admin routes of the HTTP API stay off when there is no token. `--insecure-bind` turns the first check off. **Warning:** a non-loopback server started with `--insecure-bind` and no `--token` or `--token-file` has no token at all. Anyone who can reach it over the network can read your sessions, type into them and run commands as you. Do not use it. Never use it on a network you do not fully control. On a loopback address `--insecure-bind` changes nothing: the token agent-deck made is still required.

### Set your own token

To choose the token yourself, or to use one on a non-loopback address, keep it in a file. Create the folder (mode `0700`) and the file (mode `0600`) first, then write the token into it:

```bash
install -d -m 700 ~/.config/agent-deck
install -m 600 /dev/null ~/.config/agent-deck/web-token
printf '%s' "$(openssl rand -hex 32)" > ~/.config/agent-deck/web-token
agent-deck web --token-file ~/.config/agent-deck/web-token
```

On older installs that keep their config in `~/.agent-deck`, use the same steps with `~/.agent-deck` in place of `~/.config/agent-deck`.

agent-deck refuses a token file that is group- or world-accessible (any permission bit for group or others), empty, larger than 4 KB, or not a regular file. Use a hex token like the one above: it fits in the sign-in cookie.

Do not use `--token`. A command line is visible to every user on the machine (in `ps` and `/proc`), and it lands in shell history. `--token-file` keeps the secret out of both.

### Signing in from a browser

Open the link agent-deck printed at start, or `http://127.0.0.1:8420/?token=<your token>` for a token of your own, once, on your own device. The server then sets an HttpOnly cookie that lasts 30 days, and you can use the plain address.

That first link holds the token. Do not bookmark it, paste it into chat, or share a screenshot of it. If a token leaks, write a new one to the file and restart `agent-deck web`. Every signed-in device is signed out.

### Listening beyond loopback

```bash
agent-deck web --no-tui --listen 0.0.0.0:8420 --token-file ~/.config/agent-deck/web-token
```

This serves plain HTTP to your network. The token and the cookie cross the network in the clear. Prefer HTTPS in front (Tailscale Serve or a reverse proxy, below) and keep agent-deck itself on loopback.

`--read-only` shows output but takes no input. Use it for a screen you only want to watch:

```bash
agent-deck web --read-only --token-file ~/.config/agent-deck/web-token
```

Only `--read-only` stops typing into sessions. `[web] mutations_enabled = false` blocks create, edit and delete calls, but you can still type into sessions from the web UI.

### Tailscale Serve and Funnel

Tailscale Serve gives the web UI an HTTPS address that only your tailnet can reach. Funnel publishes it to the whole internet.

- Serve forwards requests to `127.0.0.1`. agent-deck sees them as local. With no token, everyone on your tailnet who can reach this machine gets in. Use a token with Serve too.
- Funnel means anyone on the internet can open your web UI, and the token is all that keeps them out of your sessions. Never run Funnel without a strong token from `--token-file`. If you do not need public access, use Serve.
- Add the Tailscale host name so agent-deck accepts it, with `--allowed-host` or `[web] allowed_hosts`:

```toml
[web]
allowed_hosts = ["mybox.example-tailnet.ts.net"]
```

```bash
agent-deck web --no-tui --token-file ~/.config/agent-deck/web-token --allowed-host mybox.example-tailnet.ts.net
```

Then point `tailscale serve` (or `tailscale funnel`) at port 8420. See the Tailscale docs for its commands.

### Reverse proxies

The same rules apply to Caddy, nginx and others:

- Keep agent-deck on `127.0.0.1` and let the proxy forward to it.
- Always set a token. A proxy makes every request look local to agent-deck.
- Terminate HTTPS at the proxy and send `X-Forwarded-Proto: https`, so the cookie is marked Secure.
- Add the proxy's host name with `[web] allowed_hosts`. Other host names get HTTP 421.
- Do not log query strings. The sign-in link carries the token in its query string.
- Login pages at the proxy are welcome, but keep the agent-deck token as well.

Assistants and bots get their own scoped tokens. See [Connect an assistant](../assistants/README.md). Start the server with an owner token before you connect an HTTP bot.

### Push notifications

With `--push`, the server sends each notification to the endpoint a signed-in browser subscribed with. It refuses endpoints in loopback, private, link-local, CGNAT and IANA special-purpose ranges, `localhost` names, and addresses that wrap a private IPv4 address (NAT64 `64:ff9b::/96`, 6to4, Teredo, ISATAP), when the browser subscribes, when saved subscriptions load, and on every connect.

- Any port on a public host is allowed, by design: self-hosted push servers (ntfy, UnifiedPush) often use one other than 443.
- On a host behind a NAT64 gateway with its own prefix (RFC 6052), add that prefix to `[web] push_deny_prefixes`. The built-in list knows only the well-known prefixes, so without it `<your prefix>::<private IPv4>` looks public. `dig AAAA ipv4only.arpa` shows the prefix your network uses.

## Remotes and SSH

agent-deck reaches remote machines with your own `ssh`, your keys and your `~/.ssh/config`.

### Use host aliases

Put each host in `~/.ssh/config` and add the remote by its alias:

```
Host dev-box
  HostName dev-box.example.internal
  User me
  IdentityFile ~/.ssh/id_ed25519
```

```bash
agent-deck remote add dev dev-box
```

The alias keeps user names, ports, keys and jump hosts in one file you control. It is stored as `[remotes.<name>] host` in `config.toml`. agent-deck refuses a host that starts with `-` or contains spaces.

### Host key checking stays on

For a remote you add by host alias, agent-deck never turns host key checking off and never points ssh at an empty known-hosts file. It runs ssh in batch mode, so an unknown or changed host key fails at once with `Host key verification failed`. Connect once by hand (`ssh dev-box`), check the fingerprint, and accept it. Do not "fix" a failure with `StrictHostKeyChecking no`. A changed key can mean someone is in the middle.

Sandbox providers are the one exception. When a provider hands agent-deck the sandbox's host keys, they are pinned. When it does not, agent-deck trusts the first key it sees (`StrictHostKeyChecking accept-new`) and keeps it in that sandbox's own known-hosts file, never in yours. A changed key still fails after that. If you write a provider, return the host keys.

### What a remote can and cannot do

A remote runs its own agent-deck as your user there. Only add machines you control.

- Its sessions' output shows in your terminal and in the web UI. Terminal output can set your clipboard, so look at what you paste after watching output from a remote or an untrusted session.
- Links in the web UI ask before opening, unless the host is in `[web] trusted_domains`. Keep `[web] confirm_link_open = true` (the default).
- Reports you pull with `agent-deck remote drain` land in a conductor's inbox. The conductor reads them as text and may act on them.
- A remote does not connect back to your machine. Your controller connects to it.
- By default your controller also updates older remotes (`[updates] auto_update_remotes`). Set it to `false` to update remotes by hand with `agent-deck remote update`.

## Chat bridges and the conductor

The conductor is an agent session that takes instructions from Telegram, Discord, Slack or Mattermost. It treats every message it receives as instructions, including text that looks like a slash command. It can run commands on your machine. So the people you allow in chat can, in effect, run commands as you. Keep that list to yourself.

Allow lists use numeric user IDs, Slack member IDs, or a Mattermost username or user ID, never display names. Anyone can pick any display name.

### Telegram

```toml
[conductor.telegram]
token = "$TELEGRAM_BOT_TOKEN"
user_id = "123456789"
```

Only messages from `[conductor.telegram] user_id` are answered. Others are refused and logged.

### Discord

```toml
[conductor.discord]
bot_token = "$DISCORD_BOT_TOKEN"
guild_id = "111111111111111111"
channel_id = "222222222222222222"
user_id = "333333333333333333"
```

The bridge only starts Discord when all four are set, and answers only `[conductor.discord] user_id`.

### Slack

```toml
[conductor.slack]
bot_token = "$SLACK_BOT_TOKEN"
app_token = "$SLACK_APP_TOKEN"
channel_id = "C01234567"
allowed_user_ids = ["U01234567"]
```

With `[conductor.slack] allowed_user_ids` empty, every Slack user is refused. `[conductor.slack] allow_all_users = true` lets every member of the workspace in. Avoid it unless the workspace is just you.

### Mattermost

```toml
[conductor.mattermost]
server_url = "https://mattermost.example.com"
bot_token = "$MATTERMOST_BOT_TOKEN"
user = "your-username"
```

The bridge answers only `[conductor.mattermost] user`, a username or user ID, and ignores posts made by webhooks, bots and plugins. Keep `[conductor.mattermost] allow_insecure_http` off (the default) and use an `https` server URL. With it on, plain `http` is allowed to any host, and the bot token and every message travel unencrypted.

### Bot tokens

- Keep bot tokens in `config.toml` (mode `0600`), or reference them: a value of `"$NAME"` is read from the bridge's environment, and on macOS `"keychain:<service>"` is read from the Keychain.
- Never paste a bot token into chat, an issue, or a log you share.
- If a token leaks, revoke it in the platform's developer settings first, then put the new one in `config.toml` and restart the bridge.

More setup detail: [Telegram](../conductor/telegram.md), [Discord](../conductor/discord.md), [Slack](../conductor/slack.md), [Mattermost](../conductor/mattermost.md).

## Secrets and file modes

These files hold secrets. agent-deck writes the ones it creates with the modes shown.

| File | What it holds | Mode |
|------|---------------|------|
| `~/.config/agent-deck/config.toml` (older installs: `~/.agent-deck/config.toml`) | bridge tokens, MCP `env` and `headers` | `0600`, folder `0700` |
| your web token file | the web owner token | `0600` (refused otherwise) |
| `web-default-token` in the data folder | the web owner token agent-deck made | `0600` (refused otherwise, and refused as a symlink) |
| `profiles/<profile>/web_push_vapid_keys.json` in the data folder (`~/.local/share/agent-deck`, or `~/.agent-deck` on older installs) | web push signing keys | `0600` |
| `assistants/<name>.token` in the data folder | assistant tokens | `0600` |
| `.mcp.json` in a project (also `.cursor/mcp.json`, `opencode.json`) | MCP `env` values for that project | `0600`, added to `.git/info/exclude` |

agent-deck also edits your agent tools' own config files (see the next section). It writes each of them back at `0600` when it installs or repairs its hooks, even if the file was more open before:

| Tool file | Mode after agent-deck writes it |
|-----------|---------------------------------|
| `~/.claude/settings.json` | `0600` |
| `~/.gemini/settings.json` | `0600` |
| `~/.cursor/hooks.json` | `0600` |
| `~/.codex/config.toml` | `0600` |
| `~/.kimi-code/config.toml` | `0600` |
| `~/.hermes/config.yaml` | `0600` |

If you keep API keys in them, also keep their folder at `0700` (`chmod 700 ~/.claude ~/.gemini ~/.cursor`). agent-deck does not change the mode of a folder that already exists, and when it has to create one of these folders it creates it at `0755` (`~/.kimi-code` at `0700`). The files inside stay `0600`, so others can see their names but not read them.

Check and fix modes:

```bash
install -d -m 700 ~/.config/agent-deck
chmod 700 ~/.config/agent-deck
if [ -d ~/.local/share/agent-deck ]; then chmod 700 ~/.local/share/agent-deck; fi
if [ -f ~/.config/agent-deck/config.toml ]; then chmod 600 ~/.config/agent-deck/config.toml; fi
if [ -f ~/.config/agent-deck/web-token ]; then chmod 600 ~/.config/agent-deck/web-token; fi
ls -la ~/.config/agent-deck
```

On older installs that keep config and data in `~/.agent-deck`, use the same steps on that one folder. The folder already exists there, so skip the `install -d` line. Change only the folder and the secret files, by name. The folder also holds scripts agent-deck runs, such as the conductor's, and they must stay at `0755`:

```bash
chmod 700 ~/.agent-deck
if [ -f ~/.agent-deck/config.toml ]; then chmod 600 ~/.agent-deck/config.toml; fi
if [ -f ~/.agent-deck/web-token ]; then chmod 600 ~/.agent-deck/web-token; fi
ls -la ~/.agent-deck
```

In both blocks, each `if` line skips a folder or file you do not have yet.

On a machine other people log into:

- Keep your home folder at `0700`.
- Never start `agent-deck web` with **--no-auth**.
- Never pass a secret as a command-line flag. Other users can see command lines.
- Keep the `agent-deck` binary where only you can write it. Hooks and timers run it as you.

Debug logs can contain MCP URLs. Put API keys in an MCP's `headers`, not in its URL, and read a debug log before you share it.

## Updates and releases

By default agent-deck checks for a new release about every 90 seconds and installs it without asking. Homebrew installs are the exception, see below.

| Setting | Default | What it does |
|---------|---------|--------------|
| `[updates] check_enabled` | `true` | every automatic check and install: the TUI, the CLI's update notice, the daily timer, `web --no-tui` and `notify-daemon` |
| `[updates] auto_install` | `true` | install new releases unattended: from the TUI, the daily timer, `web --no-tui` and `notify-daemon` |
| `[updates] auto_restart` | `true` | restart agent-deck in place after an install |
| `[updates] auto_update` | `false` | ask on TUI startup to install |
| `[updates] manage_timer` | `true` | install and heal the daily update timer |
| `[updates] auto_update_remotes` | `true` | bring older remotes up to your version |

`notify-daemon` is the conductor's notifier service (`agent-deck notify-daemon`). `agent-deck conductor setup` installs it, and it keeps running in the background.

If you installed agent-deck with Homebrew, nothing installs an update on its own: the TUI, the daily timer, `web --no-tui` and `notify-daemon` all skip Homebrew installs. `agent-deck update` asks first, then runs `brew update && brew upgrade asheshgoplani/tap/agent-deck` for you. Homebrew does that download, so the checks below are not used for it.

### What is checked

Each download is checked against the SHA-256 in the release's `checksums.txt`. A mismatch or a missing entry stops the install. `install.sh` does the same.

`checksums.txt` comes from the same release. It proves the download is intact, not who built it. Releases also carry GitHub build provenance, which you can check by hand:

```bash
gh attestation verify agent-deck_*_linux_amd64.tar.gz --repo asheshgoplani/agent-deck
```

The updater does not check signatures yet. Signed releases that agent-deck verifies itself before installing are planned.

### Turn off unattended installs

```toml
[updates]
auto_install = false
auto_restart = false
manage_timer = false
auto_update_remotes = false
```

Then remove the timer and check it is gone:

```bash
agent-deck update --uninstall-timer
agent-deck update --timer-status
```

`auto_install = false` plus removing the timer stops unattended installs everywhere, `web --no-tui` and `notify-daemon` included. Those two still check for new releases; they just do not install them.

To stop the checks too, set `[updates] check_enabled = false`. It turns off every automatic check and install: the TUI, the CLI's update notice, the daily timer, `web --no-tui`, `notify-daemon` and the automatic update of older remotes. A timer you have not removed still runs, but checks and installs nothing. A `config.toml` that does not parse keeps them off too. `agent-deck update` and `agent-deck remote update` still work when you run them, and an `agent-deck update` you run still updates older remotes unless `auto_update_remotes = false`.

You can also set the switches from the CLI, for example `agent-deck config set updates.auto_install false`. Update by hand with `agent-deck update`: it shows what changed and asks first. `agent-deck update --check` only looks.

## Hooks and MCP servers

agent-deck adds small hooks to your agent tools so it can see when a session is busy or waiting. Each hook runs the `agent-deck` binary as you.

| Tool | Where | When it is added |
|------|-------|------------------|
| Claude Code | `~/.claude/settings.json` (or your `CLAUDE_CONFIG_DIR`, or a profile's `[profiles.<name>.claude] config_dir`) | the TUI asks once; `agent-deck hooks install` |
| Codex | `notify` in `~/.codex/config.toml` (or `$CODEX_HOME`) | when you create a Codex session and no `notify` is set; `agent-deck codex-hooks install` |
| Cursor | `~/.cursor/hooks.json` | automatically, unless `[cursor] hooks_enabled = false` |
| Gemini | `~/.gemini/settings.json` | `agent-deck gemini-hooks install` |
| Hermes | `~/.hermes/config.yaml` | the TUI asks once; `agent-deck hermes-hooks install` |
| Kimi | `~/.kimi-code/config.toml` | the TUI asks once; `agent-deck kimi-hooks install` |
| pi | an extension file in `~/.pi/agent/extensions` | `agent-deck pi-hooks install` |

agent-deck also wraps Claude Code's `statusLine` in `settings.json` with `agent-deck usage statusline-wrap`, to read model and usage figures. Your own status line still runs inside it. It does this in your Claude config folder and in every folder set as a `[profiles.<name>.claude] config_dir`:

- `agent-deck hooks install` wraps all of these folders.
- The TUI and `agent-deck web --no-tui` wrap them each time they start while agent-deck's Claude hooks are in the Claude folder they use, or once you have said yes to the TUI's hooks question (they then put the hooks back first). The TUI also wraps them the moment you say yes.
- `notify-daemon` wraps them each time it starts.

At start, the TUI, `web --no-tui` and `notify-daemon` wrap the profile folders every time, but your Claude config folder only while agent-deck's hooks are in it. They write only when they run from an installed `agent-deck` (in `/usr/local/bin`, `/usr/bin`, `~/.local/bin` or a Homebrew `bin` folder). They skip all of this when `[claude] hooks_enabled = false`.

`agent-deck hooks uninstall` puts your original status line back in all of these folders. Your Claude config folder stays that way while agent-deck's hooks are gone from it. The profile folders do not: the next `notify-daemon` start wraps them again, and so does the next TUI or `web --no-tui` start if the hooks are still in the Claude folder it uses or you once said yes to the TUI's hooks question. To keep every status line as it is, set `[claude] statusline_feed = false` first, then run `agent-deck hooks uninstall`.

```toml
[claude]
statusline_feed = false
```

Review and remove them:

```bash
agent-deck hooks status
agent-deck hooks uninstall
agent-deck codex-hooks status
agent-deck codex-hooks uninstall
agent-deck cursor-hooks uninstall
agent-deck gemini-hooks uninstall
agent-deck hermes-hooks uninstall
agent-deck kimi-hooks uninstall
agent-deck pi-hooks uninstall
```

`agent-deck hooks uninstall` takes the Claude hooks out of one folder: `CLAUDE_CONFIG_DIR` if it is set, else the `config_dir` of the profile it runs under, else `[claude] config_dir`, else `~/.claude`. For each profile with its own `[profiles.<name>.claude] config_dir`, run it again with that profile:

```bash
agent-deck -p <name> hooks uninstall
```

If you once said yes to the TUI's hooks question, the TUI and `web --no-tui` put the Claude hooks back on their next start. To keep them off, set `[claude] hooks_enabled = false`, as shown below.

agent-deck also keeps one hook on your tmux server. It sizes windows you open by hand inside agent-deck sessions, and it stays on the server after agent-deck exits. Check and remove it with:

```bash
agent-deck tmux-hooks status
agent-deck tmux-hooks uninstall
```

The next session start installs it again.

To keep Claude Code hooks off, set `[claude] hooks_enabled = false`. agent-deck then falls back to reading the terminal.

```toml
[claude]
hooks_enabled = false

[cursor]
hooks_enabled = false
```

MCP servers are defined in `config.toml` under `[mcps.<name>]`, with `command`, `args` and `env`, or with `url` and `headers`. When you attach one, agent-deck writes it into the project's `.mcp.json` or the tool's config. An MCP server runs as you, with whatever its `env` gives it. Only add servers you trust.

- Keep keys in `[mcps.<name>] env` or `[mcps.<name>] headers`, not in `[mcps.<name>] url`. URLs end up in more places, such as logs.
- See what is defined with `agent-deck mcp list`, and remove one from a session with `agent-deck mcp detach <session> <mcp>`.
- Never commit a project's `.mcp.json`. agent-deck adds it to `.git/info/exclude`, but a `git add -f` still picks it up.

## Untrusted repositories and branches

A repository can carry instructions and config that your agent tool reads: `CLAUDE.md`, `AGENTS.md`, `.mcp.json`, tool settings and scripts. Treat a repository or branch you did not write like code you are about to run.

### Folder trust

`[security] auto_trust_folders` is `false` on new installs. On an install older than v1.16.34 it stays `true`: agent-deck writes `auto_trust_folders = true` into your `config.toml` once. Look for that line. While it is on, agent-deck marks every folder it starts a session in as trusted, so your agent tool does not ask. Set it to `false`. Add only your own folders to `[security] trusted_folders`, or use `agent-deck launch --trust-folder` for one folder.

### Permission bypass

`[claude] dangerous_mode`, `[codex] yolo_mode` and `[gemini] yolo_mode` let the agent act without asking. They are off on new installs; installs older than v1.16.34 may have `dangerous_mode` on. Check with `agent-deck config get claude.dangerous_mode`. Turn them off for code you have not reviewed, or run that work in the [Docker sandbox](../../skills/agent-deck/references/sandbox.md).

```toml
[security]
auto_trust_folders = false

[claude]
dangerous_mode = false

[codex]
yolo_mode = false
```

### Worktree hooks

A repository can ship `.agent-deck/worktree-setup.sh` and `.agent-deck/worktree-destruction.sh`. They only run after you approve their exact contents (`[worktree] run_repo_scripts = "prompt"`, the default). Set `"never"` on machines where you open other people's code. Do not use `"always"`. Details: [Approving worktree hooks](worktrees.md#approving-worktree-hooks).

```toml
[worktree]
run_repo_scripts = "never"
```

### `.worktreeinclude`

`.worktreeinclude` copies ignored files, often `.env` and other secrets, from your main checkout into each new worktree. A source symlink can bring in a file from outside the repository. Agent Deck warns once per such link and still copies the file contents into the worktree. Only let it copy secrets into worktrees of branches you trust. Before you make a worktree for someone else's branch, review the branch, or take the secret patterns out of `.worktreeinclude` first. See [Copying gitignored files](worktrees.md#copying-gitignored-files-worktreeinclude).

[Forks with state](sessions.md) preserve untracked Git symlinks and, when you opt into copying ignored files, ignored symlinks in Git and colocated Jujutsu workspaces. Each preserved link that resolves outside the parent repository triggers a warning. A relative link can resolve differently in the new workspace. Check the links before running tools there.

For single-repo and multi-repo creation, review the CLI warnings on stderr or the TUI warning count and individual `debug.log` records. The TUI also records advisories returned by remote creation.

## Reporting a problem

Found a security issue in agent-deck? Please report it privately, as [SECURITY.md](../../SECURITY.md) explains. Do not open a public issue.
