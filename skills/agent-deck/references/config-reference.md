# Configuration Reference

All options for `$XDG_CONFIG_HOME/agent-deck/config.toml` (default `~/.config/agent-deck/config.toml`; legacy `~/.agent-deck/config.toml` still honored).

## Table of Contents

- [Top-Level](#top-level)
- [[shell] Section](#shell-section)
- [[claude] Section](#claude-section)
- [Per-group / per-conductor Claude overrides](#per-group--per-conductor-claude-overrides)
- [[group_defaults] Section](#group_defaults-section)
- [[gemini] Section](#gemini-section)
- [[antigravity] Section](#antigravity-section)
- [[kimi] Section](#kimi-section)
- [[opencode] Section](#opencode-section)
- [[codex] Section](#codex-section)
- [[models] Section](#models-section)
- [[copilot] Section](#copilot-section)
- [[cursor] Section](#cursor-section)
- [[deepseek] Section](#deepseek-section)
- [[hermes] Section](#hermes-section)
- [[muse] Section](#muse-section)
- [[docker] Section](#docker-section)
- [[worktree] Section](#worktree-section)
- [[fork] Section](#fork-section)
- [[conductor] Section](#conductor-section)
- [[launch] Section](#launch-section)
- [[logs] Section](#logs-section)
- [[updates] Section](#updates-section)
- [[sessions] Section](#sessions-section)
- [[instances] Section](#instances-section)
- [[interval_hooks.*] Section](#interval_hooks-section)
- [[display] Section](#display-section)
- [[preview] Section](#preview-section)
- [[terminal] Section](#terminal-section)
- [[ui] Section](#ui-section)
  - [[ui.remote_preview] Section](#uiremote_preview-section)
  - [[ui.header] Section](#uiheader-section)
- [[security] Section](#security-section)
- [[secrets] Section](#secrets-section)
- [[global_search] Section](#global_search-section)
- [[recall] Section](#recall-section)
- [[notifications] Section](#notifications-section)
- [[inbox] Section](#inbox-section)
- [[comms] Section](#comms-section)
- [[send] Section](#send-section)
- [[costs.budgets] and [costs.run_budget]](#costsbudgets-and-costsrun_budget)
- [[remotes.<name>] Talkback](#remotesname-talkback)
- [[providers.<name>] Sandbox providers](#providersname-sandbox-providers)
- [[sandbox] Section](#sandbox-section)
- [[health] Section](#health-section)
- [[observability] Section](#observability-section)
- [[status] Section](#status-section)
- [[performance] Section](#performance-section)
- [[core] Section](#core-section)
- [[macapp] Section](#macapp-section)
- [[voice] Section](#voice-section)
- [[browser] Section](#browser-section)
- [[ask] Section](#ask-section)
- [[feedback] Section](#feedback-section)
- [[tmux] Section](#tmux-section)
- [Skills Registry (Outside config.toml)](#skills-registry-outside-configtoml)
- [[mcp_pool] Section](#mcp_pool-section)
- [[mcps.*] Section](#mcps-section)
- [[tools.*] Section](#tools-section)
- [Path Resolution](#path-resolution)
- [Deprecated Keys](#deprecated-keys)
- [Data Locations](#data-locations)

## Top-Level

```toml
default_tool   = "claude"   # Pre-selected tool when creating sessions
default_path   = ""         # Fallback project directory for add/launch without a path
sync_title     = true       # Let agents rename sessions from their session-name
push_title     = true       # Use the exact deck title at supported Claude startup
group_sort     = "creation" # within-group order: "creation" (default), "attention", "started", "actionable" or "alphabetical"
send_transport = "tmux"     # `session send` delivery: "tmux" (default) or "auto" (socket)
theme          = "dark"     # "dark" (default), "light" or "system"
```

| Key | Type | Default | Description |
| --- | --- | --- | --- |
| `default_tool` | string | `"claude"` | Pre-selected tool when creating sessions. |
| `default_path` | string | `""` | Fallback project directory for `add` and `launch` when no path argument is given (#1303). Resolution chain: explicit path arg (including `.`, which always means the current directory) → target group's `default_path` (DB-resident, set via `group update` or the TUI) → this key → the group's most recent session path → cwd. Supports `~` and `$VAR` expansion; silently skipped if the directory doesn't exist. |
| `sync_title` | bool | `true` | When `true`, agent-deck overwrites a session's title with the agent's own session-name (e.g. Claude's `--name` / `/rename`, issues #572/#697). Set `false` to keep the title you gave the session — globally, for every tool. A title you supply explicitly is already exempt: `add -t`, `launch -t`, the TUI New Session dialog, an explicit fork title, and `rename` all lock the title on creation (#1615/#1715), so only auto-derived folder-name titles follow the agent. The per-session title-lock (`agent-deck session set-title-lock <id> on|off`) remains as a finer-grained override. Also toggleable in the TUI Settings panel (`S`) under **SESSIONS**. |
| `push_title` | bool | `true` | Pass the exact deck title as `--name <title>` on supported Claude start/restart/resume commands. Case, punctuation, Unicode and long names are preserved; invalid UTF-8, control/bidirectional-control characters and line separators omit the default. An explicit `--name`/`-n` override wins. Missing settings default to enabled; configuration read/parse errors disable automatic naming. A deck rename applies on the next supported startup. No running prompt receives input. |
| `group_sort` | string | `"creation"` | Order of sessions within a group. `"creation"` (default) keeps the order sessions were created in, and respects the `K`/`J` manual reorder. `"actionable"` restores the issue #857 sort that surfaces the most recently actionable sessions (error → waiting → running → idle → stopped, then recency) to the top of each group. `"alphabetical"` (#2451) orders sessions A→Z by title, case-insensitively; sessions whose titles match ignoring case keep their creation order. `"attention"` puts error → waiting → idle → running → stopped first and, within each tier, the session that has waited longest on top, so a session waiting four hours outranks one waiting two. `"started"` orders by creation time, newest first. `"attention"` and `"actionable"` hold display order for 30 seconds between status updates. Only manual mode allows `K`/`J` reordering, including for remote rows. Any other value falls back to `"creation"`. The setting orders the TUI and the web UI, and remote hosts' rows follow the same mode (in `"creation"` they keep the remote's own listing order and the `K`/`J` remote arrangement); `agent-deck list` prints sessions in storage order and does not apply it. Pin and Maestro rows are unaffected by the order key: pins still win. The TUI's own sort key (`alt+s`, `[hotkeys].sort_order`) overrides this per machine and is remembered in `ui_state`, so pressing it never rewrites this file. Cycling back to the configured mode clears the override. A context-window-usage sort is not offered: it is not carried per row in `list --json` and would need a cached transcript read, and an additive wire field for remote rows. |
| `send_transport` | string | `"tmux"` | How `agent-deck session send` delivers to a Claude-compatible target (discussion #2089). `"tmux"` (default) is the historical keystroke path. `"auto"` opts in to Claude Code's own messaging socket when the target has one — a live process, `peerProtocol == 1`, a readable socket path, and a session record whose pid is in the target pane's process tree — and falls back to tmux keystrokes on anything that fails a check *before* a byte is written (dead pid, stale record, no socket, old protocol, ambiguous or out-of-tree record, etc). Once a write to the socket starts, it is never retried on tmux, even on failure, to avoid double delivery. Claude's own inbox sends no in-band acknowledgement or refusal on any path, so a socket send reports `delivery: "queued_socket"` with `submitted: false` and `acknowledged: false`: the bytes were written, and nothing confirms the target accepted them. With `--wait`, a socket send returns immediately with exit 0 and no output when the target cannot be shown to be idle: `wait_outcome: "unverified_busy_target"` when a pre-write probe (the same hook-driven status `--defer-if-busy` holds on) confirmed the target was mid-turn, and `wait_outcome: "unverified_busy_probe_failed"` when no status could be read at all. The write does not interrupt a running turn, so the next completion belongs to that turn and cannot be attributed to this message. When the probe reads idle, `--wait` runs normally and prints output, but tags it `wait_outcome: "observed_not_correlated"` and `verified: false`: the probe narrows the window rather than closing it, so a turn that started between the idle probe and the write would be reported the same way. Only an in-band receipt keyed to the message id could close that, and Claude's inbox provides none, so no socket `--wait` claims correlation (`verified: false` on all three outcomes). A tmux `--wait` carries neither key, because its submit verification is a real pane-observed signal for the message it just typed. `--stream` is NOT gated this way — on a busy target it will emit the running turn's events as if they were this message's; gating it is a follow-up, out of scope here. A message that is a bare slash command (starts with `/`) always routes to tmux, because the socket path sets `skipSlashCommands`, and Claude would otherwise render e.g. `/compact` as literal text instead of running it. Any unrecognized value (a typo'd `"AUTO"`) falls back to `"tmux"` with a one-line warning. `"auto"` also covers the inbox wakes agent-deck types into a Claude session (a conductor, `[inbox] wake_parents`, kickoff replies; #3389) and its unattended sends (the conductor heartbeat, from the script or the bridge, and standing orders): such a send goes over the socket when one resolves, where it joins Claude's own queue and never reaches the input box or a dialog, and is typed, guarded by `--require-input-prompt`, only otherwise. A `--require-input-prompt` send anyone else runs always takes tmux. |
| `theme` | string | `"dark"` | Color scheme: `"dark"`, `"light"`, or `"system"` (follows `COLORFGBG`, then the OS appearance). Any other value falls back to `"dark"`. |
| `theme_colors` | table of tables | none | Per-color overrides, one `[theme_colors.<theme>]` table per resolved theme (`dark` or `light`), applied on top of the built-in palette at startup, on a settings-panel save, and when the `"system"` theme switches between dark and light. A hand edit of `config.toml` takes effect after one of those or a restart. Keys: `bg`, `surface`, `border`, `text`, `text_dim`, `accent`, `purple`, `cyan`, `green`, `yellow`, `orange`, `red`, `comment`, plus `brand_running`, `brand_waiting` and `brand_idle` for the three dots of the agent-deck mark. Values must be quoted `#rrggbb` strings; unknown keys and malformed strings are skipped and logged as `theme_color_ignored` in the debug log, but a bare number or boolean (`text = 5`) is a TOML type error that stops config.toml from loading. Other TUI colors derive from these: input fields and floating menus sit one step off `surface` toward `text` once `surface` is set, placeholders and secondary text use `text_dim`, pager header and footer bars use `accent` and `surface`, and status badges use `red`, `green` and `yellow`. Preview output gets its dark ANSI backgrounds remapped whenever the effective `bg` is light, so a light palette works under either theme key. |
| `hotkeys` | table of strings | `{}` | Overrides TUI shortcuts: action name = key binding (e.g. `delete = "backspace"`); `""` unbinds the action. `switch_session` and `switch_harness` (aliases `handoff`, `context_handoff`, `switch_context`) are opt-in in-attach/embedded `ctrl+<letter>` chords, unbound by default; `switch_harness` opens Edit Session/harness switching for the focused session (never from the overview), also accepts `ctrl+]`, yields to detach and `switch_session` on collision, and ignores `ctrl+g`, `ctrl+i`, `ctrl+m` and `ctrl+q`. |

```
[theme_colors.dark]
text  = "#f0f0f0"   # neutral session titles instead of the blue-tinted default
green = "#85ff00"
```

### Startup naming boundaries

Claude Code 2.1.261 documents `-n, --name <name>` in its installed CLI help. The normal Claude command builder, including configured Claude command aliases that forward the same arguments, passes the name to the same startup process as its conversation ID and account environment. Forks receive the child's title. Existing account and worker-scratch selection remains in the startup builder; naming does not consult any account's session registry.

A one-word Claude wrapper selected by `-c` (a single absolute executable path whose file name contains `claude`) also receives the startup name. Automatic names are omitted for other agents, other per-session custom commands, unbound continue/resume-picker modes, and extra arguments that override conversation selection. Custom commands and older Claude versions must support their own explicit naming arguments; agent-deck does not probe or emulate them through a running prompt. Configure `push_title = false` for a Claude version without `--name` support. Configured aliases must forward Claude's documented arguments and preserve their intended account selection.

Safe live rename remains a separate deliverable requiring an agent-side acknowledgement protocol. This startup behavior does not establish full naming parity or resolve every concern in #2088; that issue remains open. Existing inbound title reconciliation is unchanged.

## [shell] Section

Shell environment configuration applied to all sessions.

```toml
[shell]
env_files = ["~/.agent-deck.env", ".env"]   # .env files to source for ALL sessions
init_script = "~/.agent-deck/init.sh"       # Script or command to run before each session
ignore_missing_env_files = true             # Skip missing .env files with a warning (default: true)
exit_to_shell = false                       # Drop to an interactive shell when an agent exits (default: false)
launch_shell = false                        # Wrap commands with interactive shell startup to inherit env vars (default: false)
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `env_files` | array of strings | `[]` | List of .env files to source for ALL sessions, in order. Later files override earlier ones. See [Path Resolution](#path-resolution). |
| `init_script` | string | `""` | Shell script or inline command to run before each session. Useful for direnv, nvm, pyenv, etc. File paths (starting with `/`, `~/`, `./`, `../`) are sourced; anything else is treated as an inline command. Both `env_files` and `init_script` are bash syntax, as panes run under bash. |
| `ignore_missing_env_files` | bool | `true` | When `true`, a missing .env file is skipped with a one-line warning in the pane and every other env layer is still applied. When `false`, sessions will error if an env file doesn't exist. |
| `exit_to_shell` | bool | `false` | When `true`, exiting a built-in agent (e.g. `/exit` from Claude Code) drops the pane back to an interactive shell at the same cwd instead of dying / auto-restarting. Lets you do shell-only work (`aws-vault exec`, `direnv`) then `claude --resume` the same session. Opt-in; the session id is preserved so resume targets the same conversation. Per-session override via the session record. Does not apply to conductor sessions. Excludes sandboxed and SSH sessions: over ssh the session ends with its agent, and start warns about it. Issue #1161. |
| `launch_shell` | bool | `false` | When `true`, wraps agent spawn commands with an interactive shell startup (`$SHELL -il -c '<command>'`; bash also sources `~/.bashrc`) so that environment variables from `~/.zshrc`, `~/.bashrc`, etc. are available to the agent process. With fish, csh or tcsh, the shell runs its startup files and hands the launch to bash. Write `init_script` and `env_files` in bash syntax. BSD csh reads only its rc file. This helps when agents launched from the TUI do not inherit the interactive shell's environment. For the most reliable cross-platform behavior, prefer putting shared variables in `~/.agent-deck.env` via `env_files`. Opt-in; the default OFF preserves direct spawn behavior. Per-session override via the session record. Excludes sandboxed and SSH sessions. Issue #1218. |

### Sourcing order

Environment sources are applied in this order (later overrides earlier):

1. Global `[shell].env_files` (in order)
2. `[shell].init_script`
3. Tool-specific `env_file` (`[claude].env_file`, `[gemini].env_file`, `[tools.X].env_file` — for Claude, the group/conductor `env_file` overrides the global one; see [Per-group / per-conductor Claude overrides](#per-group--per-conductor-claude-overrides))
4. Per-group / per-conductor inline env (`[groups.X.claude].env`, `[conductors.X.claude].env`) — exported after the env_file source, so an inline key wins over the same key from the file
5. Inline env vars from `[tools.X].env` (highest priority)

A configured `env_file` that does not exist at spawn prints an
`agent-deck: warning: env_file not found: <path>` line in the session pane
(and a debug-log warning) instead of being silently skipped. A config.toml
that fails to parse is also surfaced in the pane at spawn — in that state
every override is inactive and sessions launch on defaults.

## [claude] Section

Claude Code integration settings.

```toml
[claude]
config_dir = "~/.claude"           # Path to Claude config directory
default_account = "work"           # Account slot new sessions start on ("" = inherit)
dangerous_mode = true              # Enable --dangerously-skip-permissions
auto_mode = false                  # Enable --permission-mode auto (classifier-based)
allow_dangerous_mode = false       # Enable --allow-dangerously-skip-permissions
use_chrome = false                 # Enable --chrome
use_teammate_mode = false          # Enable --teammate-mode tmux
vim_mode = false                   # Force insert mode before each send (Claude Code "editorMode": "vim")
extra_args = ["--agent", "reviewer"] # Extra Claude CLI flags
env_file = "~/.claude.env"         # .env file specific to Claude sessions

[profiles.work.claude]
config_dir = "~/.claude-team"      # Optional override for profile "work"
prompt_suggestions = "on"          # Optional override of [launch].prompt_suggestions for profile "work"
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `config_dir` | string | `~/.claude` | Claude config directory. Override with `CLAUDE_CONFIG_DIR` env. |
| `default_model` | string | `""` | Model preselected for new Claude sessions (e.g. `"opus"` or a full model id). Empty leaves the model unset and Claude Code uses its own default. Mirrors `default_model` in `[gemini]`, `[opencode]` and `[copilot]`. |
| `profiles.<name>.claude.config_dir` | string | none | Profile-specific Claude config directory. Takes precedence over `[claude].config_dir` when that profile is active. |
| `default_account` | string | `""` | Set `auto` to choose the least used available account by the higher of its cached 5-hour and 7-day usage percentages. Both windows must be current, with a reading at most 30 minutes old. On macOS an existing slot directory suffices and the Keychain is never queried. Other platforms require a nonempty credentials file. Ties follow file order. Slots with no readings, an active block or an exhausted window are skipped. If none qualify, the usual login fallback applies and the account note explains the choice. A slot literally named `auto` keeps its fixed meaning. Otherwise choose a named account slot (a `[profiles.<name>.claude]` block with a `config_dir`) that new Claude sessions start on when none is picked. The New Session dialog preselects it (its pill reads `<slot> (default)`; `←`/`→` still reaches `inherit` and every slot, and a one-off pick is not remembered), and `add` / `launch` without `--account` or `AGENTDECK_ACCOUNT` use it. It is applied at creation only: the slot is stored on the session, so changing the default never moves an existing session (use `session switch-account` for that). A group or parent conductor with its own `config_dir` keeps the session on `inherit`; a slot no longer configured falls back to `inherit` (logged as `default_account_not_configured`). This machine's default never travels to a remote target or `add --ssh` session; a remote server that has its own `default_account` applies that one when no slot is picked. In the CLI an ambient `CLAUDE_CONFIG_DIR` also wins, so a session that agent-deck started on an account (it exports that account's dir) creates children on the same account. In the dialog, moving the Parent row onto or off a conductor with its own `config_dir` re-applies the rule until you touch the Account row. Quick create (recent sessions, zoxide) stays on `inherit`. Empty keeps the conductor/group/env chain. Settable from Settings (`S`, Claude → Default account) or `agent-deck config set claude.default_account <slot>`. |
| `dangerous_mode` | bool | `false` on new installs; `true` on installs from before v1.16.34 | Adds `--dangerously-skip-permissions`. Forces bypass on. Takes precedence over `auto_mode` and `allow_dangerous_mode`. Unset, it follows the [install kind](#safe-defaults-for-new-installs): an install that predates v1.16.34 keeps skipping permission prompts (the value is written into its config.toml once, with a one-time notice); a new install asks. Triage and conductor sessions follow the same value, so unattended ones on a new install need `dangerous_mode = true` (or `allow_dangerous_mode`/`auto_mode`). |
| `auto_mode` | bool | `false` | Adds `--permission-mode auto`. A classifier model auto-approves safe operations while blocking risky ones. Ignored when `dangerous_mode` is true. |
| `allow_dangerous_mode` | bool | `false` | Adds `--allow-dangerously-skip-permissions`. Unlocks bypass as an option without activating it. Ignored when `dangerous_mode` or `auto_mode` is true. |
| `use_chrome` | bool | `false` | Adds `--chrome` to Claude sessions and is remembered from the New Session dialog. |
| `use_teammate_mode` | bool | `false` | Adds `--teammate-mode tmux` to Claude sessions and is remembered from the New Session dialog. |
| `vim_mode` | bool | `false` | Set when the inner Claude Code prompt uses vim keybindings (`"editorMode": "vim"`). Each `session send` then prepends an Escape + `i` insert-mode guarantee so a message sent while the prompt is in vim NORMAL mode actually submits instead of being typed-but-unsent (issue #1264). Only affects Claude-compatible tools. |
| `profiles.<name>.claude.prompt_suggestions` | string | none | `children-off`, `on` or `off` for sessions of that agent-deck profile. Takes precedence over `[launch].prompt_suggestions` (profiles have no launch section, so the override lives here). See [Prompt suggestions](#prompt-suggestions-in-launched-sessions). |
| `extra_args` | array of strings | `[]` | Extra Claude CLI flags remembered from the New Session dialog and appended to new/restarted Claude sessions. Do not store secrets here. |
| `env_file` | string | `""` | A .env file sourced for Claude sessions only. Sourced after global `[shell].env_files`. See [Path Resolution](#path-resolution). |
| `hooks_enabled` | bool | `true` | Enables Claude Code lifecycle hooks for real-time status detection. Set `false` to opt out of hook-based detection and the TUI install prompt. |
| `statusline_feed` | bool | `true` | Lets `agent-deck hooks install` and the automatic repair wrap Claude's `statusLine` with `agent-deck usage statusline-wrap`, which records each session's model, context and 5h/7d (`usage statusline`, `usage.statusline` events) and then runs your previous command unchanged (or prints a short default line when there was none). The active Claude config is wrapped only while agent-deck's hooks are installed there; named account slots are always wrapped. Set `false` to leave every `statusLine` untouched; `hooks uninstall` still restores one that was wrapped earlier from `agent-deck-statusline-backup.json`. |
| `command` | string | `"claude"` | Override the binary/invocation (e.g., `"cdw"` for a wrapper that sets `CLAUDE_CONFIG_DIR`). Forks use it too when its first word is an executable (an absolute path, or found on `PATH`); a fork runs under a non-interactive `bash -c` where shell aliases do not exist, so an alias forks with the literal `claude`. SSH and sandboxed forks always use `claude`. |

Config resolution order for Claude config dir:
1. `CLAUDE_CONFIG_DIR` env var
2. `[profiles.<active-profile>.claude].config_dir`
3. `[claude].config_dir`
4. `~/.claude`

### Multiple Claude accounts (per profile)

Use a global default, then override only profiles that need a different Claude account/config:

```toml
[claude]
config_dir = "~/.claude"             # Global default (personal)

[profiles.work.claude]
config_dir = "~/.claude-team"        # Work account

[profiles.clientx.claude]
config_dir = "~/.claude-clientx"     # Client account
```

Launch each profile normally:

```bash
agent-deck               # Uses default profile -> global [claude].config_dir
agent-deck -p work       # Uses [profiles.work.claude].config_dir
agent-deck -p clientx    # Uses [profiles.clientx.claude].config_dir
```

Verify the effective Claude config path:

```bash
agent-deck hooks status
agent-deck hooks status -p work
agent-deck hooks status -p clientx
```

## Per-group / per-conductor Claude overrides

Run `agent-deck doctor` after a rename. It checks `[conductors.<name>]` against metadata in the configured conductor directory, including linked homes. It checks `[groups."<path>"]` across profiles in both the legacy and XDG data roots, including linked profile directories and supported `sessions.json` layouts. Doctor reads committed changes while a daemon is running. If the scan times out or cannot read all stores, it reports an incomplete check and omits missing-group warnings.

Use the exact conductor name and the full, case-sensitive group path. A parent such as `work` matches `work/api`. Every existing profile includes `my-sessions`. Only `create` and `default_path` normalize group paths. For example, if `create = true` declares `"Lab Team"`, use `[groups.Lab-Team.claude]` for overrides. The check never opens `env_file` targets. Use `agent-deck doctor --json` to read the optional `config_warnings` array.

`[groups."<path>".claude]` and `[conductors.<name>.claude]` carry the same
key surface (the two blocks are deliberate mirrors) and scope Claude
settings to one group subtree or one conductor:

```toml
[groups."work".claude]
config_dir = "~/.claude-work"        # Account isolation for this group subtree
env_file   = "~/.agent-deck/groups/work.env"
command    = "claude-wrapper"        # Per-group claude command/wrapper
model      = "claude-sonnet-4-6"     # Model default for sessions in this group
env        = { AGENT_ROLE = "work", CLAUDE_CODE_EFFORT_LEVEL = "high" }
skills     = ["my-store/loom"]       # Managed project-skill symlinks
plugins    = ["octopus"]             # Top-level [plugins.X] catalog keys
mcps       = ["memory"]              # Declarative loadout ([mcps.X] catalog names)

[conductors.lilu.claude]
# identical key surface; conductor beats group on every key
```

| Key | Type | Description |
|-----|------|-------------|
| `config_dir` | string | Overrides `[claude].config_dir` for sessions in this group / this conductor. Ancestor-walking for groups: a child group inherits the nearest ancestor's value. |
| `env_file` | string | Sourced for these sessions instead of the global `[claude].env_file`. Ancestor-walking. Missing file → pane warning at spawn. |
| `command` | string | Claude command/wrapper for these sessions. Resolution: conductor > group (ancestor-walking) > `[claude].command` > `"claude"`. Like the global `command`, a non-`"claude"` value suppresses the `CLAUDE_CONFIG_DIR=` spawn prefix (the wrapper is assumed to handle it). |
| `model` | string | Model default for these sessions. Resolution: explicit per-session model (`--model`, dialog) > conductor > group (ancestor-walking) > no flag (Claude's own default). Empty falls through — the global `default_model` remains a new-session-dialog prefill only. Resolved at every start/restart, so config edits apply without re-creating sessions. |
| `env` | inline table | Env vars exported in the spawn command AFTER the `env_file` source — an inline key deterministically wins over the same key from the file. Merge order per key: ancestor groups (root-first) → exact group → conductor. Parent-only keys persist through the merge. |
| `skills` | array | Declarative project skills (`"<source>/<name>"` entries against the skill-source registry). Materialized at session create and re-asserted before every start/restart. Attach-only floor: config removal never detaches and foreign targets are never clobbered. Workspace trust is seeded only after an attachment succeeds. |
| `plugins` | array | Top-level `[plugins.X]` catalog keys appended to `Instance.Plugins`. Existing manual plugin selections are preserved. Catalog refusal and validation rules remain authoritative. |
| `mcps` | array | Declarative MCP loadout (`[mcps.X]` catalog names appended to the session's local `.mcp.json`). Same attach-only floor semantics; unknown catalog names skip with a warning. |

`[groups."<path>"]` also carries one top-level key outside the `.claude`
block:

```toml
[groups."conductor/workers"]
context_level = "full"   # none | primer | full — overrides [launch].context_level (issue #2260)
```

| Key | Type | Description |
|-----|------|-------------|
| `context_level` | string | Overrides `[launch].context_level` for sessions in this group subtree. Ancestor-walking: a child group with no explicit value inherits the nearest ancestor group's setting. Overridden per session with `agent-deck session set <id> context-level <level>`. See `## [launch] Section` for full precedence and `agent-deck session primer` for inspection. |

Verify what a group actually resolves to — including whether the `env_file`
exists and whether config.toml parsed at all:

```bash
agent-deck group show work --resolved
agent-deck group show work --resolved --json
```

## [group_defaults] Section

Defaults stamped onto **newly-created** groups. Existing groups are unaffected.

```toml
[group_defaults]
max_concurrent = 3   # new groups cap at 3 concurrent sessions
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `max_concurrent` | int | `1` (serial) | `max_concurrent` for new groups created via `group create`, the TUI/web create dialogs, and the launch/session auto-create paths. `0` = unlimited, `1` = serial, `N` = cap. Unset keeps the built-in serial default. An explicit `group create --max-concurrent N` flag overrides this per group; existing groups keep their stored value. |

## [gemini] Section

Gemini CLI integration settings.

```toml
[gemini]
yolo_mode = true                    # Enable --yolo (auto-approve all actions)
default_model = "gemini-2.5-flash"  # Model override
env_file = "~/.gemini.env"          # .env file for Gemini sessions
command = "gemini"                   # Binary/invocation override
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `yolo_mode` | bool | `false` | Maps to Gemini `--yolo`. |
| `default_model` | string | `""` | Model to use (e.g., `"gemini-2.5-flash"`). Empty uses Gemini's default. |
| `env_file` | string | `""` | A .env file sourced for Gemini sessions only. See [Path Resolution](#path-resolution). |
| `command` | string | `"gemini"` | Override the binary/invocation. Supports flags. |

## [antigravity] Section

The built-in `antigravity` preset launches Google's `agy` CLI. Override the
invocation or data directory for the preset with:

```toml
[antigravity]
command = "agy --mode plan"                # Default: "agy"
data_dir = "~/.gemini/antigravity-cli"     # Default: ~/.gemini/antigravity-cli (or ANTIGRAVITY_DATA_DIR)

[profiles.work.antigravity]
data_dir = "~/.gemini2/antigravity-cli"    # Per-profile or --account override (e.g. bwrap/wrapper account)
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `command` | string | `"agy"` | Executable or command line used to start Antigravity. |
| `data_dir` | string | `"~/.gemini/antigravity-cli"` | Antigravity CLI data directory containing `conversations/` and `cache/`, used for conversation binding, restart resume, and `/fork` detection. |
| `profiles.<name>.antigravity` | table | none | Per-profile or named `--account` Antigravity CLI overrides. |
| `profiles.<name>.antigravity.data_dir` | string | none | Overrides `[antigravity].data_dir` for sessions using that profile or `--account <name>` slot (for example a second account running behind a wrapper or bind-mount). Precedence: session `--account` slot > `ANTIGRAVITY_DATA_DIR` > active profile > `[antigravity].data_dir` > `~/.gemini/antigravity-cli`. |

Agent Deck looks for conversations in `data_dir` and exports the resolved path
as `ANTIGRAVITY_DATA_DIR` for wrappers. Set up your wrapper or bind mount so
`agy` writes to the same directory. Setting this key alone does not move its files.

An explicit `--account` needs an Antigravity `data_dir`. If a parent session
passes down a slot configured only for another tool, Antigravity ignores that
slot and follows the usual directory precedence.

An existing `[tools.antigravity].command` is used if `[antigravity].command` is
unset. Set terminal detection overrides under `[tools.antigravity]`. Gemini CLI
remains a separate tool with its own settings.

## [kimi] Section

Kimi Code CLI integration settings for the official `kimi` executable (`@moonshot-ai/kimi-code`), not the legacy `kimi-cli`.

```toml
[kimi]
command = "kimi"
config_dir = "~/.kimi-code"
env_file = "~/.config/agent-deck/kimi.env"
default_model = "kimi-code/kimi-for-coding"
permission_mode = "always-ask" # always-ask | ask-when-needed (--yolo) | never-ask (--auto)
hooks_enabled = true
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `command` | string | `"kimi"` | Binary or invocation to launch. A configured custom command still receives derived `--session`, `--model`, `--yolo`, or `--auto` flags as applicable. Standard agent-deck instance/profile/tool environment is still supplied for hooks. |
| `config_dir` | string | `""` | Explicit Kimi data root, exported as `KIMI_CODE_HOME`. Empty preserves the ambient `KIMI_CODE_HOME` or Kimi's own `~/.kimi-code` default. The root contains configuration, native sessions, and credentials; do not share it unintentionally. |
| `env_file` | string | `""` | Environment file sourced for Kimi sessions only, after global `[shell].env_files`. It may contain credentials or routing variables; restrict its permissions and never commit secrets. See [Path Resolution](#path-resolution). |
| `default_model` | string | `""` | Model alias passed as `--model` for fresh sessions only. Empty uses Kimi's configured default. Existing conversations resume without this flag. |
| `permission_mode` | string | `"always-ask"` | Kimi permission mode for new sessions: `"always-ask"` (default, no flag), `"ask-when-needed"` (`--yolo`, routine work runs, risky actions still ask), or `"never-ask"` (`--auto`, everything runs automatically). Enable `never-ask` only in trusted working directories. |
| `hooks_enabled` | bool | `true` | Allows the one-time Kimi hook-consent prompt. Even when true, agent-deck does not change Kimi's `config.toml` before consent. False disables the automatic prompt; explicit `agent-deck kimi-hooks install` remains available. Uninstall durably suppresses future prompts until an explicit install opts in again. |

Hook installation targets `config.toml` under the explicitly configured `config_dir`, else ambient `KIMI_CODE_HOME`, else `~/.kimi-code`. It preserves existing providers, models, credentials, permissions, and unrelated hooks. Use `agent-deck kimi-hooks install`, `status`, and `uninstall` to manage the entries explicitly. Restart/resume uses only the native session ID reported by the managed instance's own hooks; no newest-transcript fallback is used.

## [opencode] Section

OpenCode CLI integration settings.

```toml
[opencode]
default_model = "anthropic/claude-sonnet-4-5-20250929"
default_agent = ""
env_file = "~/.opencode.env"
command = "opencode"
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `default_model` | string | `""` | Model in `provider/model` format. |
| `default_agent` | string | `""` | Agent to use. Empty uses OpenCode's default. |
| `env_file` | string | `""` | A .env file sourced for OpenCode sessions only. See [Path Resolution](#path-resolution). |
| `command` | string | `"opencode"` | Override the binary/invocation. |

## [codex] Section

Codex CLI integration settings.

```toml
[codex]
command = "codex"  # Codex CLI command or alias
yolo_mode = true   # Enable --yolo (bypass approvals and sandbox)
env_file = "~/.codex.env"
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `command` | string | `codex` | Codex CLI command or alias to launch built-in Codex sessions. Examples: `codex-v2`, `CODEX_HOME=~/.codex-work codex`. |
| `yolo_mode` | bool | `false` | Maps to `codex --yolo` (`--dangerously-bypass-approvals-and-sandbox`). Can be overridden per-session. |
| `env_file` | string | `""` | A .env file sourced for Codex sessions only. See [Path Resolution](#path-resolution). |
| `config_dir` | string | `~/.codex` (or `$CODEX_HOME`) | The Codex home directory. |

## [models] Section

Where the model and reasoning-effort suggestions come from (TUI and web new-session dialogs, `launch -capabilities --json`, `--effort` validation).

```toml
[models]
probe = true   # Ask installed CLIs for their model lists (default)

[models.codex]
extra = ["nova-2"]          # shown first, ahead of the probed and built-in models

[models.opencode]
list = ["acme/nova-2", "local/qwen"]   # replaces the suggestions entirely
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `probe` | bool | `true` | Ask an installed CLI that can list its own models for its model and effort lists, merged in front of the built-in catalog. Today that is Codex (`codex debug models`, about 1s timeout), OpenCode (`opencode models`, about 3s timeout, run from your home directory; it lists the models of providers you have credentials for), and Kimi (`kimi provider list --json`, about 1s timeout, run from your home directory; it lists configured model aliases). None sends a prompt. Claude Code and Gemini have no local listing and use the built-in catalog. The probe runs with the `VAR=value` prefix of the configured `command`; Kimi also receives `[kimi].config_dir` as `KIMI_CODE_HOME` unless the command prefix sets it. Results are cached per CLI binary and prefix for up to a day in `<cache dir>/model-probe/`; a provider you add shows up after that day, or at once if you delete `model-probe/<tool>.json`. The TUI and web server never wait on a probe: they show the last list (or the built-in one) while it runs. A missing CLI, timeout or unrecognized output falls back to the built-in catalog, and a failed probe is retried after about a minute. `false` uses only the built-in catalog. |
| `<tool>.list` | string array | `[]` | Pins the model suggestions for `claude`, `codex`, `gemini`, `opencode` or `kimi`: only these IDs are offered, without the probed or built-in models. Codex may still be asked for its reasoning efforts. A custom tool wrapping Claude or Codex uses that tool's table. |
| `<tool>.extra` | string array | `[]` | Extra IDs shown first, ahead of the probed and built-in models. Applies with `probe = false` too. |

The lists are suggestions, not an allowlist: a `[claude] default_model` the catalog does not know is still prefilled in the new-session dialog (with a warning in the log), and `--model` passes any ID through.

## [copilot] Section

GitHub Copilot CLI integration settings.

```toml
[copilot]
env_file = "~/.copilot.env"
command = "copilot"
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `env_file` | string | `""` | A .env file sourced for Copilot sessions only. See [Path Resolution](#path-resolution). |
| `command` | string | `"copilot"` | Override the binary/invocation. |
| `default_model` | string | `""` | Copilot model for new sessions, passed as `--model <value>`; can be overridden per session. |

## [cursor] Section

Cursor Agent CLI integration settings.

```toml
[cursor]
command = "agent"          # Override launch command (default: prefer `agent`, else `cursor agent`)
env_file = "~/.cursor.env"
hooks_enabled = false      # Disable automatic Cursor hook injection on TUI startup
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `command` | string | host-resolved | Override the binary/invocation. When unset, prefers standalone `agent` when on `PATH`, otherwise `cursor agent`. |
| `env_file` | string | `""` | A .env file sourced for Cursor sessions only. See [Path Resolution](#path-resolution). |
| `hooks_enabled` | bool | `true` | When `true`, TUI startup silently injects agent-deck lifecycle hooks into `~/.cursor/hooks.json` whenever the resolved Cursor CLI binary is on `PATH` (real-time status detection). Set `false` to durably opt out; `agent-deck cursor-hooks uninstall` writes this automatically so the uninstall survives TUI restarts (issue #1672). Re-enable with `agent-deck cursor-hooks install` or by removing the key. Mirrors `[claude] hooks_enabled`. |

## [omp] Section

Oh My Pi sessions use an instance-scoped session directory and resume automatically.
The configured `command`, including any flags, is used for both initial starts and restarts; an explicit per-session custom command takes precedence.

```toml
[omp]
command = "omp"
env_file = "~/.config/omp.env"
default_model = "anthropic/claude-sonnet-4-6"
default_profile = "default"
approval_mode = "write" # always-ask | write | yolo
smol_model = "google/gemini-3-flash"
slow_model = "anthropic/claude-opus-4-6"
plan_model = "openai/gpt-5-codex"
```

These values map to `--model`, `--profile`, `--approval-mode`, `--smol`,
`--slow`, and `--plan`. A value selected in the OMP launch panel takes
precedence. The panel also exposes session/no-session mode, `--models`,
`--print-thoughts`, `--auto-approve`, `--max-time`, `--from-claude`, and
`--from-codex` per session.

## [deepseek] Section

DeepSeek Harness (`dsh`) integration settings. The same table works per group
(`[groups.<name>.deepseek]`), per conductor (`[conductors.<name>.deepseek]`) and per
profile (`[profiles.<name>.deepseek]`).

```toml
[deepseek]
command = "dsh"
env_file = "~/.deepseek.env"
config_dir = "~/.dsh"
profile = "web"
patches = ["~/dsh/overlay.toml"]
host = "127.0.0.1"
port = 3080
trusted_hosts = ["deck.example.ts.net"]
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `command` | string | `"dsh"` | The dsh command or a wrapper. A value other than the bare binary name is a passthrough and gets no flag injection. |
| `env_file` | string | `""` | A .env file sourced before `dsh` runs (where a `DEEPSEEK_API_KEY` belongs). |
| `config_dir` | string | `""` | The `DSH_HOME` exported for DeepSeek sessions; empty lets dsh resolve `$DSH_HOME`, then `~/.dsh`. |
| `profile` | string | `"web"` | The `$DSH_HOME/profiles/<name>` to boot: `web` (long-lived HTTP server) or `headless` (one task, then exit), or one you made with `dsh plugin --profile <name> add <package>`. |
| `patches` | array of strings | `[]` | Extra `--patch <path>` overlay files applied after the profile's own layer, in order. |
| `host`, `port` | string, int | unset | The `web` profile's `--host` / `--port`; ignored for other profiles. `port = 0` lets the OS pick a port; unset leaves it to the profile (3080). |
| `trusted_hosts` | array of strings | `[]` | Repeatable `--trusted-host` authorities for the web profile's browser-trust fence. |
| `resume_flag` | string | `""` | The app's flag for reopening a conversation on restart (e.g. `"--resume"`). Empty disables resume: neither shipped profile accepts one. |
| `extra_args` | array of strings | `[]` | Appended verbatim after every flag agent-deck derives. |

## [hermes] Section

Hermes Agent CLI integration settings ([NousResearch/hermes-agent](https://github.com/NousResearch/hermes-agent)).

```toml
[hermes]
command = "hermes --model gpt-5.5-pro --provider openai"
env_file = "~/.hermes.env"
yolo_mode = false
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `command` | string | `"hermes"` | Override the binary/invocation. Supports flags (e.g., model/provider). |
| `env_file` | string | `""` | A .env file sourced for Hermes sessions only. See [Path Resolution](#path-resolution). |
| `yolo_mode` | bool | `false` | Maps to `hermes --yolo` (auto-approve all tool calls). |

Status detection: process-alive/dead only. Content-sniffing planned for future release.

When using a different Codex home, prefer an inline command such as `CODEX_HOME=~/.codex-work codex` or export `CODEX_HOME` before starting agent-deck. Shell aliases are allowed, but agent-deck cannot infer `CODEX_HOME` hidden inside an alias for resume-file discovery.

## [muse] Section

Muse Code CLI integration settings (Meta's `muse` terminal agent).

```toml
[muse]
command = "muse --trust-workspace"
env_file = "~/.muse.env"
yolo_mode = false
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `command` | string | `"muse --trust-workspace"` | Override the binary/invocation. Replaces the default wholesale: bare `muse` blocks on the workspace-trust prompt in a fresh directory, so keep `--trust-workspace` in your override unless you want that prompt. |
| `env_file` | string | `""` | A .env file sourced for Muse sessions only. Useful for provider credentials: panes do not inherit interactive-shell exports. See [Path Resolution](#path-resolution). |
| `yolo_mode` | bool | `false` | Maps to `muse --yolo` (disable approval + sandboxing and trust the workspace for the run). |

The default automatically trusts the workspace for this run, including its project rules. `--trust-workspace` does not bypass permission approvals or sandboxing; `yolo_mode` remains `false` by default. To keep the workspace-trust prompt instead, override the command with bare `muse`:

```toml
[muse]
command = "muse"
yolo_mode = false
```

This command override applies to fresh launches and restart-resume. An explicit per-session `yolo_mode = false` overrides a global `yolo_mode = true`.

Status detection: pane content patterns (busy `◈ Thinking (… · esc to interrupt)`, idle prompt placeholder). Restart re-discovers the workspace's newest session in the muse store (`~/.local/share/muse/sessions`, `runtime.session.metadata` workspace binding) and resumes it via `muse resume <uuid>`; a pruned store boots fresh. Plain `start` always boots a fresh session, never resumes.

## [docker] Section

Docker sandbox settings. Run sessions inside isolated containers. Toggle per-session when creating, or set defaults here. Access in TUI via `S` (Settings).

```toml
[docker]
default_enabled = false        # Check "sandbox" by default in new session dialog
default_image = ""             # Custom Docker image (default: built-in Ubuntu)
cpu_limit = ""                 # CPU limit, e.g. "2.0"
memory_limit = ""              # Memory limit, e.g. "4g"
mount_ssh = false              # Mount ~/.ssh read-only into container
auto_cleanup = true            # Remove containers on session kill
seed_credentials_from_keychain = false  # macOS: copy the Keychain Claude token into a new sandbox once (forks the host login, see sandbox.md)
environment = []               # Host env vars to pass into container
volume_ignores = []            # Directories to exclude from project mount
extra_volumes = {}             # Read-write bind mounts (host → container)
extra_ro_volumes = {}          # Read-only bind mounts (host → container)
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `default_enabled` | bool | `false` | Pre-check sandbox checkbox when creating sessions. |
| `default_image` | string | `""` | Custom Docker image. Empty uses the built-in image. |
| `cpu_limit` | string | `""` | Container CPU limit (e.g. `"2.0"` for 2 cores). |
| `memory_limit` | string | `""` | Container memory limit (e.g. `"4g"`). |
| `mount_ssh` | bool | `false` | Bind-mount `~/.ssh` read-only for git access inside containers. |
| `auto_cleanup` | bool | `true` | Remove sandbox containers when sessions are killed. Automatic maintenance always leaves containers and their seed files in place. |
| `seed_credentials_from_keychain` | bool | `false` | macOS only. Copy the Claude Code Keychain token into a sandbox that has no `.credentials.json` yet. Off, the sandbox logs in on its own (`/login` inside the sandbox). On, the one-time copy forks the host's OAuth refresh chain once; see the single-owner rule in the sandbox reference. |
| `environment` | array | `[]` | Host environment variable names to forward into containers. |
| `volume_ignores` | array | `[]` | Use single directory names to exclude from the project bind mount (e.g. `["node_modules", ".git"]`). Their destinations must be distinct from repository mounts and extra volumes. |
| `extra_volumes` | map | `{}` | Additional read-write bind mounts. Agent Deck logs a warning and skips mappings with empty, relative, or restricted paths, or host paths it cannot resolve. |
| `extra_ro_volumes` | map | `{}` | Additional read-only bind mounts. A rejected path mapping prevents container creation. |

Both options map absolute host paths to absolute container paths (e.g. `{ "/host/path" = "/container/path" }`). Agent Deck resolves host symlinks and rejects restricted paths. Mount changes take effect when you create a new container.

For both options, Agent Deck checks the final set of mounts before creating the container. Duplicate container destinations or a colon in any resolved host path or container destination prevent container creation.

Files mounted read-only remain writable through any other read-write mount that exposes them, including the project mount at `/workspace`.

## [worktree] Section

Git worktree settings. Worktrees allow creating isolated working directories for branches, so each session gets its own checkout.

```toml
[worktree]
default_enabled = false                              # Pre-check "Create in worktree" in dialogs
default_location = "sibling"                         # "sibling", "subdirectory", or custom path
path_template = "~/.agent-deck/worktrees/{repo-name}/{branch}"  # Custom path (overrides default_location)
branch_prefix = "feature/"                           # Prefix for branch names ("" to disable)
auto_cleanup = true                                  # Remove worktree when session is deleted
setup_timeout_seconds = 60                           # Timeout for .agent-deck/worktree-setup.sh
run_repo_scripts = "prompt"                          # Worktree hooks: "prompt", "never" or "always" (risky)
sparse_checkout = "off"                              # "inherit" to copy the source worktree's sparse checkout
checkout_git_config = ["core.hooksPath=/dev/null"]   # git -c entries for the worktree checkout (global only)
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `default_enabled` | bool | `false` | Pre-check "Create in worktree" in new-session and fork dialogs. |
| `default_location` | string | `"sibling"` | Where to create worktrees: `"sibling"` (next to repo), `"subdirectory"` (inside `.worktrees/`), or a custom path (e.g., `"~/worktrees"`) creating `<path>/<repo_name>/<branch>`. Ignored when `path_template` is set. |
| `path_template` | string | none | Custom path template. Overrides `default_location`. Variables: `{repo-name}`, `{repo-root}`, `{session-id}`, `{branch}` (sanitized, human-friendly), `{branch-escaped}` (URL-escaped, collision-resistant). |
| `branch_prefix` | string | `"feature/"` | Prefix prepended to branch names. Supports environment variable expansion (e.g., `"$USER/"`). Set to `""` to disable. Won't double-prepend if the branch already starts with the prefix. |
| `auto_cleanup` | bool | `false` | Remove worktree directory when the session is deleted. |
| `setup_timeout_seconds` | int | `60` | Max seconds for `.agent-deck/worktree-setup.sh` to run. Set to `0` for unlimited. |
| `run_repo_scripts` | string | `"prompt"` | Whether the repository's `.agent-deck/worktree-setup.sh` / `worktree-destruction.sh` may run. `"prompt"`: a hook runs only once approved; the approval is bound to the script's sha256, resolved path and interpreter, and any change asks again (TUI dialog, terminal prompt, or `agent-deck worktree trust-hooks`; without a terminal the hook is skipped with a notice). `"never"`: hooks never run. `"always"`: every hook runs without asking, including in repositories you just cloned; use only if you own every repository you open. Unknown values mean `"prompt"`. Global config only. |
| `sparse_checkout` | string | `"off"` | Sparse-checkout inheritance (#1708). `"inherit"` captures the mode (cone / non-cone, sparse index) and patterns of the worktree you create the session from, creates the new worktree with `git worktree add --no-checkout`, and materializes it with those patterns, so a sparse monorepo never checks out the full tree first. `"off"` / unset / any other value keeps git's normal checkout. A non-sparse source is also left unchanged. `.worktreeinclude` and the setup script still run afterwards. Requires git 2.32+ (`sparse-checkout set --[no-]sparse-index`). |
| `checkout_git_config` | string array | `[]` | `key=value` git config entries passed as `git -c` to the commands that create and check out a new worktree (`worktree add`, and the sparse checkout when `sparse_checkout = "inherit"`) (#2366). `"core.hooksPath=/dev/null"` skips `post-checkout` hooks (for example the Git LFS hook); `"checkout.workers=8"` tunes checkout. Applied to that creation only; nothing is written to the worktree's config. Entries that are not `key=value` fail worktree creation. Global config only. |

### Path template examples

```toml
# Sibling directories (default behavior)
path_template = "../worktrees/{repo-name}/{branch}"

# Central location under home
path_template = "~/.agent-deck/worktrees/{repo-name}/{branch}"

# Collision-resistant (useful with many similar branch names)
path_template = "~/.agent-deck/worktrees/{repo-name}/{branch-escaped}"
```

### Branch prefix examples

```toml
# Default: prefix with "feature/"
branch_prefix = "feature/"        # "my-session" -> "feature/my-session"

# Username prefix (env var expansion)
branch_prefix = "$USER/"          # "my-session" -> "dani/my-session"

# No prefix (just the session name)
branch_prefix = ""                # "my-session" -> "my-session"
```

### Directory-local overrides (#2093)

A `.agent-deck/config.toml` placed in a directory (a repo root, or a
**workspace-parent** folder that holds sibling git worktree checkouts but is
not itself a git repo) can override `[worktree]` settings for sessions
created within that directory tree, without touching the global
`~/.agent-deck/config.toml`:

```
~/projects/example/
├── .agent-deck/
│   └── config.toml       # applies to main/ AND feature-one/ (siblings)
├── main/                 # a git worktree/checkout
└── feature-one/          # a sibling git worktree
```

```toml
# ~/projects/example/.agent-deck/config.toml
[worktree]
default_location = "sibling"
path_template = "{repo-root}/../wt-{branch}"
```

**Allowlisted keys.** Only `default_location`, `path_template`, and
`sparse_checkout` are eligible for directory-local overrides — the same three
settings that affect *where* a worktree lands. `auto_cleanup`,
`branch_prefix`, `setup_timeout_seconds`, `run_repo_scripts`,
`checkout_git_config`, and every other
top-level section stay global-only, since a dir-local file can come from a
checkout you don't fully trust. **Any other key or section is refused** with
an error naming the file and the bad key, rather than being silently
ignored — a typo never silently downgrades behavior.

**Untrusted `default_location`/`path_template` are bounded, not just
allowlisted.** Because these two keys are used to build a filesystem path
(unlike `sparse_checkout`, which is just an on/off toggle), a dir-local value
is also validated before it is trusted:

- An absolute path, or a `~`-relative path, is refused.
- For `default_location` (used verbatim, never templated), a literal `..`
  path segment is refused.
- An empty `path_template` (`""`) is always allowed regardless of the bound
  below — it clears an inherited template and restores the built-in default
  (`sibling`) behavior, which is inherently safe the same way
  `default_location`'s `"sibling"`/`"subdirectory"`/`""` values are.
- Otherwise, either key is refused if it would resolve — after expanding `~`,
  `{repo-root}`, and other template variables, and resolving symlinks — to a
  path outside the directory it is allowed to point into. **That bound is
  per file, not shared workspace-wide: a dir-local file can only point inside
  its own directory tree; a workspace-parent file (one with no dir-local file
  of its own above it) may point inside the workspace it defines.** In the
  example above, `~/projects/example/.agent-deck/config.toml` has no
  dir-local file above it, so it defines the workspace and its own
  `path_template = "{repo-root}/../wt-{branch}"` (a legitimate `..` that
  stays inside `~/projects/example`) is allowed. But a `.agent-deck/config.toml`
  living *inside* one of the sibling checkouts (e.g. committed in a
  third-party repo you clone as `~/projects/example/some-dependency`) is
  bounded to `some-dependency`'s own directory only — it cannot use
  `path_template`/`default_location` to redirect worktree creation into a
  sibling checkout it doesn't own, even though that sibling sits inside the
  same workspace. A symlink planted inside a file's own tree that points
  outside its bound is refused the same way.

A refused value is **not** a hard failure of the whole file (unlike an
unknown key, which is): it is simply not applied, and the setting falls back
to whatever it would otherwise be — an outer dir-local file's value, then
global config, then the built-in default. `agent-deck config show
--effective` shows the rejection reason and what it fell back to (see below).
**Global config and an explicit `--location`/template CLI flag are never
subject to this check** — the same value that would be refused from a
dir-local file (e.g. `default_location = "~/.ssh"`) is honored unchanged when
set globally or on the command line, since those are trusted input.

**Discovery.** Resolution starts from the session's *target directory* (not
necessarily the current working directory) and walks upward through every
ancestor, checking each for `.agent-deck/config.toml`. The walk stops once it
reaches `$HOME`, inclusive; if the target directory is outside `$HOME`, it
stops at the filesystem root instead. The legacy global config file itself
(`$HOME/.agent-deck/config.toml`) is never double-counted as a directory-local
override — it is already applied as "global".

**Precedence**, lowest to highest: built-in defaults < global user config <
directory-local files, outermost ancestor first (so a file closer to the
target directory overrides one further up) < an explicit CLI flag such as
`--location`, which always wins even over an inherited `path_template`.
Merging happens per key: a directory-local file only needs to specify the
keys it changes. Setting `path_template = ""` explicitly clears an inherited
non-empty template from a further-out directory and falls back to
`default_location`-based behavior — this is distinguishable from not setting
`path_template` at all.

**Inspecting the effective settings.** `agent-deck config show --effective
[path]` (default: current directory) prints the merged `[worktree]` settings
and which file supplied each one:

```
$ agent-deck config show --effective ~/projects/example/feature-one

Effective [worktree] settings for /Users/you/projects/example/feature-one:

  default_location  = sibling                            (source: /Users/you/projects/example/.agent-deck/config.toml)
  path_template     = {repo-root}/../wt-{branch}          (source: /Users/you/projects/example/.agent-deck/config.toml)
  sparse_checkout   = ""                                  (source: default)
```

Add `--json` for machine-readable output. Source is one of `default`
(built-in), `global` (`~/.agent-deck/config.toml`), or the path of the
winning directory-local file.

If a directory-local `default_location`/`path_template` was refused (see
above), both the text and `--json` output show it and the fallback source:

```
  path_template     = ""                                  (source: default)
      rejected: /Users/you/projects/example/feature-one/.agent-deck/config.toml: path_template "~/Library/LaunchAgents/{branch}" rejected (home-relative (~) path not allowed); falling back to default value
```

## [fork] Section

Defaults for forking a session — the TUI quick fork (`f`) and the `Shift+F` dialog. By default a fork creates a new git worktree + branch, carries the parent's uncommitted working-tree changes (staged, unstaged, and untracked files), matches Docker isolation, and inherits the Claude launch options. Copying **gitignored** files is **opt-in** (`with_ignored = false`): that tree is unbounded (data sets, virtual envs, `node_modules`) and can carry secrets, so it would otherwise block the fork silently. These settings are **independent** of `[worktree].default_enabled` / `[docker].default_enabled` (which govern non-fork session creation).

```toml
[fork]
inherit_from_parent = false   # Mirror the parent and ignore the keys below
worktree            = true    # Create a new worktree + branch for the fork
with_state          = true    # Carry the parent's uncommitted changes into the fork
with_ignored        = false   # Also copy gitignored files (implies with_state); opt-in
docker              = "auto"  # "auto" (match parent) | "on" | "off"
branch_prefix       = "fork/" # Auto branch name = <branch_prefix><sanitized-title>
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `inherit_from_parent` | bool | `false` | When `true`, the fork mirrors the parent (worktree + state + gitignored on, Docker matches parent) and the individual keys below are ignored. |
| `worktree` | bool | `true` | Create a new git worktree + branch for the fork. |
| `with_state` | bool | `true` | Carry the parent's uncommitted working-tree changes (staged, unstaged, and untracked files; gitignored excluded unless `with_ignored`) into the fork's worktree. |
| `with_ignored` | bool | `false` | Also copy gitignored files (e.g. `.env`, `node_modules`) into the worktree. Implies `with_state`. **Opt-in:** the gitignored tree is unbounded and may contain secrets, and the copy is blocking with no size cap. Set `true` to include it, or use `inherit_from_parent` to mirror the parent wholesale. |
| `docker` | string | `"auto"` | Docker isolation for the fork: `"auto"` matches the parent (sandboxed parent → a fresh container; otherwise none), `"on"` always sandboxes, `"off"` never. |
| `branch_prefix` | string | `"fork/"` | Prefix for the auto-suggested fork branch name. Applies to both quick fork and the `Shift+F` dialog. |

> **Note:** Forking is supported across Claude, OpenCode, Pi, Codex, Oh My Pi, and Antigravity (and Codex-compatible custom tools) via each tool's fork flow, in the TUI, CLI (`agent-deck session fork <id>`), and Web UI. The Web/API endpoint (`POST /api/sessions/{id}/fork`) performs a plain tool-native fork and does **not** apply these `[fork]` worktree/state/Docker defaults — those are TUI quick-fork/dialog scope. Codex forking requires a codex CLI with `codex fork <session-id>` support.

## [conductor] Section

Conductor (meta-agent orchestration) settings. The `[conductor]` block also carries the conductor-system toggles (`enabled`, `heartbeat_interval`, Telegram/Slack/Discord/Mattermost integration) — see the conductor setup docs; the key below governs where conductor state lives.

```toml
[conductor]
dir = ""   # Override the base conductor directory (default: <data-dir>/conductor)
human_digest_minutes = 30   # info items for the human leave as one digest at most this often
need_retire_cycles = 3      # unanswered urgent line: escalated once on this cycle, then dropped
permission_ask = true       # Claude conductors: mutating agent-deck commands always prompt
recovery_turn = true        # send one bounded recovery prompt after a conductor start/restart
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `dir` | string | `""` | Base directory for conductor homes (`meta.json`, `CLAUDE.md`, heartbeat scripts). Empty uses the default resolution: `$XDG_DATA_HOME/agent-deck/conductor` with a legacy `~/.agent-deck/conductor` fallback. Tilde and `$VAR` are expanded. |
| `human_digest_minutes` | int | `30` | Conductor to human (#2469): queued `info` items (`conductor notify --tier info`, `[info]` reply lines) are sent by the bridge as ONE digest once this many minutes passed since the last digest (or since the oldest item, before the first), or earlier right after the next urgent message (always as its own message, at most 20 items each). `0` sends them on the next bridge poll. |
| `need_retire_cycles` | int | `3` | An unanswered `NEED:` / `[urgent]` / `URGENT:` heartbeat line is forwarded on cycles 1..N-1, replaced once on cycle N by `STILL BLOCKED (N cycles, no reply): <line>`, then dropped until it disappears from a reply. A cycle counts only once the bridge delivered that reply (`tier-filter --ack`), so a channel outage never retires a line unseen. Counts persist on disk (`runtime/human-outbox/<conductor>.need.json`). |
| `permission_ask` | bool | `true` | Claude conductors (#1358): `conductor setup` writes the mutating agent-deck commands (`session send`/`start`/`stop`/`set`/`move`/`fork`/`remove`/`switch-account`, `launch`, `add`, `mcp attach`/`detach`) into the conductor's `.claude/settings.json` `permissions.ask`. Ask rules prompt in every permission mode, including auto mode. `false` writes no ask list and removes the entries setup wrote before, keeping any you added (a rule of yours that is identical to one of the managed entries, such as `Bash(agent-deck session send *)`, counts as managed and is removed too; write a narrower rule such as `Bash(agent-deck session send prod-*)` to keep a prompt for it); the commands stay off the allow list, so the default mode still prompts for them and auto mode leaves them to its classifier. Takes effect on the next `conductor setup`. |
| `recovery_turn` | bool | `true` | After an actual start or restart of a Claude or Codex conductor (#2518), agent-deck types one bounded recovery prompt (drain the durable inbox, reconcile saved state with live children, continue only authorized unfinished work) once the composer is empty. It is sent at most once per spawn and never retried; when it cannot be sent safely the CLI prints a warning instead. Set `false` to skip it and wake conductors yourself. Hermes and Pi conductors never get it (warning only). |
| `enabled` | bool | none | Deprecated and ignored; still accepted so old configs load. |
| `heartbeat_interval` | int | unset (off) | Minutes between heartbeat checks; unset or `0` turns them off. |
| `github_watcher.enabled`, `github_watcher.mode` | bool, string | `false`, `"log"` | The opt-in GitHub event watcher in `conductor/gh-watcher/` (#2134): `enabled` lets `conductor/setup.sh` install it; `mode` is `"log"` or `"dispatch"`. |
| `telegram.token`, `telegram.user_id` | string, int | none | `[conductor.telegram]`: the bot token from @BotFather and the one user the bot obeys. |
| `slack.bot_token`, `slack.app_token`, `slack.channel_id`, `slack.listen_mode`, `slack.allowed_user_ids`, `slack.allow_all_users`, `slack.default_conductor` | | none | `[conductor.slack]`: bot token (`xoxb-...`), Socket Mode app token, channel, when to respond (mentions or all), who may command it, and where unprefixed messages go. |
| `discord.bot_token`, `discord.guild_id`, `discord.channel_id`, `discord.user_id`, `discord.listen_mode`, `discord.ignore_replies_to_others` | | none | `[conductor.discord]`: bot token, server, channel, the one user it obeys, when to respond, and whether to skip replies addressed to others. |
| `mattermost.server_url`, `mattermost.bot_token`, `mattermost.channel_id`, `mattermost.user`, `mattermost.listen_mode`, `mattermost.allow_insecure_http` | | none | `[conductor.mattermost]`: server base URL, bot token, channel (empty: direct messages), the one person the bot obeys, what to respond to, and whether a plain-http server off localhost is allowed. |
| `profiles` | []string | `[]` | Deprecated: kept for old configs and ignored; conductors are found through their `meta.json`. |

> **Note:** Each conductor's `heartbeat.sh` honors `[conductor].dir` and self-heals — when you change `dir`, the script content is auto-refreshed by the migration that runs on the next `agent-deck conductor list` / `status` / `setup` / `teardown`. The surface that goes **stale** is the daemon, not the script: the launchd heartbeat plist (and the Linux systemd unit) bakes absolute script/log paths at install time and is regenerated only by `agent-deck conductor setup`. After changing `dir`, re-run `agent-deck conductor setup <name>` per conductor to regenerate and reload the daemon. (A `conductor migrate-dir` helper to automate this is planned.) A `conductor list`/`status` after a dir change will flag a stale heartbeat daemon in its `[migrated]` output.

> **Note:** The Telegram/Slack/Discord/Mattermost bridge daemon (`bridge.py`) now honors `[conductor].dir`: the Go side injects the resolved override into the daemon environment as `AGENT_DECK_CONDUCTOR_DIR`, and the bridge prefers it over its XDG/legacy resolver (#1350). Caveat: the daemon's environment is frozen at install time, so if you change `[conductor].dir` after the bridge is set up, regenerate the bridge daemon (re-run conductor setup, or the planned `conductor migrate-dir`) for the daemon to pick up the new directory.

## [launch] Section

Tool-agnostic spawn settings.

```toml
[launch]
inject_identity = true   # Default: true
context_level = "primer" # none | primer | full — global default (issue #2260)
nest_under_parent = false # Default: false
prompt_suggestions = "children-off" # children-off | on | off
fanout_hint = true       # Default: true
identity_append_file = "~/.config/agent-deck/owner-rules.md" # Default: "" (none)
codex_identity_append = "pointer" # pointer | inline; Default: "pointer"
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `inject_identity` | bool | `true` | Tell every spawned session, through its harness's own instruction mechanism, that it runs inside agent-deck: its session id, title, tool, group, profile, account, parent session and project path, the six most useful `agent-deck` commands, `session current --json` as the way to fetch the live record, and the `===AGENTDECK_DONE===` completion sentinel. The block (under 40 lines) is regenerated from the session record on every start/restart and written to `<data-dir>/agent-deck/runtime/identity/<session-id>/identity.md`; its path is exported as `AGENTDECK_IDENTITY_FILE`. Per-session opt-out: `agent-deck add|launch --no-identity`. `inject_identity = false` is the *global* layer's value only — a `context_level` set on a group or session still overrides it (global < group < session precedence; the per-session `--no-identity` opt-out is the one thing that keeps winning over everything). |
| `context_level` | string | `""` (falls back to `full`) | Global default for how much of the identity block a spawned session's harness receives (issue #2260): `none` (no injection, same as `inject_identity = false`), `primer` (short session-identity block: id/title/tool/parent), or `full` (the complete block `inject_identity` describes). Overridden per group (`[groups."<path>"].context_level`, ancestor-walking) or per session (`agent-deck session set <id> context-level <level>`). Precedence: `--no-identity` (session) > session `context_level` > group `context_level` (nearest ancestor) > global `context_level` > global `inject_identity=false` > default `full`. Inspect what a session actually resolves to with `agent-deck session primer [id]`; `agent-deck config get launch.context_level` prints the global layer only (`none` when `inject_identity = false`). |
| `nest_under_parent` | bool | `false` | What `add` and `launch` do when run from inside a sub-session without `--parent`. `false` keeps the long-standing behaviour: the new session starts top-level, in the group derived from its folder, with no parent link and no note. `true` links it under the calling sub-session's own parent (one hop, never further), picks its group by the same rules as any child of that parent (`add` takes the parent's group; `launch` keeps the folder-derived group unless `--inherit-group` or a worktree child), prints a one-line note on stderr, and records the calling sub-session in a `launched-by` hint next to the `parent` hint (`launch --json` shows both under `hints`; `parent_id` is the session it was actually linked to). With either value, when the calling sub-session is a Claude session, or a `codex` session that is woken for its records (a conductor, or `[inbox] wake_parents = true`), the new session reports to it (`reports_to`, also the `launched-by` hint): its records go to that sub-session's inbox and wake it under the usual gate, never to the sub-session's own parent, and `--no-parent` records no `reports_to`. With `true`, a caller whose parent no longer exists starts top-level with a note instead of failing, a caller whose parent is itself a sub-session is refused naming both ids, and `--no-parent` from a sub-session prints where the session would otherwise have landed. An explicit `--parent <sub-session>` is refused either way (single level only). The `--startup-query` capacity pre-check follows the same rule. |
| `prompt_suggestions` | string | `"children-off"` | Claude Code prompt suggestions (the dim predicted next message Claude paints in an empty composer) in sessions agent-deck launches. `children-off`: a session launched with a parent (a worker, a conductor's child) starts with `CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION=false`; a root session, the kind a person attaches to and drives, is left alone. `on`: agent-deck never sets the variable, so Claude's own `promptSuggestionEnabled` setting decides. `off`: every Claude session starts with suggestions disabled. Also accepts `true`/`false`. Applied at start, restart and resume, on the first launch of a fork (a TUI fork with a parent chosen is a parented session; `session fork` from the CLI or the web makes a root fork) and on a cross-harness switch into Claude (the target keeps the source's parent). See [Prompt suggestions](#prompt-suggestions-in-launched-sessions). |
| `fanout_hint` | bool | `true` | Adds one "Working style" line to the injected identity block of Claude-family sessions (claude and custom tools wrapping it; primer and full levels): "Use a dynamic Workflow (fan-out agents) for every set of independent steps; serial only what must be ordered." Other tools never get it. `false` leaves it out and changes nothing else. It rides on identity injection, so `--no-identity`, `inject_identity = false` or `context_level = "none"` mean no block and no hint. `launch-subagent.sh` appends the same line to the prompt only for a claude child with no identity block (global level `none`) and honours `false` and `--no-fanout-hint`. Also `agent-deck config get/set launch.fanout_hint`. |
| `identity_append_file` | string | `""` | Absolute path on the local host (leading `~/` expanded; relative paths and environment variables are not expanded and skip with a one-time warning) to a plain-text file whose contents are appended to the injected identity block of every spawned session (at both `full` and `primer` context levels). Always read on the local host and treated as literal plain text (control characters other than newline and tab are stripped; NUL and invalid UTF-8 rejected; no shell or template expansion). A missing, non-regular, relative, or unreadable file logs one warning per path and is skipped without failing the launch. Files larger than 8 KiB are truncated at a UTF-8 boundary with a truncation note. On inline-budgeted launches (non-Codex SSH and Docker, local or SSH Codex `-c developer_instructions` with `codex_identity_append = "inline"`), appended text that would exceed the 8 KiB inline launch budget is trimmed or omitted with a clear note and warning so the base identity block is never dropped. When set, the generated per-session identity files are written owner-only (`0600`). That mode does not cover the launch command: Non-Codex SSH and sandboxed launches carry the appended text in their launch command, and so does a local or SSH Codex session with `codex_identity_append = "inline"`, so on a multi-user host without `hidepid` other local users can read it in `ps` and `/proc/<pid>/cmdline`. The same holds for per-session instruction files (`--instructions-file`). Keep secrets out of both. Disabled when identity injection is off (`inject_identity = false`, `context_level = "none"`, or `--no-identity`). Also `agent-deck config get/set launch.identity_append_file`. |
| `codex_identity_append` | string | `"pointer"` | How a local or SSH Codex session receives the `identity_append_file` text and its per-session instruction files (`--instructions-file`). Codex takes the identity block only as a `-c developer_instructions` command-line value, which every user on the host can read in `ps` or `/proc/<pid>/cmdline` (unless `/proc` has `hidepid`). `pointer`: the value keeps the identity block and, instead of that text, one line telling the model to read the owner-only (`0600`) identity file, which holds that text without the 8 KiB inline budget (`identity_append_file` is still cut at 8 KiB, and an instruction file over 32 KiB is only named). `inline`: the text rides in the `-c` value as before, trimmed to the 8 KiB inline budget, and is visible in the process list. Trade-off: with `pointer` the model must read the file with its own tool, a weaker guarantee than text in its developer message; with `inline` the text is in the developer message but exposed on the command line, and what does not fit the budget is left out (reported as `not_delivered`). An older agent-deck ignores this key and puts the text on the command line. Any other value reads as `pointer`. SSH by default and sandboxed Codex in every mode send operator files over stdin and point to the owner-only file through `AGENTDECK_IDENTITY_FILE`. A failed transfer stops launch. No effect without `identity_append_file` or instruction files. Applies on the next start. Also `agent-deck config get/set launch.codex_identity_append`. |

How each harness receives the block (`documentation/HARNESS_IDENTITY.md` has the details):

| Tool | Mechanism | Notes |
|------|-----------|-------|
| `claude` | `--append-system-prompt-file <file>` | fresh, `--resume` and fork spawns; custom `[claude].command` wrappers and `claude <subcommand>` passthrough get the env var only |
| `codex` | `-c developer_instructions="..."` (block inlined as a TOML basic string) | appends to the developer message; a configured `developer_instructions` in that `CODEX_HOME/config.toml` is merged in first; the built-in instructions are never replaced; locally, `identity_append_file` and instruction-file text are replaced by a pointer to the 0600 identity file (`codex_identity_append`); custom codex commands get the env var only |
| `pi` | `--append-system-prompt <file>` | also on `session fork` |
| `gemini` | `--include-directories <dir>` (dir holds `GEMINI.md`) | only when gemini's folder trust is off or a `TRUST_FOLDER` rule in `~/.gemini/trustedFolders.json` covers `<data-dir>/agent-deck/runtime/identity`; otherwise the flag is withheld (the trust dialog would swallow `launch -m`), the pane prints the rule to add, and only the env var is set |
| `opencode` | `OPENCODE_CONFIG_CONTENT={"instructions":["<file>"]}` | merged with your opencode config; skipped (env var only) when you already export `OPENCODE_CONFIG_CONTENT` |
| `copilot` | `COPILOT_CUSTOM_INSTRUCTIONS_DIRS` += `<session dir>/copilot` (holds `AGENTS.md`) | appended to your value |
| anything else (`--cmd`, cursor, crush, hermes, ...) | `AGENTDECK_IDENTITY_FILE` env var only | the file is still written and current; these tools' only knobs would replace your config |

For Codex with operator files, SSH by default transfers the block without prompting to `~/.local/share/agent-deck/identity/<id>/identity.md`. Docker uses `/tmp/agent-deck-identity-<id>/identity.md` on its writable tmpfs. The override points to `$AGENTDECK_IDENTITY_FILE`. A failed transfer stops the launch.

For inline delivery, SSH and Docker-sandboxed sessions get the block too: claude/pi/omp as inline `--append-system-prompt` text, codex as an override when no operator files are present or SSH inline mode is selected (over SSH without merging the remote's own `developer_instructions`), and the file is written where the harness runs (`$XDG_RUNTIME_DIR/agent-deck/identity/<id>/identity.md`, else `~/.local/share/agent-deck/identity/<id>/identity.md`) with `AGENTDECK_IDENTITY_FILE` pointing at it; gemini stays env-only there. The SSH payload runs under `bash -c` on the remote (fish/csh login shells work; bash is required, so an sh-only remote such as Alpine/busybox is a known limit), and the identity payload is capped at 8 KB (codex drops its override first, then the block is skipped for that spawn).

### Prompt suggestions in launched sessions

Precedence, most specific first: the session override (`agent-deck session set <id> prompt-suggestions children-off|on|off`, empty clears it) > `[profiles.<active-profile>.claude].prompt_suggestions` > `[launch].prompt_suggestions` > `children-off`. A malformed value at any layer is ignored and the next layer decides. Changes take effect on the session's next start or restart. `agent-deck config set launch.prompt_suggestions off` writes the global key.

`children-off` treats a session as a child when it has a parent link or reports to the session that launched it (`reports_to`, set when a Claude sub-session, or a `codex` sub-session that `wake_parents` or a conductor title makes wakeable, launches it, with `[launch] nest_under_parent` on or off). A worker launched with `--no-parent`, or one a shell or other non-Claude sub-session launches while `nest_under_parent = false`, is a root session and keeps suggestions on; set `off` globally or per profile if you want those off too. The per-session override is not copied to a fork or to a cross-harness switch target: the new session follows the profile, `[launch]` and `children-off` rules.

```toml
[launch]
prompt_suggestions = "children-off"   # default: workers and children start with suggestions off

[profiles.personal.claude]
prompt_suggestions = "on"             # keep Claude's own setting for every session of this profile
```

Turning suggestions off is a convenience, not the safety net. A Claude Code plugin with a `prompt.suggest` hook can still paint ghost text whatever these settings say, so the send guard stays on everywhere: automated sends treat a suggestion as an empty composer, never press a bare Enter at one, and `session send-keys --enter` / `--named-key Tab|Right` (any spelling tmux accepts) press Escape and then refuse while one is shown.

## [logs] Section

Session log file management.

```toml
[logs]
max_size_mb = 10        # Max size before truncation
max_lines = 10000       # Lines to keep when truncating
remove_orphans = true   # Delete logs for removed sessions
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `max_size_mb` | int | `10` | Max log file size in MB. |
| `max_lines` | int | `10000` | Lines to keep after truncation. |
| `remove_orphans` | bool | `true` | Clean up logs for deleted sessions. |

**Logs location:** `~/.local/share/agent-deck/logs/<tmux session name>.log` (the XDG data dir; the legacy `~/.agent-deck/logs/` is only a fallback)

## [updates] Section

Auto-update settings.

```toml
[updates]
auto_update = false           # Offer to install on TUI startup
auto_update_remotes = true    # Keep older remotes on the controller's version (false opts out)
auto_install = true           # Install unattended (TUI check + timer)
auto_restart = true           # Restart in place after an install
check_enabled = true          # Automatic update checks and installs (false = none)
check_interval_hours = 24     # Legacy throttle for the byte-pushing sweep only
check_interval = "90s"        # How often every daemon/TUI polls GitHub for a new release
sweep_remotes = false         # Push bytes to remotes after an install (default: nudge instead)
manage_timer = true           # Install and heal the update timer automatically
notify_in_cli = true          # Show in CLI commands
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `auto_update_remotes` | bool | `true` | Keep configured remotes on the controller's version: after a successful `agent-deck update`, and in the background on TUI startup (at most once per `check_interval_hours`), every remote whose `agent-deck version` is older than the controller's gets the same verified binary deploy as `agent-deck remote update --all`. Never prompts, never blocks the TUI; a remote that fails stays on its version and is logged. Remotes without a reachable binary, or whose `agent-deck version` is not a version string, are skipped (install them once with `agent-deck remote update <name>`), and a release that is not newer than what the remote runs is never deployed, so the fallback from a tag without a release to the latest release cannot downgrade a remote. A pre-release controller (`1.16.4-preview.abc`) counts as older than release `1.16.4`, so it never pushes onto a remote already on that release. Set `auto_update_remotes = false` to opt out and be prompted after `agent-deck update` instead. This is the startup-only sweep; the always-on nudge below is separate and unaffected by this key. |
| `auto_update` | bool | `false` | Offer to install an available update (Y/n prompt) before the TUI opens. |
| `auto_install` | bool | `true` | Install an available update unattended, from the TUI's periodic check and from the `agent-deck update --install-timer` job (launchd on macOS, systemd on Linux). `false` opts out; `agent-deck update` then only runs by hand. |
| `auto_restart` | bool | `true` | Once a newer binary is on disk, re-exec the running process in place (TUI: from the home screen when no dialog or session action is in flight; `web --no-tui` and daemons: at an idle point). `false` keeps the "installed, press ctrl+t to restart" notice instead. |
| `check_enabled` | bool | `true` | Automatic update checks and installs. `false` turns off every automatic path (TUI, `web --no-tui`, `notify-daemon`, the daily timer, remote nudges, timer heal, remote sweep); `agent-deck update` still works. A `config.toml` that does not parse, or that agent-deck cannot reach (a config dir it cannot search, an unknown `HOME`), keeps them off too, until it can be read. The key is per host: what a controller pushes to its remotes follows the controller's `[updates]`, not the remote's. There is one daily timer per user, and it reads one `config.toml`: with a custom absolute `XDG_CONFIG_HOME`, `--install-timer` and a new install write it into the timer's environment (systemd `Environment=`, launchd `EnvironmentVariables`). With `false` (or an unreadable file), the automatic runs that still happen (the TUI and `web --no-tui` once per process, the timer's own run, notify-daemon start and `--ensure-timer`) check and install nothing, but when the installed timer reads another `config.toml` that does not turn updates off (for example `~/.config/agent-deck/config.toml` while you use a custom `XDG_CONFIG_HOME`, or the reverse), they rewrite its service (or plist) so it reads this one, keeping a backup of the old file; nothing else changes, and an inactive timer stays inactive. An automatic run never points the timer away from a `config.toml` that turns updates off; with updates on, the heal only adds a custom `XDG_CONFIG_HOME` to a timer that has none. `manage_timer = false`, a dev build and a test, CI or script-driven process leave the timer as it is; on macOS the timer's own run never rewrites its loaded plist (it would unload itself), so the next run outside it does. To choose by hand, run `agent-deck update --install-timer` from the environment you want, or remove the timer with `--uninstall-timer`. A value with a newline, another control character, a Unicode noncharacter or bytes that are not UTF-8 is refused and nothing is written. The other background services agent-deck writes (the notify daemon, the conductor bridge and heartbeat, and the standing-orders tick) carry a custom absolute `XDG_CONFIG_HOME` the same way, so they read the same `config.toml` as the run that set them up; With `false`, the same automatic runs also point one written by an older version (notify daemon, conductor heartbeat, standing-orders tick) that reads another, updates-on `config.toml` at this one: one `XDG_CONFIG_HOME` line or entry is added, the old file is kept as a backup, nothing is installed; systemd reloads and restarts only a unit that is running, launchd reloads only a loaded plist (never from inside that job, never from the Background domain). The timer check also reads the service's `<unit>.d/*.conf` drop-ins in the user unit dir, and a repoint moves a drop-in that overrides `XDG_CONFIG_HOME` to a backup. After turning updates off under a custom config folder, run `agent-deck conductor setup` once from that environment, so every service is written fresh, then restart the notify daemon so it picks up the new environment (Linux: `systemctl --user restart agent-deck-transition-notifier`; macOS: `launchctl kickstart -k gui/$(id -u)/com.agentdeck.transition-notifier`). With `false`, an active hand-made `agentdeck-autoupdate.timer` in `~/.config/systemd/user` whose service reads another, updates-on `config.toml` is stopped (`systemctl --user disable --now`, its files kept), since it cannot be pointed at this one; and an updates-on run that repairs a timer whose pinned binary is gone keeps the `XDG_CONFIG_HOME` the old service passed when that `config.toml` turns updates off. |
| `check_interval_hours` | int | `24` | Hours between runs of the legacy byte-pushing sweep (`auto_update_remotes`'s throttle). Unrelated to `check_interval` below. |
| `check_interval` | duration string | `"90s"` | How often every agent-deck daemon/TUI polls the GitHub releases endpoint for a new release. It reads the latest tag from [GitHub Releases](https://github.com/asheshgoplani/agent-deck/releases/latest) and looks for the platform archive in `checksums.txt`. A tag alone does not trigger an install. Every install verifies the archive against the published SHA-256 checksum. The REST API supplies the optional releases-behind count and serves as a fallback. A rate limit pauses API calls across checks and nudges until reset, while web discovery can continue. Only `api.github.com` receives a token, if available from `GITHUB_TOKEN`, `GH_TOKEN`, `gh auth token` or the agent-deck secret store. |
| `sweep_remotes` | bool | `false` | Push the controller's binary bytes onto every configured remote after an unattended install (the pre-nudge model, see "Nudging remotes" below). Off by default: remotes are nudged instead and pull the release themselves. `agent-deck remote update <host>` is unaffected either way — it always pulls onto the named remote by hand. |
| `manage_timer` | bool | `true` | Let agent-deck install and heal its own update timer (launchd on macOS, systemd `--user` on Linux) without a separate `update --install-timer`: `update --unattended` (the timer, the TUI's install run, a controller's nudge), the TUI's periodic check (once per process), the notify daemon at start (once) and `remote update` (the remote's `update --ensure-timer`) install it where none is active, re-enable an inactive one and migrate a hand-made `agentdeck-autoupdate.timer` (see "Timer" below). Skipped on a host without a systemd user session or launchd GUI domain, for a binary outside an install directory (a dev build), and in a test, CI or script-driven process; on macOS the automatic path never replaces a loaded plist, except to point the timer at another `config.toml` as `check_enabled` describes (with a backup, never from inside the timer's own run). `false` leaves the timer to `update --install-timer` / `--uninstall-timer` by hand (an uninstall with this on says the next run puts it back). |
| `notify_in_cli` | bool | `true` | Show updates in CLI (not just TUI). |

**Release origin.** Web discovery uses only the HTTPS release pages for `asheshgoplani/agent-deck`. Archives and checksums start at this repository and may redirect to GitHub’s release asset hosts. Leave `AGENTDECK_GITHUB_API_BASE_URL` unset for normal updates. For a sandbox REST fixture, use an absolute HTTPS base URL without credentials, a query or a fragment. HTTP and malformed values cause an error without contacting the fixture or falling back to GitHub. A different API disables web discovery and cannot change the allowed download origins.

**Nudging remotes.** After an unattended install or a check that finds the controller current, the controller asks each unpaused remote to check now. It launches `agent-deck update --check-now` over SSH, using `agent-deck update --unattended` for older or unknown versions. Both commands run in the background. The controller waits up to 10 seconds per launch. Each remote downloads and verifies its own release. Set `sweep_remotes = true` to also push the verified binary directly.

On a remote with retry support, either command checks up to eight times within a 70-minute retry budget. It waits for a reported API reset or backs off from 30 seconds to 10 minutes for other failures. A nudge clears the cached version and preserves the API reset time. Processes sharing the cache also pause REST calls during short retries. During regular polls, the remote searches the last 64 KiB of its own update log for the requested run ID. It sends only the matching event with its time, run ID, trigger, status and any validated version or reason code. Raw diagnostics stay on the remote. The controller validates the result again. Polling stops at a terminal result or after 110 minutes, allowing time for the download. Older remotes without filtered reporting retain their launch status. The controller stores only status labels, validated release versions and timing with the launch record in a private file (mode `0600`). See `agent-deck update --check --json` for `remote_nudges`.

**Timer.** `agent-deck update --install-timer` schedules `agent-deck update --unattended --trigger timer` once a day: a launchd agent (`~/Library/LaunchAgents/com.agentdeck.autoupdate.plist`, 07:MM local time with a minute drawn at random at install time, since launchd has no `RandomizedDelaySec`) on macOS, or a systemd user timer (`agent-deck-autoupdate.timer`, `OnCalendar=daily`, `RandomizedDelaySec=1h`, `Persistent=true`) on Linux. This daily run is now a backstop, not the primary path: any long-running agent-deck process (an open TUI, `web --no-tui`, `notify-daemon`) already polls every `check_interval` on its own and installs the moment a release appears. The unattended run honours `auto_install`, never runs Homebrew, takes `<cache dir>/update.lock` so it cannot collide with another run (single-flight; a run whose holder process has died is detected and the lock recovered automatically), and afterwards nudges every configured remote (using a background pull for one that predates the nudge) and, only with `sweep_remotes` on, also runs the old push-based sweep. A hand-made `agentdeck-autoupdate.timer`/`.service` pair (no hyphen, found in `~/.config/systemd/user` or wherever `systemctl --user cat` says it lives) is reported as kind `systemd-legacy` with `legacy_unit`, never as "not installed", and `--install-timer` or the automatic heal (`manage_timer`) migrates it: the canonical pair is written, enabled and verified first, then the legacy timer is disabled (`systemctl --user disable --now`) and both legacy files are moved to `<file>.bak-agentdeck-<UTC timestamp>` beside them; one line is printed (`migrated legacy timer agentdeck-autoupdate.timer -> agent-deck-autoupdate.timer`). An active timer whose unit files match what this binary would write is left alone, so `--install-timer` and `--ensure-timer` are idempotent (on macOS the plist's existing minute is kept). The automatic heal never rewrites an active canonical timer, so an owner's edit to it survives; it rewrites the pair only when the service is missing, pins a binary that is gone, or does not carry this run's custom `XDG_CONFIG_HOME`, and every rewrite moves the replaced file to a `.bak-agentdeck-<UTC timestamp>` backup first. A legacy unit in a directory this user cannot write is stopped if active and otherwise left in place with a note, and a lone legacy `.service` is backed up like the pair. `--timer-status [--json]`, `--ensure-timer [--json]`, `--uninstall-timer` and `--dry-run` round it out; `agent-deck update --check --json` reports the timer state alongside these settings, plus `remote_nudges` (each configured remote's latest nudge: `remote`, `asked_version`, `ok`, `outcome` nudged/fallback/failed or the remote's own installed/current/skipped/retrying/running/failed outcome once observed from its `update.log` on the next poll, `error`, `at`, plus optional `remote_outcome`, `remote_version`, `remote_detail`, `remote_at`, from `runtime/remote-nudges.json`; omitted on a host that never nudged), `on_disk` (the version of the binary at the executable's path) and `running_tuis` (every open TUI's pid, version, `outdated`, `ticking`, `attached`, `attached_since`, `restart_state` and `block_reason`, from the heartbeat each TUI writes to `<cache dir>/tui/<pid>.json`; while a TUI is attached to a session its loop does not tick, so a worker off the loop keeps the file fresh and reports `attached: true` with `ticking: false`, and auto-update resumes on detach; not ticking and not attached means hung). Every unattended run also appends to `<cache dir>/update.log` (trigger, pid, ppid, launchd service, version on each line). On macOS the run re-registers the `com.agentdeck.*` launch agents that run the binary, except the one it runs inside itself, which goes to `<cache dir>/launchd-rebootstrap-pending.json` for the next run outside it (or is settled by that service itself when launchd starts it again on the new binary, as the notify daemon does at start); an agent that was booted out and never came back is kept there too (with its attempts) and retried by every later run, and `agent-deck update --check --json` lists the marker as `pending_launch_agents` (label, reason, since, attempts, last_error, and `disabled: true` with reason `disabled` for an agent launchd has disabled). An agent on launchd's disabled list (`launchctl print-disabled gui/<uid>`) is never booted out, bootstrapped or kept pending: the run prints one line with the `launchctl enable gui/<uid>/<label>` command that brings it back and drops any marker entry for it. **Stale PATH copies.** An older `agent-deck` earlier on `PATH` than the binary that updates (for example a root-owned `/usr/local/bin/agent-deck` symlink to an old build in front of `~/.local/bin`) keeps shells, hooks and scripts on the old release. `agent-deck update` after an interactive or `--version` install, `update --check`, `doctor` and a TUI that restarted into a new version each print one warning per copy with its path, symlink target, both versions and the fix: the `rm` command (with `sudo` when its directory is not writable by you, and only the symlink is removed), or for a copy that looks package-managed (Homebrew, Nix, asdf, mise, snap, `/usr/bin`) removing or upgrading it with that package manager, or the `export PATH=...` line that puts the updated binary first. `update --unattended` does not scan: the timer and a controller's nudge run with their own PATH, not your shell's. `update --check --json` and `doctor --json` list them as `shadowed_by` (`path`, `target`, `version`, `installed`, `installed_path`, `installed_on_path`, `needs_sudo`, `remove`, `reorder`, `managed_by`). Copies of the same or a newer version are not reported; the same file reached through two PATH entries is listed once. Version probes are bounded (10 s each, 15 s per scan); a copy not probed in time shows as unknown version. On Windows the scan finds nothing (it looks for executable permission bits). agent-deck never removes or replaces a copy itself.

**When the automatic paths stay quiet.** `auto_install` and `auto_restart` are for a person's deck. Neither fires, whatever the config says, when the process runs under `go test`, when `AGENTDECK_SKIP_UPDATE_CHECK` is set, when `CI` is truthy, when an `AGENTDECK_TEST_*` marker is in the environment, or (TUI only) when stdin or stdout is not a terminal. Headless daemons (`web --no-tui`, `remote-agent`) keep their idle-point restart for real deployments but honour the same environment markers. The reason is logged once at startup (`auto_update_suppressed`), the banner then offers the keys instead of promising a restart, and `ctrl+y` / `ctrl+t` and the explicit `agent-deck update` commands keep working. Scripts that drive `agent-deck` and must never see an unattended install set `AGENTDECK_SKIP_UPDATE_CHECK=1`; the repository's CI workflows do so once per workflow.

**macOS launchd hygiene.** macOS ties a launch agent's code identity to the file at its program path, so any `com.agentdeck.*` agent that runs the agent-deck binary (for example `notify-daemon` or `web --no-tui`) crash-loops with `EX_CONFIG` after that file is replaced. Every install path therefore boots those agents out and bootstraps them again, then checks they are running; a failure exits 1 and prints the `launchctl` commands to run by hand. The timer's own plist runs `/bin/sh` and is never touched. The unattended flow refuses to install at all when `launchctl print gui/<uid>` does not work, so the binary is never replaced without the follow-up.

## [sessions] Section

Idle sessions move onto a newer Claude Code or Codex CLI build by themselves.

```toml
[sessions]
auto_refresh_idle_builds = true   # default; false opts out

[profiles.work.sessions]
auto_refresh_idle_builds = false  # per-profile override (wins over [sessions])

[conductors.ops.sessions]
auto_refresh_idle_builds = true   # conductors only take part when opted in
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `auto_refresh_idle_builds` | bool | `true` (conductors: `false`) | A session is on an older build when the binary its tool command resolves to (symlinks followed) was installed after the session last started. The notify daemon then restarts it with `agent-deck session restart --if-idle`, which resumes its conversation. See below for which sessions qualify. Set it to `false` in `[sessions]` or `[profiles.<name>.sessions]` to opt out. Conductors are excluded unless `[conductors.<name>.sessions]` sets it to `true`. |

**Which sessions qualify.** Only a local `claude` or `codex` session that is idle at an empty prompt:
- status waiting or idle
- no open question, menu or dialog
- no background work (workflows, agents, shells, monitors, Codex background terminals)
- an empty composer
- no client attached
- no auth hold
- a conversation id to resume
- no in-Claude timer a restart would cancel: a `CronCreate` with no later `CronDelete`, a `ScheduleWakeup` that has not fired yet, or a `Monitor` that is persistent or still within its timeout. These are read from the transcript; an unreadable transcript counts as a timer.

The session must stay like that for 5 minutes. An opted-in conductor must stay like that for 10 minutes, and its restart sends no recovery turn.

**Never refreshed:**
- SSH, sandbox and wrapper sessions, whose binary is not the local one. Detecting a newer build on the remote or in the container is not implemented.
- A Codex session whose status the daemon did not probe itself on that pass. While a TUI is open the TUI owns the status, so nothing knows the Codex session's background state.
- A command that is not a plain executable, such as an alias or `FOO=1 claude`.

**Limits.**
- `--if-idle` re-checks the session under the send lock right before the restart. A session that became busy is skipped and tried again after a fresh dwell.
- One session restarts at a time per profile, at least 30 s apart.
- Each session gets at most one attempt per build. A build is identified by path, inode, size and mtime, so a chmod is not a new build. Attempts are kept in `<data dir>/runtime/idle-build-refresh.json`.
- Two failed restarts in a row (for example, a broken login) stop refreshes in that profile for the rest of the day, and that is logged too.
- Every attempt writes one JSON line to `<data dir>/logs/idle-build-refresh.log`.
- The pass stays off under `go test`, when `CI` is truthy, when `AGENTDECK_SKIP_UPDATE_CHECK` is set, or when any `AGENTDECK_TEST_*` marker is present, like the other automatic update paths.

### Wait timer (`wait_timeout`)

A Claude session that has waited on you longer than its wait timeout takes the recommended option of the question on screen. Off by default.

```toml
[sessions]
wait_timeout = "5m"   # Go duration, at least 1m; empty, "0" or "off" = off (default)
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `wait_timeout` | duration string | off | Default for every session without its own value. Per session: `agent-deck session set <id> wait-timeout 5m` (`off` disables it for that session, `""` falls back to this key), or the "Wait timer" row of Edit Session (`Shift+P`). An invalid or sub-minute value here counts as off. |

**What it answers.** Only a numbered Claude question picker (`AskUserQuestion`) that:
- passes the same guard as the hands-free account-switch settle first (`ClassifySettlePane`): a tool permission or approval prompt, folder trust, the bypass-permissions warning, a login screen or any first-start screen is never answered
- is the only menu and the last thing on screen, single-select, one question (not a multi-question form)
- has exactly one option ending in `(Recommended)`, and the cursor is already on it
- does not mention permissions, trust, credentials (password, token, API key, login) or a destructive or outward action (delete, remove, force, reset, push, deploy, publish, release, merge, commit, install, kill, truncate, migrate, prod/production, revert, rollback, send, email, upload, shutdown, disable, revoke, rotate, chmod, terminate, format, purge, payment) anywhere in the question or options

Anything else is left alone: nothing is sent.

**When.** The session must be in the waiting status, with no terminal client attached (an attached client means a person is at the prompt; agent-deck's own control-mode clients do not count), checked again right before the key, showing the same prompt (question, options and cursor) for the whole timeout. The session leaving waiting, the prompt changing (you answered it, a new question, the cursor moved) or a client attaching resets the timer. At the timeout the pane is read again, and only when it still shows the same prompt with the dialog owning the keyboard does agent-deck send one `Enter`; it never sends arrows, and never a bare `Enter` to a composer. Each prompt is answered at most once.

**Not timed.** A question you already looked at: once you open or acknowledge the session, its status is idle rather than waiting, so that question is never answered for you. A question with a background task or workflow progress line below it (the picker is then not the last thing on screen). Both fail safe: nothing is sent.

**Mind auto modes.** The answer goes to the model, not to a permission prompt; in a session started with skip-permissions or an auto permission mode, the model can then act on it without asking. The deny list above keeps destructive and outward-facing questions out, but turn the timer on only for sessions whose questions you would let go to the recommended option anyway.

The key is `[sessions] wait_timeout` (the existing `[sessions]` section, next to `auto_refresh_idle_builds`); a `[session]` table is not read.

**Where it runs.** In the TUI's status sweep, only in the primary TUI (one process per host answers, so a prompt never gets two keys); a headless `web --no-tui` does not run it, so close-the-laptop setups need a TUI open.

**Log.** Every choice writes one line to `<data dir>/logs/session-lifecycle.jsonl` with action `wait-timeout-default-chosen` and a reason such as `kind=recommended-option option="1. SQLite (Recommended)" question="Which storage backend?" waited=5m2s timeout=5m0s`, and a `wait_timer_chose_default` record (instance id, title, prompt kind, question, option, waited, timeout) to the debug log.

## [instances] Section

How many dashboards a profile runs, and how you get back to one.

```toml
[instances]
allow_multiple = false       # One dashboard per profile (default)
dashboard_in_tmux = false    # Opt-in: run the dashboard in tmux so agent-deck reattaches to it
follow_cwd_on_attach = false
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `allow_multiple` | bool | `false` | `false`: one dashboard per profile. Starting a second one stops at "agent-deck is already running for this profile", with the running dashboard's pid, start time and terminal. On a terminal it asks **Stop it and open the dashboard here? [y/N]**: yes stops the old dashboard with its normal shutdown (SIGTERM; sessions keep running in tmux) and opens the dashboard here; if it has not stopped after 10 seconds you are asked again before it is force-stopped. Only a process that is agent-deck is offered. `true`: several dashboards can run; only the first manages the notification bar. |
| `dashboard_in_tmux` | bool | `false` | Run the dashboard inside its own small tmux server (`tmux -L agent-deck-ui`, session `deck-<profile>`), started without your `~/.tmux.conf`, with no prefix key and no status line. Typing `agent-deck` again from any plain shell attaches to that same running dashboard, for example after a dropped ssh connection. The newest terminal takes it over: the previous terminal is detached, so two terminals never share or fight over one dashboard. Quitting the dashboard ends the host session. Applies only when `agent-deck` is started outside tmux and `allow_multiple` is off. A dashboard already running from before you turned this on is offered for takeover, and the next one starts in tmux. |
| `follow_cwd_on_attach` | bool | `false` | After returning from an attached session, update its project path from tmux's `pane_current_path`. |

## [interval_hooks.*] Section

Run shell commands on a wall-clock interval while the TUI is running,
independent of session activity — a general-purpose "cron inside the TUI."
Each hook is a named table under `[interval_hooks]`. The command runs via
`bash -lc`. Typical uses: a periodic sync, a health probe, or a poll that
dispatches work to sessions with `agent-deck session send` / `session start`.

```toml
[interval_hooks.heartbeat]
command = "echo tick >> ~/agentdeck-heartbeat.log"
interval_seconds = 60         # cadence between runs (clamped 5..86400)

[interval_hooks.dispatch]
command = "~/bin/route-ready-tasks.sh"
interval_seconds = 30
timeout_seconds = 20          # kill a run exceeding this (clamped 1..interval)
run_at_startup = true         # also run once immediately on TUI start
enabled = true                # set false to keep the config but pause it
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `command` | string | `""` | Shell command run each tick via `bash -lc`. A hook with no command never runs. |
| `interval_seconds` | int | `60` | Seconds between runs. Clamped to `[5, 86400]`. Re-read each tick, so edits apply live. |
| `timeout_seconds` | int | `min(30, interval)` | Per-run timeout; a run exceeding it is killed so a wedged command can't pile up. Clamped to `[1, interval_seconds]`. The command runs in its own process group, so on timeout the whole group is killed — a hook that forks children (or daemonizes) can't outlive its slot. |
| `run_at_startup` | bool | `false` | Run the command once immediately on TUI start, before the first interval. |
| `enabled` | bool | `true` when `command` set | Gate the hook. Set `false` to keep the config but pause it. |

Notes:
- Overlapping runs of the *same* hook are skipped: if a run is still going when the next tick fires, that tick is dropped (logged, not stacked).
- **Live config changes:** a supervisor rescans `config.toml` about every 15s, so you can add, remove, pause (`enabled = false`), or re-enable a hook without restarting the TUI — changes take effect within one rescan. A live hook's own `command` / `interval_seconds` edits are picked up on its next tick. (No restart is required for any of these.)
- Each run is logged: failures (non-zero exit) at WARN with truncated output, successes at INFO. A hook is never allowed to crash the TUI (each runs in a panic-recovering goroutine).

## [display] Section

Rendering and display settings.

```toml
[display]
full_repaint = false                              # Force full screen clear every render (for terminals with grapheme issues)
default_filter = "active"                         # Initial status filter: "", "active", "running", "waiting", "idle", "error"
active_filter_label = "Open"                      # Label for the active filter pill (default: "Open")
active_filter_excludes = ["error", "stopped"]     # Statuses the % "Open" filter hides (default: ["error", "stopped"])
hide_default_tool_badge = false                   # Hide the row tool badge for sessions running default_tool (claude when unset)
show_pane_titles = false                          # Show the pane title (task description) on every row, not just the selected one
include_cwd_prefix = true                         # Prefix titles with "[<cwd-basename>]"
title_format = "{group}/{name}"                   # Template the terminal title (unset by default); placeholders {group} {project} {name}; overrides include_cwd_prefix
```

These filter settings also support `config get/set/schema --json`. For example:

```sh
agent-deck config set display.active_filter_excludes error,stopped --json
agent-deck config set display.default_filter active --json
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `full_repaint` | bool | `false` | Force full redraws (fix for Ghostty 1.3+ drift). Also via `AGENTDECK_REPAINT=full`. |
| `default_filter` | string | `""` | Status filter applied on TUI startup. `"active"` engages the configurable Open filter. Concrete status filters auto-clear if no sessions match; `active` remains selected even when empty. |
| `active_filter_label` | string | `"Open"` | Label shown on the filter pill when active filter is engaged (e.g., "Active", "Live", "Open"). |
| `active_filter_excludes` | []string | `["error", "stopped"]` | Statuses hidden when the `%` "Open" filter is engaged. Default matches the original hardcoded behavior. Valid values: `running`, `waiting`, `idle`, `error`, `starting`, `stopped`. Unknown entries are dropped silently; if the resulting list is empty the default applies. **Set to `["error"]`** to keep stopped/closed sessions visible while still hiding errors — fixes the over-broad "Open" semantics where closed sessions disappeared from view. Extend with `idle` for an aggressive "show only running/waiting" definition of open. When the list keeps `stopped` visible, `%` cycles All → Open → Open with stopped also hidden → All. The selected step is saved across TUI restarts. |
| `hide_default_tool_badge` | bool | `false` | Drops the tool badge on session rows whose tool matches the top-level `default_tool` (or `claude` when `default_tool` is unset, the same tool new sessions start with), whatever the session's status or archive state. Sessions on any other tool keep their badge, so they stand out. Applies to local and remote rows in the classic list and to inline tool markers in one-line embedded sidebar cards (`sidebar_density = "minimal"`, or `"auto"` when it resolves to one line). Remote rows compare against this deck's `default_tool`. Tool names on metadata lines in two- and three-line cards remain visible. Changing `default_tool` in the Settings panel (`S`) takes effect on save. |
| `show_pane_titles` | bool | `false` | Shows the dim tmux pane-title (task description) suffix on every session row instead of only the selected row. Also toggleable in the TUI Settings panel (`S`) under **DISPLAY**. |
| `include_cwd_prefix` | bool | `true` | Show the working-directory prefix (`[<cwd-basename>]`) on session rows/titles. Set `false` to show only the session title. (v1.9.46) |
| `title_format` | string | `""` | Template for the outer terminal window/tab title using `{group}`, `{project}`, and `{name}` placeholders (e.g. `"{group}/{name}"`). Re-renders live on rename and move-to-group. When unset, the historical `[<project>] <name>` format (and the `include_cwd_prefix` toggle) applies; when set, it takes precedence over `include_cwd_prefix`. |

## [preview] Section

What the TUI's preview pane shows.

```toml
[preview]
show_output = true
show_notes = false
show_analytics = false
notes_output_split = 0.33

[preview.analytics]
show_context_bar = true
show_tokens = false
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `show_output` | bool | `true` | Terminal output (and the launch animation) in the preview pane. |
| `show_notes` | bool | `false` | The session notes section. |
| `show_analytics` | bool | `false` | The analytics panel for Claude sessions. |
| `notes_output_split` | float | `0.33` | Share of the pane reserved for notes when output is shown too (0.1-0.9). |
| `analytics.show_context_bar` | bool | `true` | Context window usage bar. |
| `analytics.show_tokens` | bool | `false` | Token breakdown (in, out, cache, total). |
| `analytics.show_cost` | bool | `false` | Estimated cost. |
| `analytics.show_session_info` | bool | `false` | Duration, turns and start time. |
| `analytics.show_tools` | bool | `false` | Top tool calls. |

## [terminal] Section

Sequences agent-deck writes to your own terminal, outside tmux.

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `iterm_badge` | bool | `false` (opt-in) | Sets the iTerm2 badge to the attached session's title while attached and follows Claude renames. No-op outside iTerm2. `AGENTDECK_ITERM_BADGE=1`/`0` overrides it. |

## [ui] Section

TUI behavior settings, including new-session tool picker visibility (TUI + web). The picker keys are display filters only — CLI launch and existing sessions are unaffected.

```toml
[ui]
footer = "full"                               # Footer hint bar: "full", "curated", "compact", "minimal"
embedded_terminal = true                      # Opt in to the persistent sidebar + interactive tmux pane
sidebar_density = "compact"                   # Embedded sidebar lines per session: "full", "compact", "minimal", "auto"
hidden_tools = ["gemini", "opencode", "pi"]   # Denylist: hide these from the picker
show_only_installed_tools = true              # Also hide tools not found on PATH
new_session_enter_advances = true             # Opt IN: Enter walks the new-session form; Create button or Ctrl+S creates
attach_on_create = true                       # Opt IN: instantly attach to a newly created session
active_includes_idle = true                   # Opt IN: active-on-top view keeps idle sessions with a live pane on top
search_remote_sessions = true                 # Opt IN: `/` search also finds remote sessions
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `footer` | string | `"full"` | Style of the bottom hint bar: `"full"` (default, the historic verbose bar), `"curated"`, `"compact"`, or `"minimal"`. (v1.9.49) |
| `embedded_terminal` | bool | `false` | Opt in to a persistent compact session sidebar with an interactive tmux terminal in the dashboard. **Enter** focuses the embedded terminal, **Alt+Enter** keeps the full-screen attach path, **Ctrl+Alt+B** toggles the sidebar while focused, and **Ctrl+Q** returns to the dashboard without stopping the session. Also toggleable in TUI Settings under **INTERFACE**; changes apply at the next launch. From a focused embedded local pane, an explicitly configured session-switcher chord opens the picker; **Enter** confirms the highlight, with no idle auto-commit. |
| `sidebar_density` | string | `"compact"` | Lines each session occupies in the embedded-layout sidebar: `"compact"` (identity line plus one metadata line), `"full"` (two metadata lines), `"minimal"` (one line, with the tool marker inline), or `"auto"` (the widest of the three that still fits every visible session on screen, recomputed as groups open and close). Ignored by the classic layout. Also selectable in TUI Settings under **INTERFACE**. |
| `hidden_tools` | []string | `[]` | Tool names to hide from the new-session picker. `shell` is always shown and cannot be hidden. Unknown names log a warning and are ignored. Edit via TUI **Settings (`S`) → Visible tools…** or by hand in `config.toml`. |
| `show_only_installed_tools` | bool | `false` | When `true`, hides built-in and custom tools whose command does not resolve on the host `PATH`. `shell` stays visible. If nothing else resolves, the picker falls back to showing all tools with a one-line hint. Toggle in TUI Settings under **TOOL PICKER**. |
| `new_session_enter_advances` | bool | `false` | Controls what **Enter** does in the new-session dialog. Default `false`: Enter **creates** the session from any row with the defaults already filled in (an empty name becomes the folder name); Tab/↓ move between rows, and a wrong required field takes focus with the reason. Set `true` to walk the form instead: Enter advances to the next row and only the trailing **[ Create session ]** button creates. **Ctrl+S** creates from any field in both modes. |
| `attach_on_create` | bool | `false` | When `true`, creating a session in the TUI (`n` new-session dialog) **immediately attaches** to the new session's pane instead of only moving the cursor to it — "instantly open". Default `false`: today's select-only behavior (press **Enter** to attach). Does not affect the CLI; `agent-deck add` / `session start` attach only with an explicit `--attach`. |
| `active_includes_idle` | bool | `false` | Changes what the active-on-top view (`t`) treats as active. Default `false`: running, waiting and starting sessions sit on top and idle sessions sink below the `idle / done` divider. When `true` (#2452), an idle session whose tmux pane is still alive stays on top too, so the sessions you are juggling no longer jump to the bottom each time one goes idle; only sessions without a live pane (stopped, error, queued) sink, the divider reads `stopped / done`, and a group repeated below it is suffixed `(stopped)`. Pins still win over the split, and the populated-on-top view is unaffected. Read at startup. TUI only: the CLI and web UI have no active-on-top view. |
| `search_remote_sessions` | bool | `false` | When `true`, the TUI's `/` search also lists the sessions of every configured remote, each row ending in `@<remote>`. They match like local ones (title, path, tool, status words, which follow the status filter's buckets) and are ranked with them: closer matches first, and on equal matches local sessions before remote ones, remotes in name order. Remote results refresh while the search is open. **Enter** on one moves the cursor to its row under the remote, unfolding the remote and group headers and clearing a filter that hides it. Archived remote sessions are left out, and so are all remote sessions in the in-group search. Default `false`: `/` searches local sessions only. Read at startup and when TUI Settings saves. `G`, the web UI and the CLI are unaffected. |
| `remote_session_refresh_secs` | int | `15` | How often the TUI re-fetches each remote's session list over SSH, in seconds (5-300). |

Filters compose: `hidden_tools` is applied first, then `show_only_installed_tools` (when enabled).

### [ui.remote_preview] Section

Controls which fields the remote preview panel (right side, when a `remotes/<name>` host row is selected) shows, and in what order.

```toml
[ui.remote_preview]
fields = ["version", "sessions_by_status", "harnesses", "load", "memory", "disk", "last_poll"]
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `fields` | []string | `["version", "sessions_by_status", "harnesses", "load", "memory", "disk", "last_poll"]` | Ordered list of what the panel shows. Order in the list is render order. Valid names: `version` (the remote's agent-deck version vs. this controller — same/older/newer/unknown), `sessions_by_status` (running/waiting/idle/stopped/error counts), `harnesses` (running sessions per tool, e.g. `claude:2 · codex:1`), `load`/`memory`/`disk` (the remote host's own CPU/RAM/disk usage — listed separately but rendered as one combined line when adjacent, matching the historical layout), `last_poll` (round-trip latency and time of the last successful poll), `accounts` (opt-in, not part of the default list — the remote's named Claude account slots with their live 5h/7d usage limits, as a summary line `accounts  7 slots · 5h lowest 8% · 1 stale · 2 unknown` followed by one aligned row per slot (`name  5h 92%  7d 61%  3 min ago`), most-loaded first, capped to the pane height with `+N more`; a slot with no usable reading names the reason — `no feed` (its statusLine does not run the ingester: run `agent-deck hooks install` on that host), `no data yet` (wired, Claude has not refreshed yet), `unreadable` — usage older than 30 minutes renders `stale, 2 h ago`, and an older remote that doesn't report accounts at all renders `accounts unknown (remote does not report accounts)`), `ssh` (opt-in — who is connected to the remote over SSH right now, per user, from the remote's own `who`: `ssh  carol ×2 since 09:10 · alice ×3 since 08:54` on one line while it fits, otherwise a summary plus one row per user (`user  ×count  since  from host`) capped with `+N more`; `ssh  nobody connected` when nobody is, and `ssh  unknown (remote older than 1.16.11)` / `ssh  unknown (<the remote's error>)` when the remote does not send it — never a guess). Every field fits the pane: a long line wraps (and is cut with `…` when the rows left do not hold it), a list caps itself with `+N more`, and no field can widen the block or push another off the pane; each field keeps at least one line. Unknown names are reported once at startup (config load) and dropped, never silently ignored. Leaving this unset renders identically to before this config block existed. |

### [ui.header] Section

Controls which fields the controller's own status-bar header (top of the TUI) shows, and in what order. Shares the same field vocabulary as `[ui.remote_preview]`.

```toml
[ui.header]
fields = ["version", "sessions_by_status", "load", "memory", "disk"]
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `fields` | []string | `["version", "sessions_by_status", "load", "memory", "disk"]` | Ordered list of what the header shows. Same valid names as `[ui.remote_preview].fields`. `harnesses` is also accepted here (per-tool running-session counts) and renders as its own segment when listed; `last_poll` is accepted but has no effect (the controller does not poll itself). `load`/`memory`/`disk` gate the existing `[system_stats]`-driven CPU/RAM/disk segment as a group — which sub-parts actually render within it is still governed by `[system_stats]`. `accounts` is opt-in here too — this host's own named Claude account slots and their live 5h/7d usage, read from each slot's local quota cache (the same cache `agent-deck usage` reads; `agent-deck hooks install` wires `agent-deck usage ingest claude` into every slot's Claude `statusLine`, and `hooks status` reports the feed per slot). `ssh` is opt-in here too — who is connected to this host over SSH (`who`, polled every 30 s in the background), as `ssh  carol ×2 since 09:10 · alice ×3 since 08:54`, degrading to `ssh  3 users · 6 sessions` when the header is narrow. Unknown names are reported once at startup and dropped. Leaving this unset renders identically to before this config block existed. |

## [web] Section

`agent-deck web` HTTP server settings.

```toml
[web]
mutations_enabled = true                      # Accept POST/PATCH/DELETE from the web UI
allowed_hosts = ["machine.tailnet.ts.net"]    # Extra exact HTTP Host names for proxies
stream_remotes = ["box"]                      # Remotes whose session.status GET /events/state also carries
trusted_domains = [                           # Links to these hosts open without a confirm
  "gitlab.mycorp.example",
  "gerrit.mycorp.example",
  "*.ci.mycorp.example",                      # subdomains of ci.mycorp.example
]
confirm_link_open = true                      # Confirm before opening any OTHER host
osc52_clipboard = "gesture"                   # Pane clipboard writes: off, gesture (default) or on
file_link_roots = ["~/projects", "~/Downloads"]  # file:// links under these open through the deck
push_deny_prefixes = ["64:ff9b:2::/96"]       # Extra ranges web push may never reach (e.g. your NAT64 prefix)
phone_view = false                            # Phone layout on phone-sized screens
chat_send = false                             # Let the Chat tab send messages
remote_control = false                        # Enable remote session creation, lifecycle controls, and SSH terminals
quiet_recheck_s = 10                          # First forced recheck of a quiet session (seconds)
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `mutations_enabled` | bool | `true` | When `false`, mutating endpoints (POST/PATCH/DELETE) return HTTP 403 and the web UI hides its write affordances. `--read-only` forces this off regardless of the config value. Assistant tokens on this server (`/mcp`, `/api/assistant/v1/`) can then read but not send, approve or launch. It is a web setting only: `agent-deck connect serve` (stdio MCP) does not read it, and there the token's scopes decide. |
| `allowed_hosts` | []string | `[]` | Extra exact HTTP Host names for reverse proxies or Tailscale Serve. Optional `:port` limits an entry to that port. Case-insensitive; no URLs, wildcards, or suffix matching. Repeat `--allowed-host` for temporary additions. Unknown Hosts receive HTTP 421, including WebSocket upgrades. |
| `stream_remotes` | []string | `[]` | Remotes (names from `[remotes.<name>]`) whose own `session.status` frames `agent-deck web` follows over ssh and republishes on this host's bus with `host: <name>`, so `GET /events/state` carries their status too. `--stream-remotes` replaces it when given. An unknown name stops the server at start. |
| `trusted_domains` | []string | `[]` | Hosts whose links open straight from the web terminal, skipping the "this link could potentially be dangerous" confirm. Everything not listed still confirms. Matching is on **host** only: case-insensitive, port- and path-independent. An entry may be a bare host (`gitlab.corp.example`), a pasted URL (reduced to its host), or `*.base.example` to match **subdomains** of `base.example` (not the bare base itself). Only `http`/`https` links are ever auto-opened. A link is an OSC 8 hyperlink or a plain-text `http://`, `https://` or `file://` URL the pane prints; both follow these rules, and no other plain-text scheme becomes a link. Unusable entries (`*`, `*.example`, blanks) are dropped. |
| `confirm_link_open` | bool | `true` | Confirm before opening a web-terminal link whose host is **not** in `trusted_domains`. Set `false` to accept the risk and open every link directly — prefer `trusted_domains`, which keeps the safety net for arbitrary links. |
| `osc52_clipboard` | string | `"gesture"` | Whether a program in a web-terminal pane may write your browser clipboard with an OSC 52 escape sequence (tmux copy mode, Claude Code's selection copy). `"gesture"` allows a write only within 2 seconds of a keypress, click or mouse release in that same terminal panel (so a long drag-select copies when you let go); a keypress or click in another panel, a release outside the panel, output from the pane and events a script in the page fakes (not `isTrusted`) do not count. `"off"` drops every write. `"on"` allows every write, so anything running in a session can replace your clipboard at any time. An empty value means `"gesture"`; any other value prints a warning at `agent-deck web` start and acts as `"gesture"`. Clipboard reads (OSC 52 queries) are never answered in any mode. The browser learns the mode from `GET /api/settings` when the page loads; until that answers, and for the rest of the page's life if that request fails, the page behaves as `"gesture"` (never `"on"`), so with `"off"` a write right after a keypress can still land in that window. Selecting text in the web terminal copies it either way. |
| `file_link_roots` | []string | `[]` (off) | Directories whose files a web-terminal `file://` link may open (a browser on the deck's http origin can't load `file://` itself). A link under a root opens in a new tab through `GET /api/files?path=<abs>` on the deck's own origin, with the usual token auth, so it also works from a phone. `~` and `$VARS` expand. Relative entries, entries naming an unset or empty `$VAR`, `/`, and any directory that contains your home directory, `~/.ssh` or agent-deck's config or data directory (such as `/home`, `/Users` or `$HOME/..`) are refused with a warning at `agent-deck web` start (and listed under `refused` by `agent-deck file roots --json`), so a root can never widen to the whole disk. Symlinks and `..` are resolved before the root check and the file is opened through the resolved root, so nothing outside a root can be read. Regular files only (no directory listings), up to 32 MiB. In the browser, PDF, PNG, JPEG, GIF and WebP files open in the tab and `.txt`, `.md` and `.log` files show as plain text, only when the file's bytes match its extension; everything else (HTML, SVG and XML included) downloads. A `file://<host>/path` link (what `ls --hyperlink` emits) opens only when the host is the deck machine's own hostname; a `file:///path` link with no host is taken as the deck machine's, even when the pane runs an ssh session to another machine. With no roots, or for a link outside them or on another host, a click copies the path instead. A hard link inside a root to a file elsewhere is served like any file in the root, so only list folders whose contents you control. Pick project or report folders, not your whole home directory. `agent-deck file read <path> [--json]` and `agent-deck file roots [--json]` apply the same rules from the CLI (and `file read` also refuses dotfiles and secret-like names below the root, such as `.env`, `.git/`, `id_rsa`, `*.pem`, with code `private`, the rule the phone's pages use), and `agent-deck remote <name> file read ...` reads under that remote's own roots. |
| `push_deny_prefixes` | []string | `[]` (off) | Extra IP ranges (CIDR, or one address) a web push endpoint may never reach, on top of the built-in loopback, private and IANA special-purpose ranges. It is checked when a browser subscribes and again on every connect. Use it on a host behind a NAT64 gateway with a network-specific prefix (RFC 6052): the guard knows only the well-known `64:ff9b::/96` and `64:ff9b:1::/48`, so `<your prefix>::<private IPv4>` looks public while the gateway maps it into your LAN. Find the prefix with `dig AAAA ipv4only.arpa` (RFC 7050). An IPv4-mapped entry (`::ffff:a.b.c.d/n`) is taken as its IPv4 form. An entry that does not parse is ignored with a warning at `agent-deck web` start. |
| `phone_view` | bool | `false` | Use the phone layout of the web UI on a phone-sized screen (up to 720px wide, or a short touch screen in landscape): a session list, then one session with a Chat and a Terminal tab. A "Use desktop layout" button in the phone layout switches that browser back to the desktop layout. `--phone-view` or `--phone-view=false` overrides it for one run. Off, the web UI is unchanged. |
| `chat_send` | bool | `false` | Show a message box in the web UI's Chat tab that sends to a local session through the send queue, as `session send --queue` does. It is its own switch: `mutations_enabled` must also be on, and `--read-only` turns it off. A web send counts against `[costs.budgets]` like any other send, and a session over an enforced limit refuses it with the CLI's message. Off, the Chat tab stays read-only. |
| `remote_control` | bool | `false` | Enable remote session creation catalogs (`GET /api/remotes/{name}/catalog`), remote session lifecycle mutations (`POST /api/remotes/{name}/sessions`, `DELETE /api/remotes/{name}/sessions/{id}`, `POST /api/remotes/{name}/sessions/{id}/{start\|stop\|restart}`), and interactive remote SSH-PTY WebSockets (`GET /ws/remotes/{name}/sessions/{id}`) in the web UI. Defaults to `false` so configured remotes stay read-only (`GET /api/remotes` and remote timelines only) unless explicitly opted in. Mutating remote endpoints and remote terminal input also require `mutations_enabled = true` and not `--read-only`. |
| `quiet_recheck_s` | int | `10` | Seconds before `agent-deck web` first re-checks a quiet session whose hook record, pane activity, pane title and foreground command have not changed. While nothing changes, the interval doubles up to 60 s; any change resets it and the status updates on the next 1 s tick. `0` or unset uses the default 10 s. Values above `86400` (24 h) are clamped to `86400` with a warning at load. |

All link keys are read at server start and served to the browser by `GET /api/settings`; the web Settings drawer shows the active values.

## [security] Section

Folder trust: whether agent-deck may mark a folder as trusted for Claude, Codex or Cursor (so the tool skips its "trust the files in this folder?" prompt) and source a relative `env_file` from it.

```toml
[security]
auto_trust_folders = false                 # new installs; installs from before v1.16.34 keep true
trusted_folders = ["~/code/work", "/srv/projects"]
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `auto_trust_folders` | bool | `false` on new installs; `true` on installs from before v1.16.34 | `true`: every folder a session starts in is pre-trusted (the pre-v1.16.34 behaviour). `false`: only the folders below are. Unset, it follows the [install kind](#safe-defaults-for-new-installs). |
| `trusted_folders` | []string | `[]` | Folders (and everything under them) agent-deck may pre-trust even when `auto_trust_folders` is off. `~` and `$VARS` expand. `agent-deck launch --trust-folder` and `agent-deck add --trust-folder` add the session's folder here. |

Always pre-trusted, whatever the keys say: folders agent-deck creates itself (conductor, triage, worker-scratch and other dirs under its data or config root), the worktree or multi-repo dir it made for a session, conductor sessions, and the container `/workspace` of a sandboxed session. Account switches and harness switches carry the trust a running session already had. A launch that did not pre-trust its folder prints a note naming both ways to allow it, and `launch --json` reports it as a `FOLDER_NOT_TRUSTED` warning; every grant and every skip is in the debug log (`folder_trust_granted`, `folder_trust_skipped`).

### Safe defaults for new installs

`[claude] dangerous_mode` and `[security] auto_trust_folders` have different defaults for new and existing installs (v1.16.34). The install kind is decided once and kept in `<data dir>/install-kind` (`new` or `existing`):

- An install is **existing** when it has a `config.toml` or a profile store (`profiles/<any>/state.db` or `sessions.json`, XDG or `~/.agent-deck`) that an older release created. Its unset switches keep the old value `true`. On the first interactive start (a terminal command or the TUI) after the update, each unset switch is written into `config.toml` once, as one line under its table (the rest of the file is kept as it is; the previous file is `config.toml.bak`), and a one-time notice says so. Without a `config.toml` nothing is created. Daemons, hooks, scripts and the auto-update restart never edit the file; they resolve the same values from the install kind.
- An install is **new** when this release creates its first `config.toml` or `state.db`. Its unset switches are `false`.
- An explicit value always wins. To turn a kept value off, set it to `false`.

## [secrets] Section

Where `agent-deck secret set` stores values that env maps refer to as `secret:NAME` (guide: [docs/guide/secrets.md](https://github.com/asheshgoplani/agent-deck/blob/main/docs/guide/secrets.md)).

```toml
[secrets]
backend = "auto"   # auto | file | keychain | libsecret

[tools.codex]
env = { OPENAI_API_KEY = "secret:openai" }
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `backend` | string | `"auto"` | `auto`: macOS Keychain when the `security` command exists, Linux Secret Service when `secret-tool` exists and a D-Bus session is running, else `file`. `file`: `<profile dir>/secrets/values.json`, mode 0600 in a 0700 dir, not encrypted. `keychain` / `libsecret`: always that store (an error when its command is missing). Applies to new values; a value keeps the store it was written to until set again. |

An env value that is exactly `secret:NAME` is resolved at session start in `[tools.X].env`, `[groups.X.claude].env`, `[conductors.X.claude].env`, a conductor's `meta.json` env and `session restart --env`. Not in `[mcps.X].env`, `[docker] environment_values` or `env_file` contents (passed on as literal text).

## [global_search] Section

Settings for the old in-memory global search index. The TUI `G` key no longer reads this section: it searches the Recall index and is gated by `[recall] enabled` (see the `[recall]` section). The keys are still parsed and shown in the Settings panel.

```toml
[global_search]
enabled = true              # Enable global search
tier = "auto"               # "auto", "instant", "balanced"
memory_limit_mb = 100       # Max RAM for index
recent_days = 90            # Limit to last N days (0 = all)
index_rate_limit = 20       # Files/second for indexing
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `enabled` | bool | `true` | Old global search switch. Does not gate `G` (use `[recall] enabled`). |
| `tier` | string | `"auto"` | Strategy: `instant` (fast, more RAM), `balanced` (LRU cache). |
| `memory_limit_mb` | int | `100` | Max memory for balanced tier. |
| `recent_days` | int | `90` | Only search recent conversations. |
| `index_rate_limit` | int | `20` | Indexing speed (reduce for less CPU). |

## [recall] Section

Recall, the cross-harness conversation store (`docs/recall.md`). The durable hint layer (`add`/`launch --hint/--tag/--ticket/--why`, `session annotate`) lives in the profile's `state.db` and does not depend on this section. `enabled` gates the transcript index (`agent-deck recall ...` and the TUI `G` key), one machine-global `recall.db` in the data dir beside `profiles/` covering Claude (every profile), Codex, pi, Gemini, OpenCode and Hermes. It also gates the web timeline routes `GET /api/sessions/{id}/timeline` and `.../timeline/stream`, which read transcripts without the index. It is the transcript-egress switch: with it false, `recall timeline`/`follow` rows work on the box itself, but a relayed read (`AGENTDECK_FROM_REMOTE=1`) always refuses with "recall is off", and so does any other non-interactive ssh exec unless it sets `AGENTDECK_LOCAL_READ=1`. Not an access-control boundary.

```toml
[recall]
enabled = false             # Turn the recall.db transcript index on
max_loadavg = 4.0           # backfill/sweep/rebuild refuse above this 1-minute load (0 disables)
text_tier = "clipped"       # message bodies stored clipped to 8 KiB, or "full"
keep_missing_days = 30      # how long a vanished transcript's tombstone survives before gc drops it
per_source_mb = 64          # per-sweep cap on one transcript; the rest continues next sweep (0 = unlimited)
harnesses = ["claude", "codex", "pi", "gemini", "opencode", "hermes"]  # which harnesses to index (default: all)
hook_sweep = true           # the async Claude SessionEnd hook indexes its own transcript inline (150 ms / 32 MB); Stop only queues
remote_cards = false        # let session cards (never bodies or paths) cross SSH: recall export / pull / import
backfill_on_enable = true   # the daemon runs one throttled background pass the first time recall is enabled with an empty or never-finished index
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `enabled` | bool | `false` | Turn the recall.db index on. Hints and annotations work regardless. |
| `max_loadavg` | float | `4.0` | Load gate for `backfill`, `sweep` and `rebuild` (they also refuse while a session is `running`); `--force` overrides. Also scales the sleep between `backfill_on_enable`'s chunks, which never refuses outright. |
| `text_tier` | string | `"clipped"` | `clipped` stores 8 KiB per message body (the FTS index always covers the full text); `full` stores whole bodies. |
| `keep_missing_days` | int | `30` | `recall gc` drops the ledger row and tombstone of a transcript missing longer than this. |
| `per_source_mb` | int | `64` | Most of one file a single sweep parses before deferring the rest. |
| `harnesses` | list | all | Harness names to index; a harness whose home is absent is skipped anyway. |
| `hook_sweep` | bool | `true` | The asynchronous Claude `SessionEnd` hook indexes only its own transcript within the interactive budget; off, it only queues the file for the next sweep. The synchronous `Stop` hook never sweeps: it appends one queue line and returns. |
| `remote_cards` | bool | `false` | Opt in to remote card sync: `recall export --cards` on this machine and `recall pull <host>` / `recall import` into it. Cards are titles, hints, tags, 200-character previews and derived summaries; message bodies, offsets and paths never leave. The federated query (`recall search --remote <host>` / `--all-remotes`) never depends on this key: it runs the search on the remote and stores nothing. |
| `backfill_on_enable` | bool | `true` | Run the initial catch-up backfill from `agent-deck notify-daemon`, throttled instead of gated, the first time `enabled` is true with an empty index or a marker saying the pass never finished (`recall status --json`'s `initial_backfill`). Off, an empty index stays empty until someone runs `recall backfill` by hand. |

## [notifications] Section

How agent-deck tells you a session wants attention.

```toml
[notifications]
enabled = true         # tmux status-bar notification bar
max_shown = 6
show_all = false
minimal = false
sort = "waiting"       # or "last_accessed"
transition_events = true
desktop = false        # OS notification when a session needs input
# Optional desktop-alert extras (#3628). All off by default; each needs desktop = true.
app_name = ""          # e.g. "agent-deck": notify-send --app-name
category = ""          # e.g. "im.received": notify-send --category
sound = ""             # sound-theme name ("complete") or file path; "" = no sound
# sound_waiting = "message-new-instant"  # per-status override; "" silences that status
# sound_error = "dialog-error"
sound_command = []     # player argv, e.g. ["pw-play"]; the sound is appended
desktop_children = true
banner = true
skip_command = []
read_terminal = []
skip_attached = false  # no alert for a session a tmux client is attached to
command = []           # hook argv, e.g. ["/home/me/bin/deck-alert"]; JSON event on stdin
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `enabled` | bool | `true` | Show the notification bar in the tmux status line. |
| `max_shown` | int | `6` | Maximum sessions listed in the bar. |
| `show_all` | bool | `false` | List every session with a status icon instead of only waiting ones. |
| `minimal` | bool | `false` | Compact icon+count summary instead of names. Disables the `Ctrl+b 1-6` jump bindings and ignores `show_all`. |
| `sort` | string | `"waiting"` | Order of the bar, and so which session each `Ctrl+b` number key jumps to. `"waiting"` lists the session that started waiting most recently first (with `show_all`, sessions that are not waiting are placed by the same time, which falls back to when they were created). `"last_accessed"` lists the session you used most recently first, like Alt+Tab; sessions never used come last. Only visits through the agent-deck TUI count: attaching from its session list and jumping with the bar's `Ctrl+b` number keys. Attaching with the `agent-deck` CLI or the web UI does not change the order. Ignored when `minimal = true`, which shows no names. Any other value is treated as `"waiting"`. |
| `transition_events` | bool | `true` | Send a tmux message to a session's **parent** when a child transitions (e.g. running → waiting). Per-session override: `agent-deck session set-transition-notify <id> off`. A muted child's completion is still recorded (`agent-deck session children`) and logged (`done_suppressed`), and is neither delivered nor exported. |
| `desktop` | bool | `false` | Raise an **OS notification** when a session starts waiting for input or errors out. |
| `app_name` | string | `""` | Application name sent with each desktop alert (`notify-send --app-name`), so your notification daemon can filter, mute or style agent-deck alerts. Empty sends none. Linux `notify-send` only. |
| `category` | string | `""` | Freedesktop notification category, e.g. `"im.received"` (`notify-send --category`). Empty sends none. Linux `notify-send` only. |
| `sound` | string | `""` | Sound for every desktop alert: a freedesktop sound-theme name such as `"complete"` (sent as a `sound-name` hint) or a file path (anything with a `/`, sent as a `sound-file` hint or given to `sound_command`). Empty means no sound. See [desktop extras](#desktop-extras). |
| `sound_waiting` | string | unset | Overrides `sound` for alerts entering `waiting`. Unset uses `sound`; `""` turns sound off for waiting alerts only. |
| `sound_error` | string | unset | Overrides `sound` for alerts entering `error`. Unset uses `sound`; `""` turns sound off for error alerts only. |
| `sound_command` | string array | `[]` | Player argv, e.g. `["pw-play"]` or `["canberra-gtk-play", "-f"]`. When set, the sound is appended as the last argument and played by it (no shell, 10s limit), and the notifier gets no sound hint. Empty uses the notifier's hint. |
| `desktop_children` | bool | `true` | Set false to suppress all desktop actions for children. Parent inbox events are unaffected. |
| `banner` | bool | `true` | Set false to keep only the configured player and hook. Sound hints require a banner. |
| `skip_command` | string array | `[]` | Receives the same JSON on stdin as `command`, after `skip_attached`. Exit zero suppresses the entire alert. A nonzero exit, launch failure or 10s timeout allows it. |
| `read_terminal` | string array | `[]` | Terminal argv ending in its execute flag, e.g. `["foot", "-e"]`. Enables Read on Linux notify-send banners. |
| `skip_attached` | bool | `false` | Skip the whole alert (banner, sound and `command`) for a session that a person's tmux client is attached to. Asked of the session's own tmux socket with `list-clients`, ignoring control-mode clients. If tmux cannot answer, the alert fires. |
| `command` | string array | `[]` | Hook argv run on every desktop alert with a JSON event on stdin. Executed directly (no shell), 10s limit, output only logged. See [command hook](#command-hook). |

### desktop

The other two signals only reach you in specific places: the notification bar is visible while you are looking at the TUI, and `transition_events` routes to a session's parent, so a top-level session with no parent reaches nobody. A background agent that blocks on a permission prompt while you work elsewhere therefore surfaces nowhere. `desktop = true` closes that gap.

Delivery prefers the [cmux](https://cmux.com) terminal's notification panel when the `cmux` CLI is on `PATH`, which both raises a system banner and records the alert in cmux's sidebar so one missed while away is still discoverable. Without cmux, Linux falls back to `notify-send` and macOS falls back to a Notification Center banner via `osascript`. On Linux without either cmux or `notify-send`, desktop notifications are a silent no-op.

Notifications fire on the transition into `waiting` or `error`, once per transition rather than once per poll. `idle` is deliberately excluded: for a long-lived interactive agent it is the resting state, not an event, and alerting on it trains you to ignore the banners. The per-session `set-transition-notify off` opt-out is honoured here too, so a single noisy session can be muted without turning the feature off globally.

Off by default because it is the only agent-deck signal that interrupts you outside the TUI.

One thing to know before enabling it: the notification carries the session **title**. Titles can be generated by the agent itself (Claude's conversation-name sync), so a title derived from content the agent read is displayed in a banner, and on the cmux path it is also recorded in cmux's notification history. Nothing is executed: a title is escaped before it reaches the notifier, and is passed as a separate argument where the notifier supports one. But if you run sessions whose titles could echo sensitive strings, that text persists in the notification record. `agent-deck session set-title-lock <id> on` pins a title you chose and stops the sync from replacing it.

### desktop extras

All of these are off by default and only act when `desktop = true`. With none set, the alert is exactly the original one.

- `app_name`, `category` and a `sound` become `notify-send --app-name=…`, `--category=…` and `--hint=string:sound-name:…` (or `sound-file:…` for a path). Whether a sound plays depends on your notification daemon: some ignore sound hints. If yours does, set `sound_command` (for example `["pw-play"]` with a file path in `sound`) and agent-deck plays it itself.
- macOS (`osascript`): only a sound **name** maps, as Notification Center's `sound name` (system sounds such as `"Glass"`). `app_name`, `category` and file-path sounds are ignored there. `sound_command` works on any platform.
- cmux: ignores `app_name`, `category` and the sound hint; `sound_command` and `command` still run.
- `skip_attached = true` checks the session's own tmux server with `list-clients` and counts only clients that are not in control mode (agent-deck's own pipes use control mode). It does not know whether your terminal window has focus, only that a client is attached.

```toml
[notifications]
desktop = true
app_name = "agent-deck"
category = "im.received"
sound = "complete"
sound_error = "dialog-error"
skip_attached = true
```

### Linux Read button

With `desktop = true` and the built-in banner enabled, set `read_terminal = ["foot", "-e"]` or the equivalent terminal argv on your desktop. Agent Deck adds its own executable, profile and session ID as arguments. The terminal controls window size and placement. No session text is passed to the terminal command.

The running notification daemon offers **Read** on Linux `notify-send` banners for up to two minutes when the notification daemon supports actions. Click it to fetch the latest assistant reply for that session. The reply can have changed since the alert. Use terminal scrollback for long messages. Type **r** then Enter to queue a one-line reply, **o** then Enter to focus and attach, or **q** then Enter to close. Shell sessions omit Reply. The one-shot daemon sends ordinary banners. The cmux and macOS paths are unchanged.

### command hook

`command = ["/path/to/script", "arg"]` runs that program on every desktop alert, so you can route alerts to a phone, a chat bot or your own sounds without agent-deck shipping each backend. It needs `desktop = true` and honours `skip_attached` and `set-transition-notify off`.

- The argv is exactly what you configured. It is executed directly, never through a shell, and nothing from a session is added to it.
- Session details arrive as one JSON object on stdin:

  ```json
  {"version":1,"event":"attention","id":"…","title":"flow","profile":"default",
   "from":"running","to":"waiting","parent_session_id":"","tmux_session":"agentdeck_flow_…",
   "tool":"claude","timestamp":"2026-12-16T09:30:00Z","message":"last reply, if readable"}
  ```

  `message` is the session's last assistant reply when it can be read, cut to 4000 characters.
- Each run is limited to 10 seconds and runs off the status poll, so a slow or hung hook never delays session monitoring. Its stdout, stderr and exit errors go to the debug log (`desktop_notification_command_*` events) and are never shown in the TUI.
- **Treat `title` and `message` as untrusted input.** An agent can influence both (titles can come from Claude's conversation-name sync, and `message` is the agent's own text, which may echo whatever it read). Never pass them to a shell, `eval` them, or use them to build a command line. Read them as data, e.g. with `jq -r`, and quote them.

```sh
#!/bin/sh
# deck-alert: send the alert to a phone, safely.
payload=$(cat)
title=$(printf '%s' "$payload" | jq -r .title)
curl -fsS --form-string "message=$title is waiting" https://example.invalid/push
```

## [inbox] Section

What reaches a parent session from its children, and when (#2469). The notify-daemon classifies every finished child turn from the transcript: `urgent` (a completion sentinel, an error status, or an explicit question to the parent: a trailing `?` or a `NEED:` / `QUESTION:` / `ASK:` line), `info` (any other new text, whoever started the turn: a background task notification, a system injection, the child's own inbox prompt, a human, a `session send`) or noise (nothing changed; never recorded). Records carry the child's new text so the parent does not re-read the child.

```toml
[inbox]
wake_on = ["urgent"]        # tiers that wake an idle parent immediately
max_text_bytes = 600        # child text carried on a record (hard max 2048)
info_digest_minutes = 15    # how long info may wait before a digest wakes an idle parent (0 = never)
question_wakes = true       # a trailing "?" / NEED: / QUESTION: line is urgent
journal_keep = 256          # per-child turn journal length (runtime/turn-journal/<child>.jsonl)
wake_parents = false        # also wake an idle Claude or Codex parent that is not a conductor

[conductors.myconductor.inbox]   # per-conductor override, same keys
wake_on = ["urgent", "info"]     # restores a wake per recorded turn for this conductor
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `wake_on` | []string | `["urgent"]` | Tiers that type a wake into an idle parent the moment a record lands. Who is a wake target: a conductor; a Claude parent whose own tagged `session send` (or `launch` kickoff) the child answered; and, with `wake_parents = true`, any Claude or `codex` parent. Any other parent reads its records on its next turn. Records with no tier (older producers) always wake. `info` records never wake on their own: they stay in the durable inbox and are delivered on the parent's next Stop-hook drain or heartbeat. |
| `max_text_bytes` | int | `600` | Bytes of the child's final assistant text carried on a record (`text`); clipped on a rune boundary with `…`, keeping the start, and the question when the text asks one. Hard ceiling 2048. |
| `info_digest_minutes` | int | `15` | Reserved for the info digest: an idle parent with info waiting longer than this gets one digest wake. `0` disables the digest. |
| `question_wakes` | bool | `true` | Treat a parent-facing question (last line ends with `?`, or a `NEED:`/`QUESTION:`/`ASK:` line) as urgent. |
| `wake_parents` | bool | `false` | Lets a record whose tier is in `wake_on` wake an idle Claude-compatible parent that is not a conductor (#3131): for ordinary sessions that orchestrate children (a coordinator that launches workers and ends its turn to wait). Same gate as a conductor wake: the parent must be idle (re-probed), wakes to one parent within 500 ms collapse to one, a wake never types over text a person left in the parent's input box (it waits, then skips the wake and leaves the text alone), and a wake into any Claude or Codex parent, a conductor's included, is also skipped while it shows a menu or a permission dialog (`--require-input-prompt`); the record still arrives on the next turn. With `send_transport = "auto"` a wake into a Claude parent goes over its messaging socket when one resolves (#3389), so nothing is typed into its input box; it is typed, with those guards, only when there is no socket. The info digest stays conductor-only. A parent running the `codex` tool is covered too (#3165); a custom tool with `compatible_with = "codex"` is not, because agent-deck cannot read its input box, so a wake could be submitted over a half-written message: Codex has no prompt-time inbox drain, so its wake line ends with "run `agent-deck inbox drain --json <its id>` for the details" in place of "details are in this turn's context", and the records reach it only through that drain, which consumes them (a second drain returns `[]`). Every wake typed into a Codex pane, a conductor's included, runs the `--require-input-prompt` guard: it is skipped while a Codex approval or any menu is open, or while no idle prompt shows, so a wake never answers an approval. With it on, a `codex` sub-session that launches workers is also recorded as their `reports_to`; that is decided at launch, so turning `wake_parents` off later leaves those workers' records in the Codex session's inbox for a manual `inbox drain`. A shell or other harness is never woken. Off by default because a wake starts a turn (and costs tokens) in a session a person may be using. Set it in `[inbox]`; a per-conductor block does not apply to non-conductors. |
| `journal_keep` | int | `256` | Lines kept per child in the turn journal (`agent-deck inbox stats` reads the counters, the journal is the per-turn history). |

Measure the effect with `agent-deck inbox stats self` (or `--all`): records by tier, turns suppressed as noise or duplicates, wakeups fired and withheld, bytes injected.

## [comms] Section

The Comms Ledger (docs/comms.md): one append-only message log per profile, written only by the notify-daemon, fed by the hooks agent-deck already installs. Off by default while it is canaried; with it on, every finished turn of a Claude or Codex child lands as one record with the child's text next to the `[inbox]` record, every other harness (Gemini, Cursor, pi, Hermes, OpenCode, shell) records its status edges only in this phase, `agent-deck events follow --bus comms` streams them and `agent-deck msg read|peek|ack|export|stats` reads them. `consumers` (needs `ledger = true`; Claude parents in this phase) leaves the inbox unchanged and adds ledger text at the next prompt, deduplicating exact transcript turns in both directions. Ledger wakes and Stop blocks apply only to ledger-only urgent records. P2b has no production producer for those urgent records, so this phase does not move the #2482 wake targets. `inbox stats` (`shadowed_by_ledger`, already shown by the other path) and `msg stats` measure the paths.

```toml
[comms]
ledger = true   # default false
consumers = ["conductor-ops"]   # Claude parents (id, unique title, or "*"): ledger prompt text plus unchanged inbox
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `ledger` | bool | `false` | Spool hook text to `runtime/comms/spool/` and let the notify-daemon commit records to `comms/<profile>/`. `false`: no spool file, no ledger directory. |

## [send] Section

Tunes `agent-deck session send` (comms redesign PR5).

```toml
[send]
tag_sends = true   # prefix agent-originated sends with [agent-deck from:<id>]
echo_wait_ms = 2000   # how long a send to a shell waits for its text to echo before Enter
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `tag_sends` | bool | `true` | Claude-to-Claude and Claude-to-Codex `session send` messages (`AGENTDECK_INSTANCE_ID` set) start with `[agent-deck from:<sender-id>]`, so the receiver's reply is classified as a send and, when the sender is not its parent, committed to the sender's inbox as an urgent `reply` record that wakes it (also when the receiver has no parent). Codex tagging requires a verified Claude pane. Replies require a matching local rollout turn and notify payload. Pi-to-Pi and Pi-to-Claude messages include the same source ID; the receiver reads the sender's `tool` from `session show <sender-id> --json` and replies explicitly with `session send <sender-id> "answer"`, because attribution does not guarantee automatic Pi reply delivery. `false` disables tagging globally; `--no-tag` disables it per send. Claude `launch` initial messages retain the existing kickoff tag when the caller is the child's linked parent and its turns are reported (#3131). Human shells, unsupported sender/target pairs, drafts, bare slash commands, Pi `!`/`!!` commands, heartbeats, self-sends and already-enveloped messages to Claude or Pi remain unchanged. |
| `echo_wait_ms` | int | `2000` | An automated send to a shell session (and to a Claude that drew a bare `❯` prompt) presses Enter only once the prompt row shows exactly the typed text. While the row still shows only the start of it (a slow echo over ssh or on a loaded host), the send reads the pane again for up to this many milliseconds; if the echo never completes, the text is left typed and the send reports `typed_not_submitted` instead of pressing a blind Enter. `0` or unset means 2000; values above 30000 are capped at 30000. |

## [costs] token sync

The TUI and the web server record the token use of every Claude transcript on
the machine (all config dirs: `~/.claude`, `~/.claude-<slot>`, configured
account slots; deck sessions and plain `claude` runs alike) on a timer, reading
transcripts only. `agent-deck costs sync [--days N]` does the same on demand.

```toml
[costs]
sync_interval_minutes = 30     # default; 0 turns the background sync off
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `sync_interval_minutes` | int | `30` | How often the background sync reads transcripts changed in the last two days. Each API message is stored once, so runs never double count. `0` disables it (the Stop hook and `costs sync` still record usage). |

## [costs.budgets] and [costs.run_budget]

`[costs.budgets]` limits are in dollars. They are shown in the cost dashboard; with
`enforce = true` they also gate agent-initiated sends and wakes (`session send` (and so goal nudges, conductor heartbeats, inbox wakes, `--queue`, the queued send worker and `session queue release`), `launch -m`, `session start -m`, the "continue" an MCP `--restart` types, and the TUI's own conductor-pane deliveries (the heartbeat after a clear-on-compact, watcher health alerts)): one aimed at a target whose session, group or global limit is spent is refused before
anything is typed, with code `BUDGET_EXCEEDED` and a `session.budget_exceeded` event
(see the costs section of cli-reference.md). Messages a person starts (chat bridges, web
Command Center, any send with `--ignore-budget`) are never blocked. A group limit applies
to the sessions whose group path equals the key exactly; subgroups are not included. `[costs.run_budget]` holds the per-run
defaults every new goal (`skills/agent-deck/scripts/goal/goal.sh`) starts with; the
goal manager stops the run and its worker when one is spent, before it wakes the
worker again.

```toml
[costs.budgets]
enforce = true                 # gate agent sends and wakes (default false: display-only)
daily_limit = 50.00            # global, per day in [costs] timezone
weekly_limit = 200.00
[costs.budgets.groups.work]
daily_limit = 20.00
[costs.budgets.sessions.<session-id>]
total_limit = 5.00             # lifetime of one session

[costs.run_budget]
max_tokens = 80000             # tokens the goal's worker session may use
max_turns = 12                 # progress cycles (receipts) per goal
max_minutes = 30               # wall time per goal
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `budgets.enforce` | bool | `false` | Make the `[costs.budgets]` limits refuse agent-initiated sends and wakes. Off: display-only. |
| `run_budget.max_tokens` | int | `0` (no cap) | Input, output and cache write tokens of the worker session, read from `agent-deck costs sessions --json`. Cache reads are not counted: every turn re-reads the cached context, so they grow with the conversation, not the work. When cost tracking is off the cap is recorded as unmeasured and not enforced. `MAX_TOKENS` and `goal.sh --max-tokens N` override. |
| `run_budget.max_turns` | int | `0` (unset: goal default 24) | Progress cycles before the goal ends as failed (`max_cycles`). `MAX_CYCLES` and `goal.sh --max-turns N` override; there `0` means no cap. |
| `run_budget.max_minutes` | int | `0` (no cap) | Minutes since the goal was created. `MAX_MINUTES` and `goal.sh --max-minutes N` override. |

`goal.sh` takes a flag first, then the environment, then these keys. The run budget is a
goal setting and applies whether or not `budgets.enforce` is on.

These keys are also readable and settable with `agent-deck config get|set costs.budgets.enforce` and `costs.run_budget.<key>`.
The values above are the prime-agent defaults for short autonomous runs; long goals want larger caps.

## [remote] Chat mode

How much the TUI's Chat mode for remote sessions (`alt+c` on a remote session row) keeps on this machine, per chat, under the profile directory (`<profile dir>/remotechat/<remote>/<remote profile>/<session>`).

```toml
[remote]
chat_cache_rows = 2000
chat_retain_days = 7
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `chat_cache_rows` | int | `2000` | Transcript rows cached per chat; the oldest are dropped first. Kept within 100 to 20000; 0 or less means the default. `agent-deck remote clear-chat-cache <name> [session]` drops the cache. |
| `chat_retain_days` | int | `7` | Days a finished outgoing message (delivered, failed, cancelled, or uncertain: never sent again on its own) stays in a chat's local outbox; `d` in the chat removes one at once. Kept within 1 to 365; 0 or less means the default. Unsent and in-flight messages are never dropped. |

## [remotes.<name>] Talkback

Add a remote with `agent-deck remote add <name> <user@host>`. Set `talkback_interval_secs` to a positive number of seconds. While polling is active, this key makes the notify-daemon pull a remote's child records on its own instead of waiting for a conductor to run `agent-deck remote drain`.

```toml
[remotes.boxb]
host = "worker@box-b"
paused = false
talkback_interval_secs = 30   # 0 / unset = off
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `paused` | bool | `false` | Set to `true` to skip status polls, update nudges, automatic deployments and scheduled talkback while keeping the remote configured. Use `agent-deck remote pause <name>` and `agent-deck remote resume <name>` to toggle it locally. |
| `talkback_interval_secs` | int | `0` (off) | Every N seconds the notify-daemon runs the same incremental drain as `agent-deck remote drain <name> --into <conductor>` for every local `conductor-*` session enrolled with that remote (it has a cursor for it, i.e. it drained it once, or it holds a pending record from it). 30 is a good value. The drain runs off the poll loop, bounded at 60 s, and a remote with a drain in flight is skipped. A failure backs off from 1 min to 10 min; after 3 consecutive failures each enrolled conductor gets ONE urgent record (`remote <name>: talkback failing for N min: <last error>`), and a success clears the streak. An ingested urgent record wakes an idle conductor exactly like a local one; info records ride its next turn. |

## [providers.<name>] Sandbox providers

A sandbox provider is a command that creates, lists, inspects and destroys sandboxes for agent-deck (protocol 1). `agent-deck remote add --provider <name> [--name x]` and `agent-deck launch --provider <name> [--name x] <path> [launch flags]` create a sandbox and register it as a remote; `agent-deck remote destroy <name> [--yes] [--force]` stops its sessions, destroys it and removes the remote; `agent-deck provider list [--json]` and `agent-deck provider test <name> [--create]` check a provider.

```toml
[providers.docker]
command = "/path/to/examples/providers/docker/provider"
create_timeout_seconds = 600
timeout_seconds = 60
agent_deck_path = ""
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `command` | string | (required) | The provider executable: an absolute path, or a bare name looked up in `PATH` (a relative path with a `/` is refused). It runs directly, never through a shell, in its own process group, with exactly one argument: the action (`create`, `list`, `status` or `destroy`). The request is one JSON object on stdin, the answer one JSON object on stdout (at most 1 MiB), so remote names, sandbox ids and labels never appear on a command line. Its environment is agent-deck's own (filtered like every child process) plus `AGENTDECK_PROVIDER_PROTOCOL=1` and `AGENTDECK_PROVIDER_NAME=<name>`. Its stderr (up to 64 KiB, control characters stripped) is shown only in the error when the call fails and is never logged. A helper the provider leaves running (a port forward, say) survives a successful call; on a timeout the whole process group is killed. |
| `create_timeout_seconds` | int | `600` | Time limit for a `create` call. Cold VMs can take several minutes. |
| `timeout_seconds` | int | `60` | Time limit for `list`, `status` and `destroy` calls. |
| `agent_deck_path` | string | `"agent-deck"` | agent-deck path on this provider's sandboxes, copied into each remote it creates as `agent_deck_path`. |

Provider output is untrusted and validated before use: sandbox id, host (DNS name or IP literal only), port, user, auth (`key` with a private key file that is a regular file, not a symlink, owned by you and mode `0600`/`0400`; or `agent`), labels, state and pinned host keys. A sandbox the provider created but agent-deck cannot use (invalid answer, ssh never answers, agent-deck cannot be installed) is destroyed again and the remote is not kept. A create that times out or is interrupted is followed by a `list`, and the sandbox carrying that request's `agent-deck/create-id` label is destroyed.

A sandbox remote is an ordinary `[remotes.<name>]` entry with four more keys, all written by agent-deck:

| Key | Type | Description |
|-----|------|-------------|
| `provider` | string | The `[providers.<name>]` that created the sandbox. `remote destroy` only works on remotes that have it; `remote list` shows them as `sandbox (provider <name>)`. |
| `sandbox_id` | string | The provider's id for the sandbox. |
| `ssh_config` | string | Path of the sandbox's own ssh config, `<agent-deck data dir>/sandboxes/<remote>/ssh_config` (directory `0700`, files `0600`, beside `known_hosts` and `sandbox.json`). Every ssh and mosh call for the remote passes it with `-F`, so `~/.ssh/config`, `/etc/ssh/ssh_config` and `~/.ssh/known_hosts` are not used for it: `ProxyJump`, bastion or `ProxyCommand` settings there do not apply, and the provider must return a host and port that are reachable directly. Host keys the provider pins are checked strictly; without them the first key seen is trusted into the sandbox's own `known_hosts`. `host` is the alias `agentdeck-sb-<remote>`. |
| `owner` | string | Who created the sandbox: `[sandbox] owner` (else `$USER`) when it was made, also sent to the provider as the `agent-deck/owner` label. `remote list` shows `owner: <name>` (and `"owner"` in `--json`), the TUI shows it on the sandbox's host row and preview, and the web fleet view on its card. `remote list --owner <name>` (or `--owner me`) lists only that person's sandboxes. Empty for sandboxes made before owners existed. |

## [sandbox] Section

Settings for the sandboxes this machine creates with a provider (`[providers.<name>]`, `remote add --provider`, `launch --provider`, the TUI's "new sandbox"). Not the Docker sandbox of the `[docker]` section.

```toml
[sandbox]
owner = "alice"
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `owner` | string | `$USER` | The person who owns the sandboxes created here. Sent with every create request as the label `agent-deck/owner` (the docker example stores it as the container label `agent-deck.label.agent-deck/owner`) and kept on the remote as `owner`. At most 64 printable characters; anything else is refused before a sandbox is created. |

## [health] Section

Local-only runtime self-observation. Nothing leaves the machine.

```toml
[health]
enabled = true         # runtime samples (see docs/runtime-health.md)
session_events = true  # per-session event journal for `session metrics`
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `enabled` | bool | `true` | Sample the TUI, web and notify-daemon processes once a minute into the profile's `logs/health` directory. `false` also turns the journal off. |
| `session_events` | bool | `true` | Append one JSONL line per observed session event (`status` on every status/substate change the transition daemon sees, `send` with its outcome and ack time, `restart`, `stop`, `worker_done`) to `logs/health/sessions-YYYYMMDD.jsonl`. One file per UTC day, 1 MiB size cap with one backup, seven-day retention: the same rotation as the health samples. Costs no extra tmux calls or pane reads; only what the daemon already observed is written. Long-lived processes pick the switch up on restart. |

Read the journal with `agent-deck session metrics <id> --json` (per session) or `agent-deck health --json` (the `sessions` roll-up).

## [observability] Section

Retention for the local observability data of each profile: the status
history in `state.db`, and the security signals, session links and errors,
and trace spans and events in `trace.db`. agent-deck prunes once when the TUI
or web server starts, next to the cost-event purge. Nothing leaves the
machine. Guide: [observability](https://github.com/asheshgoplani/agent-deck/blob/main/docs/guide/observability.md).

```toml
[observability]
status_history_days  = 30   # days of session status history to keep
security_days        = 90   # days a security signal is kept after it was last seen
links_days           = 90   # days of session PR/review links and error counts
trace_days           = 30   # days of trace spans and events
security_alert_hours = 24   # how long a new high security signal shows as UNSAFE in `agent-deck stats`
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `status_history_days` | int | `30` | Days of session status history (`state.db` table `status_history`, see [obs-status-history](https://github.com/asheshgoplani/agent-deck/blob/main/docs/reference/obs-status-history.md)) to keep. Each live session keeps its newest row however old, since it says what the session is in now. `0` or unset means 30; a negative value turns pruning off. |
| `security_days` | int | `90` | Days a host security signal (`trace.db` table `obs_security_signal`, see [obs-security-signals](https://github.com/asheshgoplani/agent-deck/blob/main/docs/reference/obs-security-signals.md)) is kept after the last probe run that saw it. `0` or unset means 90; a negative value turns pruning off. |
| `links_days` | int | `90` | Days of session PR/issue/review links (by first seen) and error counts (by last seen) in `trace.db` (`obs_session_link`, `obs_session_error`, see [obs-session-links](https://github.com/asheshgoplani/agent-deck/blob/main/docs/reference/obs-session-links.md)). `0` or unset means 90; a negative value turns pruning off. |
| `trace_days` | int | `30` | Days of trace spans (by start) and events in `trace.db`; a trace left with neither goes too. `0` or unset means 30; a negative value turns pruning off. |
| `security_alert_hours` | int | `24` | How long a new high security signal (first seen after the first probe run, still present) shows in the UNSAFE block at the top of `agent-deck stats`. `0`, unset or negative means 24; capped at 876000 (100 years). |

## [status] Section

Status detection settings (docs/status-detection.md).

```toml
[status]
shell_running_indicator = false
background_shell_hold = "3m"
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `shell_running_indicator` | bool | `false` | Show a `shell` tool session as running while its pane's foreground command is a non-interactive process (`node` from `yarn dev`, `java` from `mvn spring-boot:run`). |
| `background_shell_hold` | duration | `"3m"` | How long after its launch a Claude `run_in_background` shell keeps a finished turn `running` / `background-work`. Past it the session reads `waiting`, even if the shell is a build that still runs (its done notification or a conductor/goal wake can then fire mid-build). `"0"` restores the earlier rule: the footer's shell counter alone keeps the session running, so a leftover dev server pins it green. An invalid or negative value is logged and the default applies. |

## [performance] Section

Background-work sharing between concurrent agent-deck instances (e.g. multiple `-g <scope>` TUIs open against the same state.db).

```toml
[performance]
claim_polling = true   # Opt-in: dedupe status polling across concurrent instances
status_interval_seconds = 2 # Local TUI sweeps, clamped to 1-10 seconds
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `claim_polling` | bool | `false` | When `true`, each session is actively polled (tmux status scan, live pipe attach) by exactly one instance instead of every open instance polling every session redundantly. Instances take ownership of sessions in their `-g` scope via a `session_claims` table in `state.db`, refreshing a heartbeat each sweep; a session with no live claim (owner heartbeat older than 15s, or no claim row at all) is up for grabs by the next instance that sees it in scope. Every 30s the elected primary instance additionally slow-polls **orphaned** sessions — those no scoped instance currently claims — so their statuses and notifications keep working even with no dedicated owner. Claims for sessions no longer present in the `instances` table (deleted, or archived-then-purged) are pruned periodically so the table cannot grow unbounded over a long-lived process. Default `false` preserves today's behavior: every instance polls every session it can see. |

`status_interval_seconds` controls only local TUI status sweeps. Zero/unset uses
2 seconds; nonzero values are clamped to 1-10 seconds. Immediate refresh requests
remain immediate, and slow sweeps retain the existing backoff ceiling.
Remote sessions use the separate `fetchRemoteSessions` path controlled by
`[ui] remote_session_refresh_secs`; notifier and preview cadences are unchanged.
The setting is loaded when the TUI starts, not dynamically by active sessions.

## [core] Section

The one-core command registry and its daemon (`docs/core-registry.md`, `docs/daemon-protocol.md`).

```toml
[core]
daemon = false   # Opt-in: send --json=envelope requests to `agent-deck daemon serve`
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `daemon` | bool | `false` | When `true`, a `--json=envelope` request of a registry command (`session start/stop/restart`, `list`, `group list`) is sent to the profile's daemon if one answers on its socket, and runs in process when none does, so the CLI keeps working with the daemon dead. Every other request, and every request when `false`, runs in process exactly as before; the socket is never dialled. |

## [macapp] Section

Switches for the Mac app surface (`docs/macapp-core.md`). All are off by default.

```toml
[macapp]
plugins = false            # Opt-in: limits --json and events publish --kind macapp.<name>
transcript_events = false  # Notify daemon publishes session.transcript frames
status_events = false      # Status owners publish session.status and session.turn frames
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `plugins` | bool | `false` | Enables `limits --json` and `events publish` for `macapp.*` kinds other than the Mac app's own frames (`macapp.open`, `macapp.open.ack`, `macapp.switch`, `macapp.switch.ack`, `macapp.browser.response`, `macapp.app.focus`, `macapp.ask.seen`); `macapp.ask` and `macapp.ask.ack` are never admitted (only `agent-deck ask` publishes them); `macapp.browser.request` also needs [`[browser] enabled`](#browser-section). Off by design: turning it on needs explicit consent, so `agent-deck config set macapp.plugins true` exits 2 with `CONSENT_REQUIRED` unless it gets `--yes` (or `-y`), or a `y` at the interactive prompt in a terminal. Turning it off needs no consent. While it is off, `limits` and `events publish` exit 2 and name the command to run: `agent-deck config set macapp.plugins true --yes`; under `--json` the error carries a `hint` object (`key`, `value`, `command`, `argv`, `consent`, `docs`) the Mac app can show before it runs `argv`. |
| `transcript_events` | bool | `false` | The notify daemon publishes a `session.transcript` frame whenever a live session's native transcript grows. Restart required. |
| `status_events` | bool | `false` | Every status owner (TUI poller, notify daemon) publishes `session.status` and `session.turn` frames on each status transition. |

## [voice] Section

Owner rules of the voice desk (`agent-deck voice do`, [docs/voice-desk.md](https://github.com/asheshgoplani/agent-deck/blob/main/docs/voice-desk.md)):
whose sessions a spoken command may reach. Read on every `voice do` call; no restart.

```toml
[voice]
owner_groups   = ["team/alex"]   # his groups, each with its subgroups
owner_profiles = ["work"]        # every session of these profiles is his
home           = "conductor-ops" # the session voice talks to by default (id or title)

[voice.people.sam]               # someone else whose sessions the deck can see
groups   = ["team/sam"]
profiles = []
names    = ["samuel"]            # other spoken names; the key "sam" is always one
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `owner_groups` | list of group paths | `[]` | The owner's groups. A group covers its subgroups. |
| `owner_profiles` | list of profiles | `[]` | Profiles whose every session is the owner's. |
| `home` | session id or title | `""` | The session voice talks to by default and "go home" returns to. Empty, or the session is gone: his conductor session by the owner rules (`error` says when the configured one is gone). `agent-deck voice home --json` and the `home` field of `voice state --json` report it (`source`: `config`, `default` or `none`). |
| `people.<name>.groups` | list of group paths | `[]` | Another person's groups. Their sessions are refused by name ("That is Sam's session."), never acted on. |
| `people.<name>.profiles` | list of profiles | `[]` | Profiles that are wholly that person's. |
| `people.<name>.names` | list of strings | `[]` | Other spoken names of that person; a spoken name holding one is refused even when no session matches. |

With both owner lists empty, every session not listed under a person counts as the owner's. With an owner list set, a
session in nobody's list is not a voice target at all. The most specific rule wins (a longer group path beats a
shorter one, a group beats a whole profile); a tie between the owner and a person goes to the person.

## [browser] Section

The opt-in for `agent-deck browser <op>` (docs/macapp-browser.md). Off by default.

```toml
[browser]
enabled = true          # every profile

[profiles.work.browser]
enabled = false         # this profile only; overrides [browser]
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `browser.enabled` | bool | `false` | Allows `agent-deck browser <op>` and `events publish --kind macapp.browser.request` on this host. While off, both refuse before anything is published: exit 2, JSON code `BROWSER_DISABLED`, and the message names the setting and the command to turn it on. `agent-deck config set browser.enabled true`. |
| `profiles.<name>.browser.enabled` | bool | none | Per-profile override of `browser.enabled`, either way. `agent-deck config set profiles.<name>.browser.enabled true`. |

Browser requests also need `[macapp] plugins = true`. Both are opt-ins, not security boundaries: an agent on the host can edit its config. The Mac app enforces the browser policy.

## [ask] Section

`agent-deck ask secret|choice|text` asks the owner in a dialog (docs/ask.md). On by default.

```toml
[ask]
enabled = true                 # false refuses every request and every deliver
secret_scopes = ["conductor/"] # vault scopes ask secret may write
allow_sandboxed = false        # let sessions that run in a sandbox ask
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `enabled` | bool | `true` | `false` makes `ask` refuse every request (exit 2) and `ask deliver` refuse every answer. |
| `secret_scopes` | list of strings | `["conductor/"]` | Scope prefixes `ask secret <scope/NAME>` may write; `"conductor"` and `"conductor/"` mean the same scope. An empty list allows no secret requests. Checked again on deliver. |
| `allow_sandboxed` | bool | `false` | Lets sessions that run in a sandbox ask; otherwise their requests are refused. |

There is no key for the vault command: the vault is the fixed `/usr/local/bin/deck-secret`, which must be root-owned. These keys are guard rails an agent on the host can edit, not security boundaries.

## [feedback] Section

In-product feedback and problem reports (`agent-deck feedback`).

```toml
[feedback]
disabled = false        # true stops the passive rating prompts
agent_reports = false   # true lets agent sessions post with --from-agent
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `disabled` | bool | `false` | Suppresses the passive feedback rating prompts. Set when you answer `n`; `agent-deck feedback` asks to re-enable. |
| `agent_reports` | bool | `false` | Lets agent sessions post public GitHub issues, "seen again" comments and "is it fixed" answers as this machine's `gh` account (`feedback bug|idea --from-agent`, `feedback fixed --from-agent`). Off means those refuse with `consent_required`; `--yes` does not stand in. A person turns it on with `agent-deck feedback agent-consent`, which shows where it posts, as which account and what is posted, then asks y/N; `--off` turns it off. |

## [tmux] Section

How agent-deck drives tmux: which server its sessions live on, and which tmux options it sets on them.

```toml
[tmux]
socket_name = ""              # "" = share the user's default tmux server
mouse = true                  # false = terminal keeps raw mouse events
inject_status_line = true     # false = agent-deck never touches the tmux status line
clear_on_restart = false      # true = wipe scrollback on session restart
window_style_override = ""    # "default" lets the terminal background show through
detach_key = ""               # alias for [hotkeys].detach, e.g. "ctrl+d"
launch_as = ""                # "", "scope", "service", "direct", "auto"
options = { "history-limit" = "50000" }   # raw tmux options, applied after agent-deck's defaults
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `socket_name` | string | `""` | tmux `-L <name>` selector for every agent-deck spawn. Empty shares the user's default server at `$TMUX_TMPDIR/tmux-<uid>/default`. Set it to isolate agent-deck onto its own tmux server, so its global option and key-binding writes never touch the user's interactive tmux, and a `tmux kill-server` in a shell cannot take managed sessions down. Captured per session at creation time — changing it later does **not** migrate existing sessions. CLI `--tmux-socket <name>` wins over this value. See "Socket Isolation" in docs/guide/sessions.md. |
| `indic_zero_width_marks` | bool | see the description | Gives Indic spacing vowel signs zero width on the tmux server so glibc tmux lays out Hindi, Bengali or Tamil text the way Claude Code does (#2334). Applied only on tmux versions that support it. |
| `binaries` | table | — | tmux binary per `-L` socket name, e.g. `binaries = { deck36 = "/usr/local/opt/tmux-3.6/bin/tmux" }`. agent-deck runs that binary for every call on that socket (commands, new-session, attach, control pipes, the version probe that gates `indic_zero_width_marks`). Other sockets and the default server run `tmux` from PATH. A tmux client only talks to a server of its own version (a 3.4 client gets "server exited unexpectedly" from a 3.6a server), so this lets a newer tmux serve one socket while older servers keep running. Move a stopped session there with `agent-deck session set <id> tmux-socket <name>`, then start it. Name the file exactly `tmux`, in a directory of its own: that directory goes first on PATH in the socket's panes so a bare `tmux` there reaches the right server (config load warns otherwise). |
| `mouse` | bool | `true` | `false` never sets tmux `mouse on`, so the terminal emulator keeps raw control of mouse events — required by the VS Code Linux integrated terminal for click-drag selection. Applies both at session creation and on the reconnect configuration pass. |
| `inject_status_line` | bool | `true` | `false` leaves the tmux status bar alone, and also disables agent-deck's global tmux notification bar and key bindings, so the runtime stops mutating global tmux options. |
| `clear_on_restart` | bool | `false` | `true` wipes the scrollback buffer on session restart (`respawn-pane`) instead of preserving the previous run's output. |
| `window_style_override` | string | `""` | Sets `window-style` and `window-active-style` for all sessions, overriding the theme. `"default"` lets the terminal emulator's background show through. Takes precedence over the same keys in `options`. |
| `detach_key` | string | `""` | Alias for `[hotkeys].detach` (`"ctrl+<letter>"`). Used only when `[hotkeys].detach` is absent; empty keeps the built-in Ctrl+Q. |
| `launch_as` | string | `""` | Spawn form for new tmux servers: `"scope"` (`systemd-run --user --scope`), `"service"` (systemd unit with restart-on-failure), `"direct"` (plain `tmux new-session`), `"auto"` (service where a systemd user manager exists, else direct). Empty defers to `launch_in_user_scope`. Unknown values are ignored rather than silently changing the spawn path. |
| `launch_in_user_scope` | bool | platform | Launch new tmux servers under the user's systemd manager so they survive an SSH login scope teardown. Default: `true` on Linux hosts where `systemd-run --user` works, `false` elsewhere. Ignored when `launch_as` is set. |
| `options` | table | — | Raw tmux options applied after agent-deck's own defaults. See below. |

### [tmux.options] — raw tmux options

Each pair is applied as `tmux set-option -t <session> -q <key> <value>` after agent-deck's defaults, so it wins over them. Either spelling works:

```toml
[tmux]
options = { "history-limit" = "50000" }

# or
[tmux.options]
history-limit = "50000"
```

Setting a key here does more than add an option: for the keys agent-deck sets itself, **an explicit entry opts out of agent-deck's default for that key entirely** ([#1625](https://github.com/asheshgoplani/agent-deck/issues/1625)), so your value — or the one in your own `~/.tmux.conf` — is what survives. The keys that behave that way:

| Key | agent-deck default | Why it exists |
|-----|--------------------|---------------|
| `escape-time` | `10` | tmux's 500ms default makes Vim and editors feel sluggish. |
| `extended-keys` | `on` | Forwards Shift+Enter and other modified keys to the agent (tmux 3.2+). `off` also stops Agent Deck from requesting xterm `modifyOtherKeys` from the outer terminal, avoiding dropped modified Unicode keys with tmux 3.4. A deliberate `set -s extended-keys off` in your tmux config needs this opt-out to survive. The value must be the quoted TOML string `"off"` (an unquoted `false` fails the whole config decode); case and surrounding spaces are ignored. With `off`, Shift+Enter acts like Enter: the dashboard's Shift+Enter (open in a new tab/window) attaches in place and Shift+Enter in prompt dialogs submits instead of inserting a newline. Ctrl+J and Alt+Enter still insert a newline. The setting is read at startup and when Agent Deck restarts itself in place; a live edit of `config.toml` takes effect after a restart. |
| `extended-keys-format` | `csi-u` | Delivers modified keys as `ESC[13;2u` (the kitty form Claude Code reads) rather than xterm's `ESC[27;2;13~`, which Claude Code ignores. |
| `terminal-features` | `*:hyperlinks:extkeys` | OSC 8 hyperlink tracking plus extended key reporting. Server-wide — see the note below. |
| `window-size` | `latest` (`largest` on tmux < 3.1) | The window follows the client that most recently attached, typed or resized, so two people on one session each see it full-size while using it; `smallest` boxed every larger terminal into a corner with dots, `largest` produced a size no client could show once geometries crossed. Accepted values: `largest`, `smallest`, `manual`, `latest`. |
| `aggressive-resize` | `on` | Only resizes windows that are actively viewed, avoiding cross-window resize storms. Accepted values: `on`, `off`, `yes`, `no`, `1`, `0`. |
| `window-style`, `window-active-style` | theme value | Prevents color issues in some terminals. `window_style_override` above is the friendlier way to set these. |
| `remain-on-exit` | `on` for sandbox and one-shot sessions only | Keeps a dead pane readable instead of tearing it down with the answer still in it. Not set for ordinary sessions. |

**`terminal-features` is a server option.** It is an array on the tmux *server*, shared by every session on that socket, and it survives every agent-deck restart because the server does. Versions up to v1.15.0 appended to it on each session configuration pass without checking whether the entry was already there, which grew it without bound and eventually corrupted the display ([#2061](https://github.com/asheshgoplani/agent-deck/issues/2061)). agent-deck reads exact indexed entries and removes duplicates with guarded indexed deletions. New entries use the stable shared slot `terminal-features[2147483647]` and tmux's atomic no-overwrite operation, which works on tmux 3.4 as well as newer versions. This highest signed array index is sparse: it orders the owned entry after lower indices without allocating the intervening slots. Concurrent initializers target the same slot; foreign appends and replacements are never reconstructed or overwritten.

A foreign value at that slot, including an explicitly empty value, wins. Agent-deck leaves it untouched and does not append elsewhere. If a complete read after the attempt still finds no exact owned entry, logs report `terminal_features_installation_deferred`; an incomplete verification reports `terminal_features_installation_unverified`. Freeing the slot permits installation on a later pass, or you can set an explicit override. Existing owned entries at other indices are honored. Cleanup leaves duplicates untouched when the read contains comma-bearing or blank values, and an unreadable array is never changed. Concurrent changes or a timeout can leave cleanup for a later pass. To inspect or reset it by hand:

```bash
tmux show-options -s terminal-features | wc -l   # a healthy server: a handful of lines
tmux set -su terminal-features                   # reset to tmux's built-in defaults
```

Add `-L <socket_name>` to both when `socket_name` is set. See [troubleshooting](troubleshooting.md) for the full symptom list.

**`window-size` and `aggressive-resize` reach every window through a server hook.** Both are window options, so agent-deck sets them on the initial window at session start, on windows it opens itself and on every existing window again before each attach (`resize-window` pins a window to `manual`, and a session created by an older build keeps its `smallest`), and installs one `after-new-window` hook in the reserved slot `after-new-window[2259]` of the tmux server's global hook array for windows opened any other way (`prefix c`, an agent's own `tmux new-window`). The hook reads the session's `@agentdeck_window_size` / `@agentdeck_aggressive_resize` options, which carry your `[tmux.options]` value or the default above, and leaves sessions agent-deck did not start alone. Like `terminal-features`, the hook is server state: it persists after agent-deck exits or is uninstalled, a foreign entry at that index is never overwritten, and it needs tmux 3.0 or newer (hooks became array options there; older servers get only the initial and agent-deck-opened windows). Only values from the accepted lists above are published to the hook; anything else is logged and skipped, so a typo cannot make `new-window` fail. Remove it with `agent-deck tmux-hooks uninstall`, which touches the slot only when it holds agent-deck's hook; `agent-deck tmux-hooks status` shows what is there.

## Skills Registry (Outside config.toml)

Skill source discovery and project attachment state are not stored in the agent-deck config file.

**Global source registry:**
- `~/.agent-deck/skills/sources.toml`
- Includes default sources:
  - `pool` -> `~/.agent-deck/skills/pool`
  - `claude-global` -> `~/.claude/skills` (or active Claude config dir)

**Project attachment state:**
- `<project>/.agent-deck/skills.toml` (managed manifest)
- `<project>/.claude/skills` (materialized links/copies for Claude-compatible sessions)
- `<project>/.agents/skills` (materialized links/copies for Gemini, Codex, and Pi sessions)

**Manage via CLI:**
```bash
agent-deck skill source list
agent-deck skill source add team ~/src/team-skills
agent-deck skill source remove team
```

**Declarative per-group/per-conductor loadout:** `[groups.X.claude].skills`,
`.plugins`, and `.mcps` (and the conductor mirror) list entries that agent-deck attaches
automatically — at session create (`add` / `launch`) and re-asserted before
every start/restart — through this same registry and attach machinery,
exactly as if `skill attach` / `mcp attach` had been run by hand. The
loadout is an attach-only floor:

- already attached and healthy → no-op; a deleted symlink re-materializes
- a real directory or foreign symlink at the target → skip + warning,
  never clobbered (a human-placed dir beats config)
- an entry missing from the registry / `[mcps.*]` catalog → skip + warning
- removing an entry from config does NOT detach — subtraction is a
  deliberate `skill detach`

Skill-store entries may be plain directory skills (`SKILL.md`) or full Claude
Code plugins (`.claude-plugin/plugin.json`); both materialize as project
skills. SSH sessions are skipped (no local project path). See
[Per-group / per-conductor Claude overrides](#per-group--per-conductor-claude-overrides).

## [mcp_pool] Section

Share MCP processes across sessions via Unix sockets.

```toml
[mcp_pool]
enabled = false             # Enable socket pooling
pool_all = false            # Pool ALL MCPs
exclude_mcps = []           # Exclude from pool_all
fallback_to_stdio = true    # Fallback if socket fails
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `enabled` | bool | `false` | Master switch for pooling. |
| `pool_all` | bool | `false` | Pool all available MCPs. |
| `exclude_mcps` | array | `[]` | MCPs to exclude when `pool_all=true`. |
| `fallback_to_stdio` | bool | `true` | Use stdio if socket unavailable. |
| `auto_start` | bool | | Deprecated, no effect (see below). |
| `show_pool_status` | bool | | Deprecated, no effect (see below). |

**Deprecated, no effect:** `auto_start`, `shutdown_on_exit`, `show_pool_status`, `port_start`, `port_end`, `start_on_demand` and `socket_wait_timeout` still load but change nothing (the pool starts whenever `enabled = true`, and quitting the TUI asks whether to stop it). Loading a config that sets one logs a `config_key_ignored` warning; remove them.

**Benefits:** 30 sessions x 5 MCPs = 150 processes -> 5 shared processes (90% memory savings).

**Socket location:** `<data dir>/sockets/mcp-<name>-<id>.sock` (for example `~/.agent-deck/sockets/`), private to your user. `<id>` is a short digest of the MCP's `command`, `args` and `env`, so several config homes that pool the same name with a different definition (for example another token) each run their own process, and only an identical definition shares one. A long name is shortened to keep the path within the 104-byte unix socket limit. The log is `<data dir>/logs/mcppool/<name>-<id>_socket.log`.

**Upgrading from a version with name-only sockets (`mcp-<name>.sock`):** sessions started before the upgrade keep that path in their MCP config. The pool also answers on `mcp-<name>.sock` while no other process does (the first definition of that name to start claims it), so those sessions reconnect without a restart. New sessions use the `mcp-<name>-<id>.sock` path. Restart an old session to move it to its own definition's socket. Sockets under `/tmp/agentdeck-mcp-*.sock` from old versions are ignored.

## [mcps.*] Section

Define MCP servers. One section per MCP.

### STDIO MCPs (Local)

```toml
[mcps.exa]
command = "npx"
args = ["-y", "exa-mcp-server"]
env = { EXA_API_KEY = "your-key" }
description = "Web search via Exa AI"
```

| Key | Type | Required | Description |
|-----|------|----------|-------------|
| `command` | string | Yes | Executable (npx, docker, node, python). |
| `args` | array | No | Command arguments. |
| `env` | map | No | Environment variables. |
| `description` | string | No | Help text in MCP Manager. |

### HTTP/SSE MCPs (Remote)

```toml
[mcps.remote]
url = "https://api.example.com/mcp"
transport = "http"   # or "sse"
headers = { Authorization = "Bearer token" }  # Optional auth headers
description = "Remote MCP server"
```

| Key | Type | Required | Description |
|-----|------|----------|-------------|
| `url` | string | Yes | HTTP/SSE endpoint URL. |
| `transport` | string | No | "http" (default) or "sse". |
| `headers` | map | No | HTTP headers (e.g., Authorization). |
| `description` | string | No | Help text in MCP Manager. |

### HTTP MCPs with OAuth Client Parameters

For servers that need a pre-registered OAuth client (the equivalent of `claude mcp add --transport http --client-id <id> <url>`), add a `[mcps.NAME.oauth]` table. agent-deck writes it as the `oauth` object of the generated Claude MCP config; Claude Code then runs the OAuth flow itself.

```toml
[mcps.work-api]
url = "https://mcp.example.com/mcp"
transport = "http"
[mcps.work-api.oauth]
  client_id = "your-client-id"
  callback_port = 8080
```

| Key | Type | Required | Description |
|-----|------|----------|-------------|
| `client_id` | string | No | Pre-registered OAuth client id (Claude `clientId`). |
| `callback_port` | int | No | Fixed local redirect port (Claude `callbackPort`). |
| `auth_server_metadata_url` | string | No | https URL overriding auth server discovery (Claude `authServerMetadataUrl`). |
| `scopes` | string | No | Space separated scopes to request (Claude `scopes`). |

The client secret is not a config key: Claude Code stores it in the system keychain. The `oauth` table currently applies to Claude sessions only; Codex, Cursor and OpenCode MCP configs ignore it.

### HTTP MCPs with Auto-Start Server

For MCPs that require a local server process (e.g., `piekstra/slack-mcp-server`), add a `[mcps.NAME.server]` block:

```toml
[mcps.slack]
url = "http://localhost:30000/mcp/"
transport = "http"
description = "Slack 23+ tools"
[mcps.slack.headers]
  Authorization = "Bearer xoxb-token"
[mcps.slack.server]
  command = "uvx"
  args = ["--python", "3.12", "slack-mcp-server", "--port", "30000"]
  startup_timeout = 5000
  health_check = "http://localhost:30000/health"
  [mcps.slack.server.env]
    SLACK_API_TOKEN = "xoxb-token"
```

| Key | Type | Required | Description |
|-----|------|----------|-------------|
| `command` | string | Yes | Server executable. |
| `args` | array | No | Command arguments. |
| `env` | map | No | Server environment variables. |
| `startup_timeout` | int | No | Timeout in ms (default: 5000). |
| `health_check` | string | No | Health endpoint URL (defaults to main URL). |

**How it works:**
- Agent-deck starts the server automatically when the MCP is attached
- If the URL is already reachable (external server), uses it without spawning
- Health monitor restarts failed servers automatically
- CLI: `agent-deck mcp server status/start/stop`

### Common MCP Examples

```toml
# Web search
[mcps.exa]
command = "npx"
args = ["-y", "@anthropics/exa-mcp"]
env = { EXA_API_KEY = "xxx" }

# GitHub
[mcps.github]
command = "npx"
args = ["-y", "@modelcontextprotocol/server-github"]
env = { GITHUB_TOKEN = "ghp_xxx" }

# Filesystem
[mcps.filesystem]
command = "npx"
args = ["-y", "@modelcontextprotocol/server-filesystem", "/path"]

# Sequential thinking
[mcps.thinking]
command = "npx"
args = ["-y", "@modelcontextprotocol/server-sequential-thinking"]

# Playwright
[mcps.playwright]
command = "npx"
args = ["-y", "@anthropics/playwright-mcp"]

# Memory
[mcps.memory]
command = "npx"
args = ["-y", "@modelcontextprotocol/server-memory"]
```

## [tools.*] Section

Define custom AI tools.

```toml
[tools.my-ai]
command = "my-ai-assistant"
icon = "🧠"
busy_patterns = ["thinking...", "processing..."]
env_file = "~/.my-ai.env"
env = { API_KEY = "secret:my-ai", BASE_URL = "https://api.example.com" }   # secret:NAME: stored with `agent-deck secret set my-ai`
# Optional: resume the same conversation after restart / reboot
resume_flag = "--resume"
# session_id_env = "MY_AI_SESSION_ID"   # optional live capture into tmux env
```

| Key | Type | Required | Description |
|-----|------|----------|-------------|
| `command` | string | Yes | Command to run. |
| `icon` | string | No | Emoji for TUI (default: 🐚). |
| `busy_patterns` | array | No | Strings indicating busy state. |
| `env_file` | string | No | A .env file sourced for this tool only. Sourced after global `[shell].env_files`. See [Path Resolution](#path-resolution). |
| `env` | map | No | Inline environment variables exported for this tool. These take highest priority, overriding both `[shell].env_files` and `env_file`. Values are single-quoted to prevent shell expansion. |
| `resume_flag` | string | No | CLI flag used to resume a conversation (e.g. `"--resume"`). When set and a conversation id is known, restart emits `<command> <resume_flag> <id>`. |
| `session_id_env` | string | No | Tmux environment variable that holds the live conversation id. When present, agent-deck reads it and **persists** it to `tool_data.generic_session_id` so resume still works after reboot (when tmux is gone). |
| `output_format_flag` | string | No | Flag for headless JSON output used with `session_id_json_path` to capture an id on first start (optional; many TUIs need a manual bind instead). |
| `session_id_json_path` | string | No | `jq` path extracting the session id from JSON output (pairs with `output_format_flag`). |
| `dangerous_flag` / `dangerous_mode` | string / bool | No | Optional auto-approve flag (e.g. `"--always-approve"`). |

**Session environment.** A custom tool starts with the same session variables as a built-in tool: `AGENTDECK_INSTANCE_ID`, `AGENTDECK_TITLE`, `AGENTDECK_TOOL` (the `[tools.<name>]` name) and `AGENTDECK_PROFILE`, plus `AGENTDECK_IDENTITY_FILE` when `[launch] inject_identity` is on. They are set on the tool's command line, after `env_file` and `env`, so they are in the process environment from its first instruction, on start and on restart.

**Reboot-safe resume.** Built-in tools (Claude, Gemini, Codex, OpenCode, Pi, Cursor, Hermes, …) store conversation ids in SQLite automatically. Custom `[tools.*]` tools previously only kept an id in live tmux env: set `resume_flag`, then bind once with `agent-deck session set <title> tool-session-id <id>` (or export `session_id_env` from the tool so agent-deck can write-through). After that, restart/reboot rebuilds `<command> <resume_flag> <id>` without re-picking a chat. Applies to every custom tool entry (not one vendor). Do **not** use bare “continue last in cwd” when many seats share one path — it attaches the wrong conversation.

**Where a stored conversation id applies.** The id is recorded together with the tool it was captured for and the location the session runs at (the project path, or `host:path` for an `--ssh` session). It is only replayed while both still match. Changing the session's tool, moving it to another directory, or pointing it at a remote host leaves the id stored but not eligible for resume — the tool starts a fresh conversation, and moving the session back makes the id usable again. This is deliberate: a conversation belongs to one tool on one machine, and replaying an id outside that would resume the wrong chat.

**Tools that report an id but export nothing.** When a tool declares `output_format_flag` + `session_id_json_path` but no `session_id_env`, agent-deck captures the id inside the pane and publishes it into the tmux variable `AGENTDECK_TOOL_SESSION_ID`, from which it is persisted like any other. Nothing to configure; a tool that declares its own `session_id_env` keeps precedence.

**Not covered: `--ssh` sessions that rely only on the capture path.** The capture runs on the remote host, and the tmux variable it would publish into lives on the controller, which nothing inside the remote shell can reach — so the publish is not emitted for remote sessions at all, rather than emitted and silently lost. A remote custom tool therefore persists its conversation only if it exports `session_id_env` (which agent-deck reads back through the pane) or if you bind it once with `agent-deck session set <title> tool-session-id <id>`. Resume itself works normally either way; it is the automatic capture that does not survive a reboot here.

**Built-in icons:** claude=🤖, gemini=✨, opencode=🌐, codex=💻, copilot=🐙, hermes=☤, cursor=📝, shell=🐚

## Path Resolution

All `env_file` and `env_files` path values support the following formats:

| Format | Example | Resolves to |
|--------|---------|-------------|
| Absolute path | `/etc/agent-deck/.env` | Used as-is |
| `~` (tilde) | `~/.claude.env` | Expanded to home directory (e.g., `/home/user/.claude.env`) |
| Environment variables | `$HOME/.claude.env` | Expanded via `os.ExpandEnv` (e.g., `/home/user/.claude.env`) |
| `${VAR}` syntax | `${XDG_CONFIG_HOME}/env` | Expanded via `os.ExpandEnv` |
| Relative path | `.env`, `config/.env` | Resolved relative to the session's working directory. Sourced only when that folder is trusted under [`[security]`](#security-section) (always true on an install from before v1.16.34, where `auto_trust_folders` stays on); otherwise skipped with a pane warning |

Environment variable expansion (`$HOME`, `$USER`, `${VAR}`, etc.) is applied before determining whether a path is absolute or relative. This means `$HOME/.env` correctly resolves to an absolute path rather than being treated as relative.

## Deprecated Keys

These keys still load, so an older config.toml keeps working and saving the
config keeps them, but they change nothing. Loading a config that sets one logs
a `config_key_ignored` warning naming the key. Remove them.

| Key | Why it has no effect |
|-----|----------------------|
| `[mcp_pool]` `auto_start`, `shutdown_on_exit`, `show_pool_status`, `port_start`, `port_end`, `start_on_demand`, `socket_wait_timeout` | The pool starts whenever `enabled = true`; quitting the TUI asks whether to stop it. |
| `[hermes]` `dashboard_url`, `api_token_env` (also under `[groups.<name>.hermes]` and `[conductors.<name>.hermes]`) | No Hermes dashboard integration reads them. |
| `[hermes]` `workspace_dir` | Nothing reads it; Hermes sessions have no shared workspace directory. |
| `[openclaw]` `auto_sync` | Never wired to TUI startup; run `agent-deck openclaw sync`. |
| `[costs]` `currency` | Costs are always shown in USD. |
| `[watcher.alerts]` (`enabled`, `channels`, `debounce_minutes`) | No alerts bridge reads it. |

## Complete Example

```toml
default_tool = "claude"

[shell]
env_files = ["~/.agent-deck.env"]
init_script = "~/.agent-deck/init.sh"
ignore_missing_env_files = true

[claude]
config_dir = "~/.claude"
dangerous_mode = true
env_file = "~/.claude.env"

[profiles.work.claude]
config_dir = "~/.claude-team"

[gemini]
yolo_mode = true
env_file = "~/.gemini.env"

[opencode]
env_file = "~/.opencode.env"

[codex]
command = "codex"
yolo_mode = false
env_file = "~/.codex.env"

[copilot]
env_file = "~/.copilot.env"

[hermes]
command = "hermes --model gpt-5.5-pro --provider openai"
env_file = "~/.hermes.env"
yolo_mode = false

[muse]
command = "muse --trust-workspace"
env_file = "~/.muse.env"
yolo_mode = false

[docker]
default_enabled = false
mount_ssh = true

[worktree]
default_location = "sibling"
auto_cleanup = true
branch_prefix = "$USER/"

[logs]
max_size_mb = 10
max_lines = 10000
remove_orphans = true

[updates]
check_enabled = true
check_interval_hours = 24

[global_search]
enabled = true
tier = "auto"
recent_days = 90

[mcp_pool]
enabled = false

[mcps.exa]
command = "npx"
args = ["-y", "exa-mcp-server"]
env = { EXA_API_KEY = "your-key" }
description = "Web search"

[mcps.github]
command = "npx"
args = ["-y", "@modelcontextprotocol/server-github"]
env = { GITHUB_TOKEN = "ghp_xxx" }
description = "GitHub access"
```

## Environment Variables

| Variable | Purpose |
|----------|---------|
| `AGENTDECK_PROFILE` | Override default profile |
| `AGENT_DECK_HOME` | Absolute directory for a separate local deck’s config, data and caches. The deck selects its own tmux socket. Empty or unset keeps the usual layout. |
| `CLAUDE_CONFIG_DIR` | Override Claude config dir |
| `AGENTDECK_DEBUG=1` | Enable debug logging |
| `AGENTDECK_IDENTITY_FILE` | Set in every spawned session: path of the model-readable identity block for that session (see `[launch] inject_identity`) |

## Data Locations

With `AGENT_DECK_HOME` set to an absolute path, the directory holds `config.toml`, `profiles/`, hooks, logs and caches. The table below applies only to the ordinary deck. Migration and hosted services are unavailable with a custom home.

Session state lives in one **profile store** per profile: `profiles/<profile>/state.db` under a single data root, either the XDG data dir (`$XDG_DATA_HOME/agent-deck`, default `~/.local/share/agent-deck`) or the legacy `~/.agent-deck`. Which root is active is decided per process by this table, never by a bare directory stat or by which copy has more rows:

| legacy `profiles/` | XDG `profiles/` | active root | reason |
|---|---|---|---|
| absent | absent | XDG | `default_new` (fresh install) |
| present | absent | legacy | `legacy_only` |
| absent | present | XDG | `xdg_only` |
| present | present, with `profiles/.active-root` | XDG | `active_root_marker` (migrated; the legacy copy is ignored) |
| populated or unreadable | empty | legacy | `stray_xdg_store` + WARNING |
| empty | populated or unreadable | XDG | `stray_legacy_store` + WARNING |
| populated | unreadable | legacy | `xdg_store_unreadable` + WARNING |
| unreadable | populated | XDG | `legacy_store_unreadable` + WARNING |
| anything else (both populated, both empty, both unreadable), no marker | | legacy | `no_marker_legacy` + WARNING |

"Empty" means every store under the root opens read-only and holds 0 session rows; an unreadable store is unknown and never counts as empty. The marker `profiles/.active-root` is written only by `agent-deck migrate-paths` (which also sets an empty stray XDG `profiles/` aside as `profiles.stray-<timestamp>` before copying, and leaves the legacy directory untouched); a `profiles/` directory that a stray process created never carries one, and moving the XDG `profiles/` aside removes the pin with it. Already-migrated installs (both copies populated, no marker) get the marker by running `agent-deck migrate-paths --force` once: existing XDG files are kept, missing ones copied from legacy. A running TUI keeps the root it started with. A new `state.db` is created only when the profile has no store under the other root; otherwise the open fails with `profile store exists under the other data root` instead of silently creating an empty twin.

The decision is emitted once per process: the TUI and the notify daemon log `store_selected path=... reason=...` (and a `WARN` named after the reason, e.g. `stray_xdg_store`, with the offending path) to `debug.log`; every other CLI process prints the same WARNING once on stderr (hook, completion, doctor, health and migrate-paths stay silent there). `agent-deck doctor` (and the `health` flags) print both roots with their session counts, unreadable stores, the marker and the active root, plus the WARNING or, for a migrated layout, a note that the legacy copy can be moved aside. Sandboxed runs of agent-deck must export `HOME` first and the `XDG_*_HOME` variables in a second `export`, since `export HOME=$T XDG_DATA_HOME=$HOME/.local/share` expands the old `$HOME` and points a throwaway home at the real data dir.
