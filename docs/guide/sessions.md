# Sessions, groups and config

[Back to the README](../../README.md) . [Guide index](README.md)

## Features

### MCP Manager

Attach MCP servers without touching config files. Need web search? Browser automation? Toggle them on per project or globally. Agent Deck handles the restart automatically.

- Press `m` to open, `Space` to toggle, `Tab` to cycle scope (LOCAL/GLOBAL), type to jump
- Define your MCPs once in `$XDG_CONFIG_HOME/agent-deck/config.toml` (default `~/.config/agent-deck/config.toml`), then toggle per session — see [Configuration Reference](../../skills/agent-deck/references/config-reference.md)

### Skills Manager

Attach/detach Claude skills per project with a managed pool workflow.

- Press `s` to open Skills Manager for a Claude session
- Available list is pool-only (`$XDG_CONFIG_HOME/agent-deck/skills/pool`, default `~/.config/agent-deck/skills/pool`) to keep attach/detach deterministic
- Apply writes project state to `.agent-deck/skills.toml` and materializes into `.claude/skills`
- Type-to-jump is supported in the dialog (same pattern as MCP Manager)

### Declarative groups

Declare groups in `config.toml` so they exist on startup. Set `create = true` to ensure a group exists, and `default_path` to set the working directory for new sessions in it:

```toml
[groups."staging"]
create = true                      # ensure the group exists

[groups."projects/devops"]
create = true
default_path = "~/repos/devops"    # working directory for new sessions
```

On startup each group with `create = true` is created if missing (along with any parent groups). `default_path` is written to the state DB for any group that exists — including groups created from your sessions — so `create = true` is optional when the group is already there. Reconciliation is additive: removing a group from `config.toml` leaves the group and its sessions in place, and omitting `default_path` keeps any value already set. Clear a default with `agent-deck group update <name> --clear-default-path`.

### Per-group Claude config

Agent Deck supports per-group `CLAUDE_CONFIG_DIR` and `env_file` overrides. Useful when a single profile hosts groups that should authenticate against different Claude accounts — for example, a personal profile hosting a `conductor` group pinned to `~/.claude-team` while other groups stay on `~/.claude`.

Override any group by adding a `[groups."<name>".claude]` table to `$XDG_CONFIG_HOME/agent-deck/config.toml` (default `~/.config/agent-deck/config.toml`):

```toml
[groups."conductor".claude]
config_dir = "~/.claude-team"
env_file = "~/git/work/.envrc"
```

Lookup priority: `account > conductor > group > env > profile > global > default`. The `env_file` is `source`d into the tmux pane before `claude` (or the custom command) execs, so any exports it contains become part of the session environment.

Human-watchable verification: `bash scripts/verify-per-group-claude-config.sh`. The harness creates two throwaway groups, launches one normal and one custom-command session, and prints a pass/fail table.

#### Per-conductor Claude config (v1.5.4)

Conductors are first-class agent-deck entities (see `agent-deck conductor setup`). Each conductor can carry its own Claude `config_dir` and `env_file` via a top-level `[conductors.<name>.claude]` block:

```toml
[conductors.gsd-v154.claude]
config_dir = "~/.claude-team"
env_file = "~/git/work/.envrc"
```

The conductor name is the string you passed to `agent-deck conductor setup <name>` — it's the same name that appears in session titles (`conductor-<name>`).

**Precedence chain** (most-specific → least-specific):

1. The session's account (`--account <name>` → `[profiles.<name>.claude]`)
2. `[conductors.<name>.claude]` (when the session is a conductor session, i.e. Title starts with `conductor-`)
3. `[groups."<group>".claude]`
4. `CLAUDE_CONFIG_DIR` env var
5. `[profiles.<profile>.claude]`
6. `[claude]` (global)
7. `~/.claude` (default)

This means a single `[conductors.gsd-v154.claude]` line replaces the need to duplicate the config into `[groups."conductor".claude]` — the conductor block scopes to exactly that conductor, not to every conductor that shares the `conductor` group.

Backward compat: sessions in the `conductor` group with NO matching `[conductors.<name>.claude]` block continue to resolve via `[groups."conductor".claude]`.

#### Context window and the proactive `/clear`

The session analytics context bar divides the current prompt size by the model's context window. A model id does not carry its window, so a size read off the model-id table is shown as `≈49.5% (window inferred from model id)`, a reading larger than that table figure is shown as over-limit with the figure named (the window is then unknown, not 100% full), and an id the table has never seen shows `window unknown`. Set `AGENTDECK_CONTEXT_WINDOW=<tokens>` in the deck's environment to supply the real size; it renders plain, with no `≈`.

A conductor's proactive `/clear` (`clear_on_compact`) only arms on an established window — that variable, or a size the harness reported. On an inferred, unknown or disproved window it stays off and the conductor falls back to Claude's own compaction; the reason is logged once per session as `conductor_clear_on_compact_disarmed`. See [issue #2026](https://github.com/asheshgoplani/agent-deck/issues/2026).

#### Switch a session's account on the fly

For a new one-shot session, use `agent-deck launch . -c claude --account <name>`.
Run `agent-deck accounts` (or `agent-deck accounts --json`) to list named slots
configured under `[profiles.<name>.claude].config_dir`.

To put every *new* Claude session on one slot until you change it (say, while
another account is near its weekly limit), set a default account:
`agent-deck config set claude.default_account work`, or Settings (`S`) →
Claude → Default account. The New Session dialog then starts on
`work (default)`, and `add` / `launch` without `--account` use it too.
Existing sessions keep their account, a group or conductor `config_dir` still
wins, and this machine's default never travels to a remote (a remote server
applies its own `default_account`, if it has one). See
[`default_account`](../../skills/agent-deck/references/config-reference.md#claude-section).

`agent-deck session switch-account <session> <account>` moves an existing session to another Claude account — **conversation included**. The session stops, its conversation file is migrated into the target account's config dir (copy-only, with a destination backup and size verification), the account is set, and the session restarts with `--resume`. `session set <session> account <name>` auto-migrates too. Claude Code may key one working directory under several project directories (the path as typed, its macOS `/private` form, its realpath); every copy of the conversation under those keys in both accounts is considered, the newest by last event wins (tie: longest), it is installed under every key in the target, each copy it replaces is backed up next to it, and a newer target copy is never overwritten. The receipt names the chosen copy; `--json` lists every candidate under `transcript`.

The TUI exposes the same two moments. The **New Session** dialog's Claude options
carry an `Account` row (`←`/`→` or `Space` to cycle, `inherit` = today's
conductor/group/env chain), so a session can be created straight onto the right
login. The **Edit Session** dialog (`Shift+P`) carries an account row for a
session that already exists; saving it asks "Switch Account?" first, then runs the same
migrate-and-resume flow as `session switch-account`, and the session card's
`[account:"…"]` badge follows. Both rows are hidden when no
`[profiles.<name>.claude].config_dir` blocks are configured.

Rows of a remote deck get the same dialog: `Shift+P` on a remote session lists
that remote's own slots, previews the switch there (`session switch-preview`)
and, once confirmed, runs the remote's own `session switch`; transcripts and
credentials never leave the remote. See
[docs/REMOTE-COMMANDS.md](../../docs/REMOTE-COMMANDS.md#switching-a-remote-sessions-account-or-harness).

### Session naming

Titles and groups answer different questions — "what is this, at a glance?" versus "why do these sessions belong together?" — and each has its own controls.

#### Stable titles

By default, agent-deck syncs a session's displayed title from the tool's own session name (Claude's `/rename`, `claude --name`, etc.), which is useful for watching a list of live agents but means a title you set can later be overwritten. Pick the control that matches how stable you need the title to be:

| You want | Do this |
| --- | --- |
| This one session keeps the title I gave it | `--title-lock` (alias `--no-title-sync`) on `agent-deck add` / `agent-deck launch`, or `agent-deck session set-title-lock <id> on` at runtime |
| No session in this installation ever gets renamed by its agent | `sync_title = false` in `config.toml` |
| Claude should receive the exact deck title at startup | supported Claude launch/restart/resume commands get `--name`; `push_title = false` opts out. A deck rename takes effect on the next start, not immediately. |
| A throwaway session where the live task description matters more than a fixed name | `agent-deck add --quick` (`-Q` short flag) — the list shows the session's current Claude task in place of the generated handle |

An explicit `-t/--title` locks the title automatically, the same as passing `--title-lock` — there's no separate opt-in needed. There's also no create-time opt-out: if you want a session with an explicit title to still pick up the agent's renames, unlock it afterward with `agent-deck session set-title-lock <id> off`. A locked title is never silently overwritten by the sync path — it only changes via an explicit rename or `session set-title-lock <id> off`.

#### Groups vs. parent linkage

Groups carry real policy — `max_concurrent` (serial vs. bounded parallelism), `default_path`, and per-group Claude account/config (see [Declarative groups](#declarative-groups) and [Per-group Claude config](#per-group-claude-config) above). Treat that policy as the test for whether a new group is warranted:

- **Don't encode dispatch relationships in a group name.** A conductor fanning out workers doesn't need `work`, `work-infra`, `work-hygiene` siblings to say "these came from the same orchestrator" — that's what parent linkage is for. Launch with `--parent <id>` (or let `agent-deck launch` auto-parent), and read the fleet back with `agent-deck session children`.
- **Create a new group when something policy-shaped differs** from the parent group — a different concurrency cap, working directory, or Claude account. If nothing enforced differs, the thing you have is a topic, not a group; carry it in the title and parent linkage instead.
- **Don't rely on titles or group names as machine keys.** Both are user-editable; a script or agent matching on either is relying on something that can change under it.

There's no automated warning or enforcement for group sprawl yet — this is a documented convention, not a gate. See [`docs/design/2026-07-26-session-identity-and-group-purpose.md`](../../docs/design/2026-07-26-session-identity-and-group-purpose.md) for the fuller design writeup (task-identity field, group `--purpose`, advisory sprawl warning) if you hit a concrete gap this section doesn't cover.

### MCP Socket Pool

Running many sessions? Socket pooling shares MCP processes across all sessions via Unix sockets, so each server runs once instead of once per session. A health check every 3 seconds restarts a crashed MCP behind a reconnecting proxy. Enable with `pool_all = true` in [config.toml](../../skills/agent-deck/references/config-reference.md).

### Search

Press `/` to fuzzy-search across all sessions. Filter by status with `!` (running), `@` (waiting), `#` (idle), `&` (error). Press `0` to clear the filter. Press `$` for the Cost Dashboard and `G` for Recall search across every conversation on this machine.

### Keyboard navigation (v1.7.60)

Two tiers of keybindings move the cursor around the session list. The global tier is unchanged from earlier versions; the `Alt+` tier (added in v1.7.60) restricts movement to the current group only. Press `?` in the TUI to see the full table in-app.

| Scope | Keys | What it does |
|---|---|---|
| **Global (flat list)** | `j` / `k` or `↓` / `↑` | Move cursor down / up through every item |
| Global | `Home` / `End` | Jump to top / bottom of list |
| Global | `G` | Open Recall search across every conversation on this machine |
| Global | `1`–`9` | Jump to Nth root group header |
| Global | `/` | Open fuzzy search across all sessions |
| **Group (current group only)** | `Alt+j` / `Alt+k` | Next / previous session in current group (skips group boundaries) |
| Group | `Alt+1`–`Alt+9` | Jump to Nth session within the current group |
| Group | `Alt+g` / `Alt+G` | First / last session in current group |
| Group | `Alt+/` | Open fuzzy search filtered to the current group's sessions |

"Current group" is derived from the cursor position: on a session it's that session's group; on a group header it's that group; on a window it's the parent session's group. On a group boundary `Alt+j` / `Alt+k` no-op rather than spilling into the next group.

### Status Detection

Smart polling detects what every agent is doing right now:

| Status | Symbol | What It Means |
|--------|--------|---------------|
| **Running** | `●` green | Agent is actively working |
| **Waiting** | `◐` yellow | Needs your input |
| **Idle** | `○` gray | Ready for commands |
| **Error** | `✕` red | Something went wrong |

Opening a waiting session marks it seen and turns it idle (gray) until the agent finishes its next turn. That counts in the TUI (attach, embedded focus, the notification bar) and in the web UI (keeping the session's terminal or chat open for a second; selecting it on another tab or moving past it does not count, and a `--read-only` server, or one with `[web] mutations_enabled = false`, never marks it).

### Notification Bar

Waiting sessions appear right in your tmux status bar. Press `Ctrl+b`, release, then press `1`–`6` to jump directly to them.

```
⚡ [1] frontend [2] api [3] backend
```

By default the session that started waiting most recently is `[1]`. To order the bar by the session you used most recently instead, like Alt+Tab, set `sort = "last_accessed"` under `[notifications]` in `config.toml` (default: `"waiting"`). Only visits through the agent-deck TUI count: attaching from its session list and jumping with the bar's `Ctrl+b` number keys. Attaching with the `agent-deck` CLI or the web UI does not change the order. `minimal = true` ignores `sort`.

### Show a session in the terminal you are reading

An agent in session A can bring session B up where you read A, and move no other terminal:

```bash
agent-deck switch B --viewer            # the terminal viewing the calling session
agent-deck switch B --viewer-of A       # the terminal viewing A
agent-deck session focus B --attach     # the same; with no viewer the TUI opens B
```

The most recently active terminal viewing A moves; with none, nothing moves (`switch` exits 4, status `no_viewer`; `session focus --attach` leaves B for the TUI to open on its next refresh). On the same tmux server the client switches like a `Ctrl+b` jump. On another server the agent-deck TUI reattaches to B itself, and a plain terminal is replaced by an attach of B. Only terminals of your own user move, and only to sessions of your profile. `session focus --attach --all-clients` keeps the old behaviour (every terminal on B's tmux server switches). Details: [docs/switch.md](../switch.md).

## Forking sessions

Press `f` to **quick-fork** the selected session, or `Shift+F` for the fork **dialog** (customize title, group, branch, and toggles). A fork inherits the parent's conversation context through each tool's native fork — supported for **Claude, OpenCode, Pi, Codex, Oh My Pi, and Antigravity** (and Codex-compatible custom tools) across the TUI, CLI (`agent-deck session fork <id>`), and Web UI.

A fork remembers the session it came from. It stays where forks go (no extra nesting level), and its row carries a small `⑂`. Its preview header reads `⑂ fork of <origin title>`, with the title looked up live, so renaming the origin updates it and a removed origin shows as `fork of (deleted)`. On a remote, the active view loads active sessions only, so an origin it has not loaded (an archived one, for example) shows by its short id; it reads `(deleted)` only when the full list, archived sessions included, lacks it. If the origin is switched to another harness, the fork follows the session that replaced it. Select a fork and its origin's row shows a highlighted `⑂`; select the origin and its forks' `⑂` lights up. Sorting, filtering and groups are unchanged. `list --json`, `session show --json` and `session fork --json` report the origin's id as `forked_from`. Sessions forked before this existed have no recorded origin.

Quick fork (`f`) is **comprehensive by default**: it creates a new git worktree + branch, carries the parent's uncommitted working-tree state, matches the parent's Docker isolation, and inherits the parent's Claude launch options. The `Shift+F` dialog opens pre-seeded from the same defaults ("comprehensive, tweak down"). Jujutsu (jj) repos are supported too — the fork materializes the parent's working state into a new jj workspace.

Tune the defaults in `$XDG_CONFIG_HOME/agent-deck/config.toml` (default `~/.config/agent-deck/config.toml`):

```toml
[fork]
inherit_from_parent = false   # true => mirror the parent and ignore the keys below
worktree            = true    # create a new worktree + branch for the fork
with_state          = true    # carry the parent's uncommitted changes into the fork
with_ignored        = false   # also copy gitignored files (implies with_state) — opt-in
docker              = "auto"  # "auto" = match parent | "on" = always | "off" = never
branch_prefix       = "fork/" # auto branch name = <branch_prefix><sanitized-title>
```

- Unset keys default to the values shown above. The `[fork]` section is **independent** of `[worktree].default_enabled` / `[docker].default_enabled` (those govern non-fork session creation).
- `docker = "auto"` forks into a fresh container only when the parent is already sandboxed.
- `branch_prefix` applies to both quick fork and the dialog's suggested branch name.
- `with_ignored` is **off by default** (since v1.9.54): the gitignored tree is unbounded (`node_modules`, datasets, virtual envs) and can carry secrets (`.env`), and copying it silently can block the fork on heavy repos. Opt in globally here, or per fork in the `Shift+F` dialog.

> **Web/API fork** (`POST /api/sessions/{id}/fork`) is plain tool-native fork — it does **not** apply `[fork]` worktree/state/Docker defaults (those are TUI quick-fork/dialog scope).
> **Codex** forking requires a codex CLI with `codex fork <session-id>` support.

## Archive Sessions

Done with a session but not ready to delete it? Archive it. Archiving stops the tmux process and hides the session from the default list — the conversation, metadata, worktree, and parent linkage are all preserved.

- `A` archives the selected session; `Shift+U` restores it to the active list **without** auto-starting the process
- `R` on an archived session restores it to the active list and restarts its process
- `^` filters the TUI to archived sessions; the web UI has a dedicated **Archived** tab
- Search and filters work across archived sessions
- Deleting (`d`) is the destructive cousin — it removes the session from the registry (`Ctrl+Z` undoes recent deletes while the TUI stays open; the web UI gives 30 seconds)

![Session lifecycle: create → run → stop, with archive/unarchive, fork, and worktree branches](../../docs/diagrams/session-lifecycle.svg)

## Socket Isolation (v1.7.50+)

Run agent-deck on its own tmux server so it never touches your interactive tmux's config, bindings, or sessions. Opt-in via a single config line:

```toml
# $XDG_CONFIG_HOME/agent-deck/config.toml
# default ~/.config/agent-deck/config.toml
[tmux]
socket_name = "agent-deck"
```

With this set, every agent-deck session is spawned as `tmux -L agent-deck …` — a fully isolated tmux server whose socket lives at `$TMUX_TMPDIR/tmux-<uid>/agent-deck` (or `/tmp/tmux-<uid>/agent-deck` when `TMUX_TMPDIR` is unset, the standard tmux fallback). Your regular tmux server at `default` is never touched.

**What this buys you:**
- `[tmux].inject_status_line`, bind-key, and global `set-option` mutations stay on the agent-deck server. Your personal status bar, plugins, and theme are untouched.
- A stray `tmux kill-server` in your shell cannot take agent-deck's managed sessions down with it.
- `tmux -L agent-deck ls` from the shell shows exactly agent-deck's sessions — no mixing with your own work sessions.
- Fixes [#276](https://github.com/asheshgoplani/agent-deck/issues/276) and [#687](https://github.com/asheshgoplani/agent-deck/issues/687) at the root, not via per-option sentinels.

**Default behavior unchanged.** Leave `socket_name` unset (the default) and agent-deck behaves exactly like v1.7.46: it uses your default tmux server. This is a pure opt-in.

**What socket isolation does not cover.** `socket_name` isolates agent-deck from *other* tmux servers on the host — a `tmux kill-server` in your shell, a stray `set-option -g` from your personal config, or an interactive session competing for the same socket. It does **not** harden agent-deck's own tmux server against bugs inside tmux itself. If agent-deck's internal session churn trips a tmux bug (for example, a control-mode race in older tmux builds), that failure happens on the isolated socket just as it would on the default one. The isolation boundary is "other tmux instances," not "all possible tmux crashes." Keep your tmux up to date alongside agent-deck.

**Per-session override.** The `agent-deck add` and `agent-deck launch` commands both accept `--tmux-socket <name>` to override the installation-wide default for one session:

```bash
# One-off isolated session even though config says otherwise
agent-deck add --tmux-socket experiment -c claude .
agent-deck launch --tmux-socket experiment -c claude -m "Try the risky thing"
```

Precedence at session creation: `--tmux-socket` flag > `[tmux].socket_name` > empty.

**Immutable after creation.** Each session captures its socket name in SQLite at creation time. Changing `socket_name` in config later does **not** migrate existing sessions — they stay on the socket they were created on, so restart/revive cycles keep reaching the right tmux server. This is deliberate: mixing sockets mid-life would strand sessions on an unreachable server.

**Migrating existing sessions.** There's no `migrate-socket` subcommand in this release. To move an existing session onto an isolated socket:

1. Set `[tmux].socket_name = "agent-deck"` in your config.
2. Stop the session (`agent-deck session stop <name>`) — this kills the tmux pane on the old server.
3. Restart it (`agent-deck session start <name>`) — agent-deck will see TmuxSocketName=`""` on the stored Instance, spawn a fresh pane on the old server, and keep it there. To force it onto the new socket, edit the effective profile database (`~/.local/share/agent-deck/<profile>/state.db` for new users, or `~/.agent-deck/<profile>/state.db` for legacy profiles):
   ```sql
   UPDATE instances SET tmux_socket_name = 'agent-deck' WHERE id = '<session-id>';
   ```
   then restart agent-deck. Subsequent starts will spawn on `tmux -L agent-deck`.
4. Easier: delete the old session with `agent-deck rm <name>` and re-create it with `agent-deck add` — the new row picks up the config-wide default.

**`TMUX_TMPDIR` is honored.** Socket path resolution follows tmux's standard rules: if you set `TMUX_TMPDIR=/custom/dir`, agent-deck's socket lives at `/custom/dir/tmux-<uid>/agent-deck`. No extra config needed.

## Running a separate deck with AGENT_DECK_HOME

Set `AGENT_DECK_HOME` to an absolute path to run a second deck that shares nothing with your usual one:

```bash
AGENT_DECK_HOME=$HOME/decks/work agent-deck
```

That one directory holds all of the deck's config, data and cache in a flat layout: `config.toml`, `profiles/<profile>/state.db`, `hooks/`, logs and caches side by side. The XDG dirs and `~/.agent-deck` are not read, and `migrate-paths` has nothing to do. Profiles (`-p`, `AGENTDECK_PROFILE`) work as usual inside it. An empty or relative value is ignored: agent-deck then behaves exactly as if the variable were unset.

**Home checks.** Every command, including `--help` and `uninstall`, creates a missing home with mode `0700` (and any missing parents), after its existing parents pass the checks below. When the path goes through a symlink, the folder the home would be created in (where the link really points) is checked first too, so a home that would be refused is never created. agent-deck never changes the mode of an existing home: a `0750` home stays `0750`. Before using the home, agent-deck checks that:

- it is a directory owned by you, and neither group nor others can write to it;
- every existing parent directory is owned by you or root, and none can be written by group or others unless it is owned by root and sticky (like `/tmp`);
- an existing `config.toml` in it is a regular file owned by you that neither group nor others can write;
- the path holds no control character (newline, tab, escape and so on).

Group write is always refused, whatever the group. agent-deck does not look up who is in your group: a group's members can come from `/etc/group`, from other `nsswitch.conf` sources (`systemd`, `sss`, `ldap` and so on), from systemd userdb records, from PAM, or from a group password, and no file agent-deck can read proves that nobody else is in it. So a home made with `mkdir` under umask `002` (`0775`), or a `config.toml` saved as `0664`, is refused. A sticky parent you own (`chmod 1777`) is refused too; the sticky bit is trusted only on root-owned directories such as `/tmp`.

The fix is one command, and the error prints it with the exact paths: `chmod g-w <path>` (or `chmod go-w <path>` when others can write too). When several parents are writable, the error names them all in that one command. Homes agent-deck creates itself are `0700` (and `config.toml` is written `0600`), so on Linux this only affects folders you made yourself: the home, or a parent on the way to it. On macOS an ACL inherited from a parent can still let another account write a folder agent-deck creates `0700` (see below).

ACLs count as write access too:

- **POSIX ACLs** (`setfacl`): an entry that lets another user or group write shows in the mode's group bits (they hold the ACL mask), so it is refused as group write. `chmod g-w` clears the mask, which also takes write away from every such entry. A default ACL on a parent (`setfacl -d`) is inherited by a folder you make with `mkdir`, so that folder is refused; a home agent-deck creates is still `0700` with an empty mask, so nobody else can write it.
- **NFSv4 ACLs** do not show in the mode bits. On Linux, agent-deck reads them (`system.nfs4_acl` on an NFS mount, `system.nfs4_acl_xdr` on OpenZFS) and refuses an object whose ACL lets anyone but its owner write it, or whose ACL it cannot read. Remove the entry with `nfs4_setfacl -x`.
- **macOS ACLs** (`chmod +a`, Finder's "Sharing & Permissions", File Sharing) do not show in the mode bits, and an inheritable entry on a parent is copied onto a folder or file created under it, whatever its mode. agent-deck reads them on the home, its `config.toml` and every parent, and refuses an object whose ACL has an allow entry that grants any write right (write, append, add_file, add_subdirectory, delete_child, delete, writeattr, writeextattr, writesecurity, chown), inherited or not, or whose ACL it cannot read. An entry naming you is refused too: agent-deck cannot tell it from another account's without cgo, and it adds nothing your mode does not already give you. Deny entries, such as the `everyone deny delete` macOS puts on your home folder, are fine. The error prints the fix, `chmod -N <path>`, which removes every ACL entry of that path (`ls -led <path>` lists them first).
- **BSD ACLs** (NFSv4 ACLs on FreeBSD ZFS or UFS) are not read: the BSDs are not release targets and agent-deck has no test machine for them. On a BSD, check a shared parent yourself with `getfacl` before pointing `AGENT_DECK_HOME` under it.

Symlinks are followed one hop at a time, and the directory holding each link is checked like any other parent. So is every folder a link's target walks through and leaves again with `..` (`../shared/sub/../../real/deck` walks through `shared`).

If any check fails, agent-deck exits with an error that names the problem. It never falls back to the default directories or to a temp directory. On non-Unix platforms such as Windows, the override is rejected.

**Its own tmux server.** A custom deck runs its sessions on its own tmux socket by default, `agent-deck-home-<digest>`, where `<digest>` is 16 hex digits derived from the home path. Your default deck and a custom deck therefore never share a tmux server. Set `[tmux] socket_name` in `$AGENT_DECK_HOME/config.toml` to choose the name yourself. A `[tmux.binaries]` entry for the dedicated socket uses that name as its key. Sessions the deck created before it had its own socket keep the socket they were made on; move one with `agent-deck session set <id> tmux-socket <name>` while it is stopped. If you point a custom deck at a socket it shares with another deck, its tmux must pass the home per pane (`-e`: tmux 3.2 for new sessions, 3.0 for respawn and new windows); with an older tmux agent-deck refuses the launch instead of letting the pane inherit the other deck's home.

**Sessions and hooks.** Every pane the deck creates gets `AGENT_DECK_HOME` when the session is created, respawned or given a new window, so agents and their hooks use the same home. A tool's `env` setting or restart env cannot override it. Files sourced into the pane cannot change it either: `[shell] env_files`, `[shell] init_script`, a tool `env_file` and a conductor env file are sourced first, then agent-deck exports `AGENT_DECK_HOME` again as the active home. A process in the pane runs as you, so if it changes its own environment that is within your trust boundary and out of scope. An `--ssh` session's command runs on the remote host, so it does not get this machine's `AGENT_DECK_HOME`: agent-deck on the remote uses that host's own home (its default deck, or an `AGENT_DECK_HOME` set there). Docker sandbox containers do not receive the variable.

**Per-home state.** Caches (voice, capture frames) live in the home. The hosted dashboard of a custom deck runs on its own tmux socket (`agent-deck-ui-agent-deck-home-<digest>`), and agent-deck checks that a running dashboard belongs to this home and profile before it reattaches.

**Default deck only.** Host-wide services have one unit or label per user and belong to the default deck: the conductor bridge, heartbeat and notifier units, the orders daemon, the notify daemon, the update timer and service healing. From a custom home, the commands that install, change or remove them (`conductor setup`, `conductor teardown`, `conductor migrate-dir`, `orders install`, `orders uninstall`, `update --install-timer`, `update --uninstall-timer`) stop with an error. The automatic steps (`update --ensure-timer`, service healing, the notify daemon restarting itself after an upgrade) are skipped. Run them from a shell without `AGENT_DECK_HOME`. `conductor status` and `list` do not report the heartbeat daemon as stale there, since the fix (`conductor setup`) is refused.

On macOS, `agent-deck update` from a custom home still re-registers the `com.agentdeck.*` launch agents that run the binary it just replaced, because launchd refuses them until they are re-registered. This writes no plist and uses nothing from the custom home: it boots out and bootstraps the plists already in `~/Library/LaunchAgents`. If an agent cannot be re-registered right away, it is recorded in the default deck's cache (`launchd-rebootstrap-pending.json` under `~/.cache/agent-deck` or `$XDG_CACHE_HOME/agent-deck`), never in the custom home. The next update from any deck retries it, and `update --check` lists it.

**Uninstall.** With the variable set, `agent-deck uninstall` removes nothing inside the home or the home itself, with or without `-y` or `--keep-data`. A folder of yours can share a name with one of agent-deck's (`skills/`, `agents/`, `logs/`), so uninstall does not guess. It lists the agent-deck entries it recognizes in the home, with their full paths, for you to remove by hand, and says the home and its other files were not touched. It still removes the binary, the Homebrew package and the tmux config block as usual. It does not touch the default deck either: it lists the default deck's config, data and cache directories that exist, and says to run `agent-deck uninstall` without `AGENT_DECK_HOME` to remove them.

**Diagnostics.** While the variable is set to an absolute path, `agent-deck --help` lists it and shows a `Home:` line, and `agent-deck doctor` prints a `Home:` line (`agent_deck_home` in `--json`). Without it, or with a relative value, their output is unchanged. While it is set, paths printed from it are shown quoted if they hold a non-printable character.

## Feedback

Found a bug or have an idea? Send feedback without leaving your terminal. Press `Ctrl+E` in the TUI to open the FeedbackDialog, or run `agent-deck feedback` from the shell to submit a rating and a short note.

Each rating opens its own public GitHub Discussion in the [Feedback category](https://github.com/asheshgoplani/agent-deck/discussions/categories/feedback), titled like `Feedback: v1.16.44 | 4/5 | linux`, so replies reach you and whoever joins your thread, not everyone who ever left feedback. Until the Feedback category exists the thread opens in the General category instead. Feedback is never posted as a comment on the old shared [Feedback Hub](https://github.com/asheshgoplani/agent-deck/discussions/600), where every comment e-mailed everyone subscribed there; releases up to v1.16.44 still post there until they update. While you type a comment the dialog says it is public, and before anything is sent it shows the exact text. Both surfaces post with `gh api graphql` under your local GitHub authentication — no telemetry, no third-party services.

GitHub e-mails you when someone replies. Answer on the discussion page rather than by replying to that e-mail: GitHub only strips a signature that starts with a `-- ` line, so a reply by e-mail can publish the rest of your signature.

- Press `Ctrl+E` from the main TUI to open the dialog
- Or run `agent-deck feedback` from the CLI (rating 1-5)
- **Nothing is sent until you explicitly type `y` at the confirmation prompt.** Before the prompt, the CLI shows (1) the public URL the comment will land on, (2) that it posts via the `gh` CLI using your account, (3) your GitHub username as it will appear, and (4) the exact body that will be posted. Default answer is **N** — pressing Enter declines.
- If `gh` fails (auth required, not installed, network), the CLI prints an error and exits non-zero. No clipboard or browser fallback is triggered on the CLI path.

### Report a bug or an idea

`agent-deck feedback bug` and `agent-deck feedback idea` turn a report into a GitHub issue on this repo, laid out like the bug and feature forms, so it can be filed in under a minute without leaving the terminal:

```bash
agent-deck feedback bug                       # asks what happened, what you expected, steps
agent-deck feedback bug --dry-run \
  --title "Typed letters doubled in a session" \
  --what "each key I type shows up twice" \
  --expected "each key once" --steps "1. open a session 2. type abc"
agent-deck feedback idea --title "Report a problem from the menu bar"
```

- A bug report carries the agent-deck version, OS, arch, terminal and the last lines of the agent-deck debug log. Paths under your home become `~`; tokens (also bare vendor keys such as GitLab, Hugging Face, Stripe, Shopify and SendGrid ones), key=value secrets, emails, hostnames and IP addresses are replaced with `<token>`, `<email>`, `<host>`, `<ip>`. Host names from agent-deck's `[remotes]` and your ssh config are replaced wherever a host goes (`ssh x`, `x:/path`, `lookup x`), and as plain words (also next to a dot, as in `x.sock`) only when they are distinctive (a `-`, `.` or digit, or 6+ letters, and not a common word such as `dev` or `mac`); a letters-only ssh `Host` alias that points at another `HostName` (`Host backup office`) is replaced only where a host goes. Logins of `[remotes]` and ssh-config `User` values are replaced as plain words too, except shared ones such as `git` or `root`, which are replaced only in `user@host` and `ssh -l`. Commit shas, sha256 digests and test names stay readable. What you type is scrubbed the same way.
- The issue body stays under 60000 bytes, so every preview can be sent: a very long field is cut and ends with `… (trimmed)`, and the log keeps its newest lines.
- **You see the full issue text before anything is sent**, and it is filed only when you answer `y` (default N). `--dry-run` prints the exact issue and sends nothing.
- With `gh` installed and logged in it files with `gh issue create` under your account. Otherwise your browser opens a prefilled new-issue page (the URL stays under 8000 characters; the log is trimmed first) and you press Submit there. `--no-open` prints that URL instead.
- In the TUI, press `Z` on the main screen (rebind with `[hotkeys].report_problem`). Pick bug or idea, fill in what happened, what you expected and optional steps, then press `Ctrl+P` (or Enter on the last field) to see the full issue. `y` files it the same way as the CLI; `e` goes back to edit; `Esc` cancels before `y` and nothing is sent. Once sending has started it cannot be cancelled (gh may already have filed it), so the dialog waits for the result.
- `--json` is for apps (the Mac app uses it): it never prompts, `--dry-run --json` returns the issue and the prefilled URL, and sending also needs `--yes`. To send exactly what was shown, pipe that JSON back: `agent-deck feedback bug --yes --json --issue -` (or `--issue FILE`) files its `title`, `labels` and `body` as they are, with no rebuild and no new log read. The handed-back issue is scrubbed again, must keep the form's sections and a title of at most 256 characters, and with `--yes` anything the scrubber would change is refused, so only a real preview goes through; `--issue` cannot be combined with `--surface` or the text flags. Errors come back as `error_code` (`invalid_input`, `confirm_required`, `gh_failed`, `browser_failed`).
- When the browser fallback has to trim the text to fit the URL (`url_trimmed: true`), every preview says so before you confirm.

**Feedback prompt frequency** (v1.7.41+): the TUI's auto-prompt is paced so brand-new users aren't asked on their first few launches. The first prompt appears only after **7 launches or 3 days** of use, whichever comes later. If you dismiss it, agent-deck waits **14 days** before asking again. You'll see at most **3 prompts per version**, and pressing `n` at any step opts you out permanently — use `agent-deck feedback` or `Ctrl+E` to re-enable on demand. Opt-out always wins over every pacing gate.

## Usage telemetry (opt-in, off by default)

Anonymous usage data (tools and features used, session counts and lengths, active hours, error types, version and OS; never prompts, paths, titles or names) is shared with the maintainer via PostHog EU **only after you say yes** to the one-time TUI question; `agent-deck telemetry preview` shows exactly what would be sent, and `agent-deck telemetry off` or `DO_NOT_TRACK=1` turns it off. Details and the full field list: [TELEMETRY.md](../../TELEMETRY.md). A separate `install.tick` uses a fresh daily nonce to count reporting installs, checked by the interactive TUI after the consent day; retries reuse that nonce. Owner installs suppress it with `[telemetry] owner = true` or `AGENTDECK_TELEMETRY_OWNER=1`. Status and TUI Settings show the last acknowledged tick day. Schema 3 asks existing opt-ins to accept the updated disclosure; schema-2 refusals remain final.

The website counts page views with PostHog EU, cookieless (in-memory only) and not at all when your browser sends Do Not Track or Global Privacy Control; see [TELEMETRY.md](../../TELEMETRY.md#website).

```bash
agent-deck telemetry status      # on/off, why, and what is waiting in the local spool
agent-deck telemetry preview     # the exact request bodies the next upload would send
agent-deck telemetry off         # off; install id, spool and counters deleted
```
