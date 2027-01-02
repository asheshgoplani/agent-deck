# CLI Command Reference

Complete reference for all agent-deck CLI commands.

## Table of Contents

- [Global Options](#global-options)
- [Basic Commands](#basic-commands) (incl. `update`, `whats-new`, `feedback`)
- [Shell Completion](#shell-completion)
- [Web Command](#web-command)
- [Session Commands](#session-commands)
- [Fleet Recovery Commands](#fleet-recovery-commands)
- [Autostart Commands](#autostart-commands)
- [Worktree Commands](#worktree-commands)
- [MCP Commands](#mcp-commands)
- [Skill Commands](#skill-commands)
- [Secret Commands](#secret-commands)
- [Group Commands](#group-commands)
- [Profile Commands](#profile-commands)
- [Inbox Commands](#inbox-commands)
- [Remote Commands](#remote-commands)
- [Health Command](#health-command)
- [Inbox Commands](#inbox-commands)
- [Codex Hook Commands](#codex-hook-commands)
- [DeepSeek Commands](#deepseek-commands)
- [Conductor Commands](#conductor-commands)

## Global Options

```bash
-p, --profile <name>    Use specific profile
--json                  JSON output
-q, --quiet             Minimal output
```

`--help` and `-h` are read-only on every human-facing command. Bare `help` is
recognized only in a command position; in a value position it remains usable
as a workspace, remote, session, or other identifier.

## Basic Commands

### add - Create session

```bash
agent-deck add [path] [options]
```

| Flag | Description |
|------|-------------|
| `-t, --title` | Session title |
| `-g, --group` | Group path |
| `-c, --cmd` | Tool/command (claude, codex, gemini, opencode, pi, shell, copilot, crush, muse, cursor, hermes, deepseek, kimi, devin, or a custom command string) — `shell` is a plain terminal with no AI tool attached |
| `--wrapper` | Wrapper command; use `{command}` placeholder |
| `--parent` | Parent session (creates child) |
| `--no-parent` | Disable automatic parent linking |
| `--mcp` | Attach MCP (repeatable) |
| `--install-codex-hooks` | Install a missing notify hook in the local session’s Codex home |
| `--attach` | Start and attach to the session immediately after creating it (requires an interactive terminal; not supported with `--ssh`/`--json`) |
| `--ssh <user@host>` | Run the session over SSH; this is a destination, not a registered remote name |
| `--remote-path <absolute-path>` | Working directory on the SSH host; an absolute positional path with `--ssh` is equivalent |
| `--hint key=value` | Durable recall hint (repeatable; single-valued per key, see `session annotate`) |
| `--tag <tag>` | Recall tag (repeatable) |
| `--ticket <id>` / `--why <text>` | Shorthands for `--hint ticket=` / `--hint why=` |
| `--yolo` | Gemini, Codex, Hermes: full auto-approve; Kimi: middle Ask When Needed tier (routine work runs, risky actions still ask) |
| `--auto` | Kimi only: Never Ask tier (full auto-approve) |

On Kimi, explicitly passing `--yolo=false` or `--auto=false` selects the Always Ask tier. On other tools, `--auto` is an error.

```bash
agent-deck add -t "My Project" -c claude .
agent-deck add -t "Child" --parent "Parent" -c claude /tmp/x
agent-deck add -g ard --parent "conductor-ard" -c claude .
agent-deck add -c "codex --dangerously-bypass-approvals-and-sandbox" .
agent-deck add -t "Research" -c claude --mcp exa --mcp firecrawl /tmp/r
agent-deck add -t "Quick" -c claude --attach .   # create → start → drop into the pane
```

Notes:
- Parent auto-link is enabled by default when `AGENT_DECK_SESSION_ID` is present and neither `--parent` nor `--no-parent` is passed. When the calling session is itself a sub-session, the new session starts top-level by default; set `[launch] nest_under_parent = true` to link it under the caller's parent instead (applies to `add` and `launch`, see config-reference.md). Either way, when the calling sub-session is a Claude session, or a `codex` session that is woken for its records (a conductor, or `[inbox] wake_parents = true`, whose wake line tells it to run `agent-deck inbox drain --json <id>`), the new session reports to it (`reports_to`, shown by `session show --json`, `list --json` and the `launch --json`/`add --json` result): its completions, questions, errors and turns go to the caller's inbox and wake it under the same rules as a parent, the caller lists it in `session children`, and, from a Claude caller, the kickoff carries the caller's `[agent-deck from:<id>]` envelope (a Codex caller's kickoff is not tagged, so it is woken through `wake_parents` or its conductor role only). The caller's own parent gets no copy, unless the caller is later removed, when a nested session's records fall back to its tree parent. A shell, another harness, or a Codex sub-session nothing wakes records no `reports_to`. `--no-parent` asks for an explicit peer, and a peer reports to nobody: it records no `reports_to`, so a coordinator that wants its workers' results must not pass it; `--no-transition-notify` keeps the link but sends no records. `session set-parent` and `session unset-parent` drop `reports_to`.
- `--attach` does create → start → attach in one step. Without an interactive terminal (or with `--json`) it exits non-zero with a clear error, leaving the session created and started so you can attach later.
- `--parent` and `--no-parent` are mutually exclusive.
- Explicit `-g/--group` overrides inherited parent group.
- If `--cmd` contains extra args and no explicit `--wrapper` is provided, agent-deck auto-generates a wrapper to preserve those args.
- SSH session identity is the SSH destination plus remote working directory. Configure key selection with `IdentityFile`/`Host` in `~/.ssh/config` or use `ssh-agent`; agent-deck has no private-key flag.

### launch - Create + start (+ optional message)

```bash
agent-deck launch [path] [options]
```

Examples:

```bash
agent-deck launch . -c claude -m "Review this module"
agent-deck launch . -c claude --account work -m "Review this module"
agent-deck launch . -c claude --model claude-opus-5 --effort high   # the dialog's Model / Reasoning effort rows
agent-deck launch . -g ard -c claude -m "Review dataset"
agent-deck launch . -c "codex --dangerously-bypass-approvals-and-sandbox"
agent-deck launch -g book-keeper -c claude   # no path: lands on the group's default_path
```

Notes:
- `[path]` omitted: resolves the target group's `default_path`, then the global `default_path` config key, then the group's most recent session path, then cwd — the same chain as `add` (#1303). An explicit `.` always means the current directory.
- `--color '#2f86d6'` saves the session tint before the first start so SessionStart hooks can read it. As with `session set <id> color`, use a quoted `#RRGGBB` value or an ANSI palette index from 0 to 255.
- `--account <name>` selects a named slot from `[profiles.<name>.claude].config_dir` for this session, matching `add --account`. Without `--account` (or `AGENTDECK_ACCOUNT`), `add` and `launch` put a Claude session on `[claude].default_account` when it is set, unless the target group or parent conductor has its own `config_dir` or `CLAUDE_CONFIG_DIR` is set in the environment (a child created from an agent-deck Claude session keeps that session's account); the same default the TUI's New Session dialog preselects.
- `--model <id>` and `--effort <level>` are the per-session overrides behind the TUI's Model ID and Reasoning effort rows (also on `add`). Effort levels: claude `low|medium|high|xhigh|max`, codex `minimal|low|medium|high|xhigh|max|ultra` plus any level the installed Codex advertises; other tools refuse the flag. When the installed Codex describes the chosen `--model`, only that model's levels are accepted. Both are echoed in `--json` output (`model`, `effort`) and by `session show --json`.
- `--model` accepts any ID: the model lists are suggestions, not an allowlist, and an ID the list lacks is passed to the tool as is.
- `launch -capabilities --json` (and `add -capabilities --json`) prints what this host can create: per tool `models`, `default_model`, `reasoning_efforts` and, when the installed CLI was probed, `model_efforts` (model ID to accepted efforts). For Codex the lists come from `codex debug models` (models with `visibility: list`, by priority), for OpenCode from `opencode models` (about 3s timeout), and for Kimi from `kimi provider list --json` (configured model aliases), each merged in front of the built-in catalog; Claude Code, Gemini and the rest use the built-in catalog. `[models.<tool>] extra` IDs come first, and a `[models.<tool>] list` replaces the whole list. The probe never sends a prompt, times out after about 1s (Codex and Kimi) or 3s (OpenCode), runs with the `VAR=value` prefix of the configured command (plus `[kimi].config_dir` as `KIMI_CODE_HOME` unless the prefix sets it), and its result is cached per CLI binary (path, mtime, size) in the cache dir (`model-probe/<tool>.json`) for up to a day. A missing CLI, a timeout, a non-zero exit or unrecognized output falls back to the built-in catalog; a failed probe is remembered (also on disk) for about a minute and then retried. Remote hosts report their own lists through their own `-capabilities`. Turn the probe off with `[models] probe = false`.
- `--install-codex-hooks` installs a missing notify hook in the local session’s Codex home before launch.
- `--account` requires an explicit name. If the next token is another launch flag, launch stops with an error before resolving a fallback account or creating a session; use `--account=<name>` when a name intentionally begins with a dash.
- `--hint/--tag/--ticket/--why` (also on `add`): durable recall hints written to state.db at creation (`docs/recall.md`). `launch` additionally derives `purpose` from the first line of `-m` and both commands derive `parent` for a child; an explicit `--hint purpose=` wins. Echoed in `--json` as `hints` and `tags`.
- `--trust-folder` (also on `add`): add the session's folder to `[security] trusted_folders`, so agent-deck pre-trusts it for Claude, Codex and Cursor and sources a relative `env_file` from it. Needed on a new install (v1.16.34+, where `auto_trust_folders` is off) for a headless launch in a folder the tool has never been allowed to open; without it Claude shows its "trust the files in this folder?" prompt first and the launch prints a note on stderr and, with `--json`, adds `"warnings": [{"code": "FOLDER_NOT_TRUSTED", "folder": "<dir>", "hint": "..."}]` to the result (a queued start logs `queued_start_folder_not_trusted` with the same code). The flag edits config.toml in place, so comments and layout are kept. Installs from before v1.16.34 keep pre-trusting every folder (config-reference.md, `[security]`).
- Kickoff envelope (#3131): when `launch` runs inside a session and links that session as the parent, a Claude child's initial message starts with the same `[agent-deck from:<parent id>]` line `session send` uses. The child's first turn is then a reply to its parent: an urgent result (completion sentinel, question, error) wakes an idle Claude parent even when it is not a conductor, and a plain answer stays info (unless the parent's `[inbox] wake_on` includes `info`). `--no-tag` or `[send] tag_sends = false` turns it off. Never tagged: a launch from a human shell, a `--parent` that is not the calling session (including a nested launch linked to the caller's own parent), a non-Claude parent or child, a bare slash command, and a child whose turns are not reported (`--no-transition-notify`, or `[notifications]` transition events off), because such a child answers an enveloped message with an explicit `session send`. A typed wake into any Claude or Codex session (a conductor's included), through inbox and `remote drain` wakes, is sent with `--require-input-prompt`, so it is skipped while that session shows a menu, a permission dialog or a Codex approval, and, like every wake, it never types over text left in the input box; the long-running daemon then retries a wake refused before anything was typed (one loop per session, bounded backoff, while the record is still pending and the session is idle; a wake that failed after typing is not retried, and the daemon's shutdown ends the loops), and the record arrives on the session's next turn at the latest; with no heartbeat an idle conductor is woken by that retry (a one-shot `notify-daemon --once` or `remote drain` does not retry). The conductor heartbeat and standing-order sends carry `--require-input-prompt` too. With `send_transport = "auto"` such a wake, heartbeat or standing order into a Claude session goes over its messaging socket when one resolves, as `session send` does (#3389): it joins Claude's own queue and never touches the input box or a menu; only when no socket is available is it typed, with the guard. `--json` carries `"tagged": true|false` when there is a message.
- `--no-identity` (also on `add`): skip the harness identity injection for this session only. By default every spawn tells the model it runs inside agent-deck, its session metadata and how to use the CLI (`[launch] inject_identity` in config-reference.md, `documentation/HARNESS_IDENTITY.md`). Persisted, so restarts honour it.
- `--instructions-file <path>` (also on `add`; repeatable, or comma-separated): standing instructions for this session (a role, team rules). Each file is read at every start, restart, resume and fork and appended as a "Session instructions" section to the identity block, so every harness gets it the way it gets that block; editing the file takes effect on the next start or restart. Absolute paths only (`~` and `$VAR` expanded); only regular UTF-8 text files, control characters other than newline and tab dropped, 32 KB per file; `--no-identity` and context level `none` suppress it. Change the list later with `session set <id> instructions-file`; `session show --json` and `session primer` report each file's state. `-capabilities --json` marks the flag `"repeatable": true`. Details: `documentation/HARNESS_IDENTITY.md`.

### accounts - List named account slots

```bash
agent-deck accounts [--harness claude|codex] [--json]
```

Lists profiles that configure a Claude `config_dir` (with `--harness codex`, the `[profiles.<name>.codex].config_dir` slots instead); these names are accepted by `add --account`, `launch --account`, `session set <id> account`, `session switch-account`, and the account rows in the TUI's New Session and Edit Session dialogs.

Each row reports the slot name, its config dir, and whether that directory exists yet — a configured account with no directory has never been logged in (`CLAUDE_CONFIG_DIR=<dir> claude`, then `/login`). The `--json` form carries the same three fields (`name`, `config_dir`, `exists`).

### list - List sessions

```bash
agent-deck list [--json] [--all] [--no-archived]
agent-deck list --cached --json [--no-archived]  # status feed, no tmux
agent-deck ls  # Alias
```

`--no-archived` leaves archived sessions out before any status work, so a poller that only needs live sessions (a dashboard polling `list --json --no-archived`) pays neither their status pass nor their encoding. Without it every session is listed, archived ones with `"archived": true`; the single-profile table shows the same live status in a `STATUS` column, `archived` for an archived session. Every row carries `archived_at`; it is the zero time `0001-01-01T00:00:00Z` when the session is not archived.

`list --all --json` prints one array with the rows of every profile, each row exactly as `-p <profile> list --json` prints it (live `status`, `substate`, `archived`, `last_activity_at`, `profile` and the rest), so one call lists a whole host. A profile that cannot be loaded is skipped. The `list --all` table stays storage-only and needs no tmux.

A live `list --json` captures every live pane with one tmux call per socket. When that call times out (a host too loaded to answer it), the listing does not fall back to one `capture-pane` per session: those rows carry `"status_source": "stale"`: status is the last one observed in this process (the default for a fresh process), `substate` is the last one seen or absent, and `--stats` reports how many panes were skipped as `captures_skipped` (absent when none).

`list --json --sync` is the remote poller's form (wire contract v1): one line of compact JSON, `{"sync":1,"epoch","cursor","full","more","next","scope","sessions","removed","counts":{"active","archived"}}`. `sessions` rows carry the fields a remote client decodes (`RemoteSessionInfo`) plus `order`. `--scope active|archived|all` (default `all`) picks the rows, `--cursor <epoch>.<seq>` from the previous reply asks only for what changed since (rows to upsert, ids in `removed`), and a missing or unusable cursor (another epoch, a lost journal) gets a full listing (`"full": true`). `--limit N` pages a reply: a delta page has `"more": true` and its own cursor, a full page a `next` token for `--page`. `--focus id,id` refreshes only those sessions plus running, waiting, starting, conductor and favourite ones and echoes the cursor. The server keeps its change journal in `list-sync.json` beside the profile's `state.db`. A build without `--sync` rejects it with `flag provided but not defined: -sync` (exit 2), and plain `list --json` output is unchanged.

`list --cached --json` is the read path for tools that watch many sessions (status feed v1, issue #3220). It reads the profile's `state.db` read-only and starts no tmux process and captures no pane, so its cost stays flat under CPU load (about 30 ms for 500 sessions). It prints one line of JSON, `{"format":"agent-deck/status-feed","version":1,"profile","generated_at","sessions":[...]}`, versioned on its own, separate from the `list --json` array. Each row has `id`, `title`, `tool`, `group`, `parent_session_id` (when set), `forked_from` (the id of the session it was forked from, when it is a fork), `archived`, `archived_at` (when archived), `status` (the status last stored by the TUI, the notify daemon or a lifecycle command), `status_changed_at` (when known), and `substate`: the last substate a status pass recorded (`""` = none), with `substate_detail`, `substate_changed_at`, `substate_observed_at` and `substate_age_ms` (`generated_at` minus `substate_observed_at`). The `substate_*` times are absent when no pass ever recorded one. `substate_observed_at` is when agent-deck last classified that session's pane (or recorded a verdict such as a terminated pane); a running TUI or notify daemon records a change on the pass that sees it and re-writes an unchanged substate at most every 30 s when the pane was classified again. A pass that reads status from hooks does not re-read the pane, so for hook-driven sessions (Claude, Codex) the substate can be older than the status: if `status_changed_at` is later than `substate_observed_at`, the substate predates the current status. A large `substate_age_ms` means nothing has classified that pane lately (no TUI or daemon running, or the session is not polled); a tool that needs a fresh answer can call `session show <id>` for it. `--no-archived` and `--include-superseded` work as for `list`; `--cached` needs `--json` and cannot be combined with `--all`, `--sync` or `--stats`. Fields are only added within a version; a removal or change of meaning bumps `version`. A missing `state.db` is an empty feed.

Both JSON forms always include `account`: the exact stored per-session slot, including an empty string when no slot is explicitly stored. Human tables show the slot in a quoted `ACCOUNT` column, escaping controls. This is stored metadata, not a resolved account or login identity.

`list --json`, `list --all --json` and `remote sessions <name> --json` also carry `transcript_path` and the harness native id (`claude_session_id` or `codex_session_id`) when the core knows them. The path belongs to the host that owns the session. A missing field means unknown: the listing never inspects panes or scans conversation bodies to find it, and an SSH session never resolves a transcript on the controller.

`list --json` and `list --all --json` add `"voice_target": true` on the one row that currently holds the local voice mic (read-only from `$CLAUDE_VOICE_STATE_DIR` or `~/.claude/voice`, `current.json` else `mirror.json`), matching by session id (and profile for local rows, or `ssh_host` case-insensitively for remote rows; never by title, and unmarked when more than one row matches). The field is absent on every other row, and a missing, stale, inactive, or corrupt state file omits the field without error.

### remove - Remove session

```bash
agent-deck remove <id|title> [--force]   # a session whose process is alive needs --force (exit 1 without), like session remove
agent-deck rm  # Alias
```

### status - Status summary

```bash
agent-deck status [-v|-q|--json]
```

- Default: `2 waiting • 5 running • 3 idle`, then `• N stopped` and `• N error` when not zero. Every status summary (this line, `--json`, `group list`, the TUI header, the web chips) counts the same five buckets over non-archived sessions; `starting` and `queued` count as idle. The web group panel uses the same buckets but its total also counts the archived rows it lists.
- `-v`: Detailed list by status
- `-q`: Just waiting count (for scripts)
- Archived sessions are not counted or listed: archiving stops the pane on purpose, so their stopped/error status is not news. `list --json` still includes them, each with `"archived": true`.

### discover - Sessions you could import

```bash
agent-deck discover [--json] [--days N] [--limit N]
```

Strictly read-only list for a first run: live tmux sessions no profile tracks (`tmux[]`: `name`, `cwd`, `command`, `created`, `agent_deck`) and the most recent Claude Code, Codex, Gemini, OpenCode, pi and Hermes conversations (`recent[]`: `harness`, `native_id`, `title`, `cwd`, `last_active` RFC3339, `resume_hint` such as `cd -- /path && claude --resume <id>`, `transcript`). Conversations come from the recall index's transcript locations, read up to 256 KiB each for title and cwd. Left out: sessions any profile already tracks, agent-deck's own pi sessions, subagent transcripts, FIFOs, and any file outside `$HOME`. Every JSON string is display-safe and titles have secrets redacted; `resume_hint` is empty when the harness has no resume-by-id command (Gemini, pi) or the id or a path is unsafe (option-shaped, relative, control or invisible characters), and the text view then prints `(no safe resume command)`. `--days` 1-90 (default 14), `--limit` 1-200 (default 25), newest first. Nothing is imported, started or written, and SQLite stores are opened without creating `-wal`/`-shm` files.

### migrate-paths - Copy legacy data into XDG layout

```bash
agent-deck migrate-paths [--dry-run] [--force]
```

Copies known legacy `~/.agent-deck` files into the split XDG layout (config under `~/.config/agent-deck`, durable data under `~/.local/share/agent-deck`, cache under `~/.cache/agent-deck`) without deleting the legacy directory. Use `--dry-run` to preview what would be copied.

### update - Check for and install a new release

```bash
agent-deck update                      # check GitHub, show changelog, Y/n, install
agent-deck update --check              # only check
agent-deck update --check --json       # {"current","latest","available","publishing","auto_install","auto_restart","timer":{...}}
agent-deck update --version 1.7.3      # install a specific release (may downgrade)
agent-deck update --unattended         # no prompts, no changelog, no stdin
agent-deck update --unattended --trigger timer|tui|manual
agent-deck update --check-now          # what a controller's nudge runs on this host
agent-deck update --install-timer [--dry-run] [--json]
agent-deck update --ensure-timer [--dry-run] [--json]   # install/heal only where no timer is active
agent-deck update --uninstall-timer [--dry-run]
agent-deck update --timer-status [--json]
```

- `--unattended` is what the daily timer, the TUI's `auto_install`, and every long-running process's `check_interval` poll (see `[updates]` in the config reference) run. It honours `[updates] auto_install` (off means "nothing installed", exit 0), never runs Homebrew (prints the `brew` command, exit 2), takes `<cache dir>/update.lock` so two runs never replace the binary at once (busy means exit 0), skips the remotes prompt, and exits 1 when the install or the macOS launchd hygiene failed. `--trigger` (default `$AGENTDECK_UPDATE_TRIGGER`, then `manual`) only tags the debug log lines.
- `--check-now` is the same unattended flow, run on a remote by a controller's nudge instead of by hand: a controller that just installed a release tells each configured remote to check right now, over the same SSH connection `remote list`/`remote update` use, backgrounded so the controller never waits on the remote's download and never sends it any bytes (see "Nudging remotes" in the config reference). A run started this way never nudges its own remotes in turn — the nudge does not fan out across hops.
- `--install-timer` writes `~/Library/LaunchAgents/com.agentdeck.autoupdate.plist` (macOS, daily at 07:MM with a random minute, program `/bin/sh`) or `~/.config/systemd/user/agent-deck-autoupdate.{service,timer}` (Linux, `OnCalendar=daily`, `RandomizedDelaySec=1h`) and loads it. An active timer whose files match is left alone (`✓ update timer already active`); a stale or inactive one is rewritten and re-enabled, and any unit file it replaces is first moved to `<file>.bak-agentdeck-<timestamp>`; `--dry-run` prints the exact files and commands and executes nothing. On a host with a hand-made `agentdeck-autoupdate.timer` it migrates: canonical timer installed and verified, legacy timer disabled, both legacy unit files moved to `<file>.bak-agentdeck-<timestamp>`, one line printed (`migrated legacy timer agentdeck-autoupdate.timer -> agent-deck-autoupdate.timer`). No systemd user session (`Failed to connect to bus`) is an error here.
- `--ensure-timer` is the automatic form (`update --unattended`, the TUI, the notify daemon and `remote update` run the same decision): it honours `[updates] manage_timer`, skips quietly (exit 0) on a host without a systemd user session or launchd GUI domain or for a dev build, and never rewrites an active timer: an owner's edit to the canonical units survives. It installs a missing timer, re-enables an inactive one without rewriting it (`loaded`), and rewrites the pair (with the backup above) only when the service is missing or pins a binary that no longer exists; on macOS it never replaces a loaded plist. It rewrites only the service (or plist, with a backup; action `repointed`) to add this run's custom `XDG_CONFIG_HOME` to a timer that has none, unless the `config.toml` the timer reads now turns updates off, and never from inside the timer's own run. With `[updates] check_enabled = false` it checks and installs nothing and does only one thing: it points a timer that reads another `config.toml`, one that does not turn updates off, at this one (`repointed`), without installing, enabling or migrating anything. A legacy unit in a directory this user cannot write (an admin's `/etc/systemd/user`) is never moved: an active one is stopped (action `stopped` when nothing else changed, never `migrated`), and the result's `note` says it was left in place. A lone `agentdeck-autoupdate.service` whose timer is gone is backed up the same way. `--json` on either prints `{"action": "none|installed|migrated|loaded|stopped|repointed|skipped", "reason", "migrated", "backups", "note", "status": {...}, "error"}`.
- `--timer-status` kinds: `launchd`, `systemd`, `systemd-legacy` (a hand-made `agentdeck-autoupdate.timer`; `legacy_unit` names it, and it is also set next to a canonical timer when both exist), `none`; `--json` prints `{installed, kind, path, active, detail, legacy_unit, legacy_path, last_run, next_run, note}` (`last_run`/`next_run` from `systemctl --user show`, RFC 3339 UTC; `note` says e.g. "no systemd user session"). A controller shows `unknown` for a remote whose binary predates it. The timer's output goes to `<log dir>/auto-update.log` on macOS and the journal on Linux.
- On macOS every install (interactive, `--version`, the TUI prompt and `--unattended`) re-registers the `com.agentdeck.*` launch agents whose program is the replaced binary (`launchctl bootout` then `bootstrap`, then a `state = running` check for KeepAlive/RunAtLoad agents). Without this they crash-loop with `EX_CONFIG` (exit 78) because macOS ties a launch agent's identity to the file at its program path. If an agent does not come back the command exits 1 and prints the two `launchctl` commands to run by hand; the binary is already updated at that point.
- Every install attempt (interactive `update`, `--version`, the startup prompt and `--unattended` from the timer, the TUI, the web or notify daemon, or a nudge) appends one line to `auto-update.log` in the agent-deck log dir: `<time> install <from> -> <to> ok|failed: <reason> source=<manual|manual-version|startup-prompt|timer|tui|web|nudge|...> pid=<pid> ppid=<ppid>`, plus `service=<launchd service>` under launchd. The file is created 0600.
- After a successful interactive install (`update`, or `--version` to a newer release) it prints the same block as `whats-new` for the old version up to the new one and marks the new version seen. `--unattended` (the update timer) fetches nothing extra: it prints one line saying What's new shows on the next start, and leaves the range unseen so the TUI shows its What's new dialog after the restart. A changelog that cannot be read is one note line and never fails the update.

### whats-new - What changed since the version you last saw

```bash
agent-deck whats-new                   # your fixed reports first, then each version's highlights
agent-deck whats-new --json            # {ok, from, to, fixed:[{number,title,url,fixed_in,feedback}], versions:[{version,date,highlights}], text, empty}
agent-deck whats-new --since 1.16.36   # changes after a given version
agent-deck whats-new --mark-seen       # remember the current version as seen
```

- A report counts as fixed in the oldest release newer than the version it was filed on, and not newer than the running one, whose `### Fixes` (or `### Fixed`) section cites `#N`. Each fixed report shows `Your report #N: fixed in vX` with the `feedback fixed` command to answer.
- The first run on a machine remembers the current version and prints `Nothing new since vX.`
- The changelog is the `CHANGELOG.md` on GitHub `main`; `AGENTDECK_CHANGELOG_URL` (an http(s) URL or a file path) overrides it.

### feedback - Report a problem, track it, say whether the fix works

```bash
agent-deck feedback                    # rate agent-deck (own thread in the Feedback discussions category, disclosure + y/N)
agent-deck feedback bug|idea [flags]   # file an issue; full text shown, y/N (see --help)
agent-deck feedback bug --from-agent --title T --what W [--expected E] [--steps S] [--tool X] [--json]
agent-deck feedback mine [--json]      # reports filed from this machine and their state
agent-deck feedback fixed N --fixed|--not-fixed [--comment C] [--dry-run] [--json] [--yes] [--from-agent] [--again]
agent-deck feedback agent-consent [--off]   # a person lets agent sessions post (shows what, where, as whom; y/N)
```

- `--from-agent` is the path for agent sessions: it never prompts and never opens a browser. It needs `[feedback] agent_reports = true`, which a person sets with `agent-deck feedback agent-consent` (else `consent_required`; `--yes` does not stand in). It runs inside an agent-deck session (`AGENTDECK_INSTANCE_ID` set) or with `--yes`, needs `--title` and `--what`, and posts the scrubbed issue (home paths as `~`, tokens, emails and host names replaced) with version, OS and terminal but no log lines, marked AI-authored (model from `AGENTDECK_AGENT_MODEL`, else `unsure`), with the `found-by-agent` label and a "Found by an agent session" footer. If the repo lacks a label it files once more without labels. It first searches open issues carrying that footer; one with exactly the same title (same kind, after dropping the `[bug]`/`[feature]` prefix, case and punctuation) gets a "Seen again on vX" comment with the scrubbed what-happened (capped at 4000 characters) instead of a new issue. Without a logged-in `gh` it fails with `gh_failed`. `--json` prints `{ok, number, url, deduped, method}`.
- Every issue filed through `gh` (agent or person) and every duplicate is recorded in `reports.json` in the agent-deck data dir (mode 0600), so `feedback mine` and `whats-new` know your reports.
- `feedback fixed` posts `Fixed for me in vX.` or `Still broken for me in vX.`, your scrubbed comment and `(<os>/<arch>, via agent-deck feedback fixed)` as a public comment on issue #N with `gh issue comment`. People see where it posts, which GitHub account carries it and the exact text, then answer y/N (default N). `--json` needs `--yes` (else `confirm_required`); `--dry-run --json` prints `{ok, dry_run, number, body, account, gh_ready}`; `--from-agent` never prompts, needs `agent_reports` and `AGENTDECK_INSTANCE_ID` or `--yes`, and answers only an unanswered report an agent filed from this machine (else `invalid_input`). People may answer any number. The answer is recorded so What's new asks once; a second answer on the same report needs `--again`. Inside an agent session (`AGENTDECK_INSTANCE_ID` set), terminal or not, any real post from `feedback bug|idea|fixed` counts as an agent's: without `agent_reports` it is refused with `consent_required`, with it it takes the `--from-agent` path; `feedback agent-consent` refuses there too. People post from the TUI, the Mac app or a shell outside sessions.

## Shell Completion

### completion - Print a shell completion script

```bash
agent-deck completion bash    # -> stdout
agent-deck completion zsh     # -> stdout
agent-deck completion fish    # -> stdout
```

Completes top-level commands and, for the ones with their own subcommand dispatch (`session`, `mcp`, `skill`, `group`, `remote`, `worktree`, `profile`, `conductor`, `agent(s)`, `watcher`, `openclaw`, `costs`, `stats`, `hooks`, the `*-hooks` family, `deepseek`), the next word too.

For commands that name a specific resource, the argument after that completes to live values, fetched via the hidden `agent-deck __complete <kind>` helper (not a command you'd run directly):

| Kind | Used by |
|------|---------|
| session titles | `remove`/`rename`, most `session <verb>` subcommands (including both positions of `set-parent`), `mcp`/`plugin`/`skill attached\|attach\|detach`, `worktree info\|finish`, `group move`, `conductor move`, `remote attach\|rename` (2nd arg) |
| remote names | `remote remove\|pause\|resume\|sessions\|attach\|rename\|update` |
| profile names | `profile delete\|default`, `session switch-account` (2nd arg), and right after a leading `-p`/`--profile` |
| group paths | `group show\|update\|delete\|move (2nd arg)\|change\|reorder` |
| adopted agent names | `agent show` |

This is what lets `agent-deck remote update <Tab>` offer your configured remotes and `agent-deck session set-parent <Tab> <Tab>` offer session titles at both positions, three and four words in — dynamic completion isn't limited to the first word after a subcommand. A leading `-p`/`--profile` is detected and forwarded, so completions match the profile being typed rather than the default one. Any other argument (paths, free-form text) falls back to the shell's default completion.

```bash
# bash
echo 'source <(agent-deck completion bash)' >> ~/.bashrc

# zsh — either source it directly, or save it as a file named `_agent_deck`
# in a directory on $fpath for autoload
echo 'source <(agent-deck completion zsh)' >> ~/.zshrc

# fish
agent-deck completion fish > ~/.config/fish/completions/agent-deck.fish
```

Open a new shell (or re-source the config file) for it to take effect.

## Web Command

### web - Start browser UI

```bash
agent-deck web [options]
```

| Flag | Description |
|------|-------------|
| `--listen` | Listen address (default: `127.0.0.1:8420`) |
| `--read-only` | Disable terminal input, stream output only |
| `--token` | Require bearer token for API and WS access |
| `--token-file` | Read the bearer token from a `chmod 600` file instead of argv |
| `--allowed-host` | Extra exact HTTP `Host` value to accept (repeatable; optional `:port`) |
| `--insecure-bind` | Allow a non-loopback `--listen` with no `--token`/`--token-file` (unsafe) |
| `--no-auth` | Run a loopback server with no owner token (unsafe; warns on every start). Without it, a loopback bind with no `--token`/`--token-file` generates a token, keeps it in `web-default-token` in the agent-deck data dir (0600, reused on restart) and prints the `/?token=` link |
| `--push` | Enable browser push notifications (turn them on in the web UI's Tweaks panel → Notifications) |
| `--push-vapid-subject` | VAPID subject for push (default: `mailto:agentdeck@localhost`) |
| `--push-test-every` | Send a test push at this interval (e.g. `10s`; `0` disables) |
| `--no-tui` | Headless: run only the HTTP server, no TUI |
| `--stream-remotes` | Comma-separated remotes whose `session.status` frames `GET /events/state` also carries, with `host` (followed over ssh) |
| `--phone-view` | Use the phone layout on phone-sized screens for this run; `--phone-view=false` turns it off (overrides `[web] phone_view`) |

```bash
agent-deck web
agent-deck web --read-only
agent-deck web --token my-secret
agent-deck -p work web --listen 127.0.0.1:9000
```

When token auth is enabled, open the web UI with:

```bash
http://127.0.0.1:8420/?token=my-secret
```

That visit sets an HttpOnly, SameSite=Strict cookie that authenticates the API,
event streams and terminal WebSocket for 30 days (renewed on each app launch),
so reloads and a home-screen install keep working. Use a hex token (`openssl
rand -hex 32`): a token with `"`, `,`, `;`, a backslash or non-ASCII gets no
cookie.

## Session Commands

### session start

```bash
agent-deck session start <id|title> [--exact-id] [--no-queue] [-m "message"] [--attach] [--json] [-q]
```

`--exact-id` requires the full session ID and skips title and prefix matching.
`--no-queue` fails when live sessions fill the group's `max_concurrent`, instead of queueing.
Autostart uses this flag. A start already reserved by the reconciler may still
complete after `autostart disable` returns.

`-m` sends initial message after agent is ready.
With `-m`, a message that is not confirmed is a warning and exit 0, because the session runs; the same holds for `launch -m`. `--json` then carries `warning` and `message_delivery`: `unverified` (Enter was pressed, but the message is not confirmed; look at the session before you send it again) or `typed_not_submitted` (no Enter was pressed). Without `message_delivery` nothing spoke against the delivery.

`--attach` drops you into the session's pane after it starts (requires an interactive terminal; refused under `--json`). On a clean detach you return to the shell; without a TTY it exits non-zero, leaving the session started.
Flags can be placed before or after the session identifier.

### session stop

```bash
agent-deck session stop <id|title>
```

### session archive / unarchive

```bash
agent-deck session archive <id|title> [--json]
agent-deck session archive <id|title> --expected-parent <parent-id> --expected-content-version <v> [--json]
agent-deck session unarchive <id|title>
```

Archive stops the session and hides it from active lists; the row, transcript and data stay, and `session unarchive` restores it. The guarded form is for a parent cleaning up its own Claude or Codex worker: pass the parent's id and the `content_version` it read from `session output --json`. It archives only when the worker's parent (or report target) matches and the exact transcript version is unchanged, and the worker is either:

- `waiting` with a completed, flushed terminal turn (`"outcome": "completed"`), or
- definitely gone: its tmux session is proven absent on its own socket, every process its ownership receipt records is proven dead, it is not pinned, not queued, not `starting` within 5 minutes of its creation or last attach, and it was not created, attached or sent to in the last minute. Nothing is killed. The archive is written under the per-instance spawn lock with a compare-and-set on the row, so a start or restart since the worker was judged, or a send, attach, pin or re-parent before the write, makes it refuse. A start or restart that was waiting on that lock refuses once the archive is written, so the archived worker is not spawned. `"outcome"` is `gone`, or `gone_unfinished` when the worker died mid-turn (no completed terminal report).

A worker whose tmux probe or ownership check is inconclusive counts as not gone, and a transcript or Codex submission marker that cannot be checked refuses rather than reporting `gone_unfinished`. A refusal exits 1 and changes nothing (an unknown id exits 2).

### session restart

```bash
agent-deck session restart <id|title> [--env KEY=VALUE ...]
```

Reloads MCPs without losing conversation (Claude/Gemini).

`--env` injects an environment variable into the replacement process for this
restart only. It can be repeated, and a command-line value overrides configured
environment sources with the same name. The value is not saved to the session:

```bash
agent-deck session restart my-project --env API_URL=https://api.example.com
agent-deck session restart my-project --env FOO=one --env BAR="two words"
```

Supplying `--env` forces the requested restart past the recent-session guard.

`--if-idle` restarts only a session that is still idle at an empty prompt. It
takes the session's send lock, recaptures the pane, and otherwise reports
`skipped` with a `not idle: <why>` reason (exit 0). The lock is held through
the restart, so a send that arrives meanwhile goes to the new process instead
of being lost. A conductor restarted this way gets no recovery turn. The idle
build refresh (`[sessions] auto_refresh_idle_builds`) restarts with this flag.
Use `--all --env KEY=VALUE` to inject the variable into every active session.
Claude's existing protection that removes `TELEGRAM_*` variables from sessions
that do not own a Telegram channel remains in effect.

### session fork (Claude, OpenCode, Pi, Codex, Oh My Pi)

```bash
agent-deck session fork <id|title> [-t "title"] [-g "group"] [-w <branch> [-b] [--with-state|--with-state-and-gitignored]] [--sandbox [--sandbox-image <img>]] [--json]
```

Creates a new session with the same conversation context for supported tools. The fork records the session it was forked from: `forked_from` (that session's id) appears in the fork's `--json` output, in `session show --json` (always present, `""` when the session is not a fork) and in `list --json` (only on forks). Look the title up by id: the origin may have been renamed or removed since. Sessions forked before this field existed have no `forked_from`. `-w` forks into a new worktree for the branch (`-b` creates the branch); `--with-state` carries the parent's uncommitted changes (`--with-state-and-gitignored` also copies gitignored files such as `.env`). `-g` resolves like `add -g` (see [Group Commands](#group-commands)); without `-g` the fork goes into the parent's group.

In the TUI, quick fork (`f`) is comprehensive by default: it creates a new git worktree + branch, carries the parent's uncommitted state, matches Docker isolation, and inherits the Claude launch options. Defaults are configured in the `[fork]` section — see [config-reference.md](config-reference.md#fork-section). The Web/API fork is a plain tool-native fork and does not apply the `[fork]` defaults.

**Requirements:**
- Claude sessions must have a valid Claude session ID
- Pi sessions use Agent Deck's per-instance Pi session directory and Pi's native `pi --fork`

### session attach

```bash
agent-deck session attach [--shell tmux|window] <id|title>
```

Interactive PTY mode. Press `Ctrl+Q` to detach. `--shell tmux` opens a split pane, and `--shell window` opens a new tmux window, in the session's worktree (or project directory) before attaching. A session queued behind a group's `--max-concurrent` cap has no pane yet: attach exits 1 with `Error: session '<title>' is queued until group '<group>' has a free slot` (other stopped sessions: `is not running`).

### session focus

```bash
agent-deck session focus <id|title> [--attach [--viewer-of <id|title> | --all-clients]] [--json]
agent-deck session focus --remote <name> <id> [--attach] [--json]
```

Asks the running TUI (same profile) to select the session on its next refresh. `--attach` opens it, and moves ONE terminal: the one viewing `--viewer-of`, else the one viewing the calling session (`AGENTDECK_INSTANCE_ID` or the current tmux session), else the most recently active one on the target's tmux server; only terminals of your own user. When none moves, the TUI opens the session on its next refresh (with no scope, a TUI paused in an attach on another tmux server is detached so it comes back). `--all-clients` keeps the old behaviour: every terminal on the target's tmux server switches. `--json` with `--attach` adds `viewer` (`switched` or `no_viewer`), `via` and `client`. Unknown names exit 2.

### session show

```bash
agent-deck session show [id|title] [--json] [-q]
```

Auto-detects current session if no ID provided.

**JSON output includes:**
- Session details (id, title, status, path, group, tool)
- `color` matches `list --json`. It is a hex string such as `"#2f86d6"` or an ANSI palette index such as `"203"`. Both commands omit it when unset.
- `account`: the exact stored slot, always present including an empty string. Human output shows a quoted, control-escaped `Account:` field; neither form resolves login identity.
- Claude/Gemini session ID
- `opencode_session_id`: the native OpenCode conversation id, present for OpenCode sessions only (an empty string until one is known or set with `session set <id> opencode-session-id <ses_...>`)
- Attached MCPs (local, global, project)
- tmux session name
- `hook_status` / `hook_status_fresh`: the last status the agent's hooks reported and whether it is still fresh (`""` and `false` when no hook fired). Besides `running` and `waiting` it can be `dead` (the session ended; the closed pane reads error) or `exited` (the user quit with `/exit` or `logout`; the closed pane reads stopped). A Claude `/clear` or `/resume` reads `waiting` only while the pane is alive. See docs/claude-status-hooks.md for the hook file's `exit_disposition` field.
- `archived` (always present, as in `list --json`) and `archived_at` (only when archived). `list --json` differs here: it always carries `archived_at`, set to the zero time `0001-01-01T00:00:00Z` for a session that is not archived, so read `archived` rather than the presence of `archived_at`. Archiving records `stopped`, including for a session whose pane was already gone, and like `session stop` it releases a 401 auth hold, so restarting the session after `session unarchive` does not need `--force`.
- `substate` / `substate_detail` (omitted when none). Substate `background-work` (Claude) means the foreground turn ended but a Workflow, background agents, shells or a Monitor are still in flight: status is `running`, `substate_detail` reads e.g. `workflow comms-followon-round3 3/5 · 18m32s`, and a `background_work` object carries the structure:

| Field | Meaning |
|-------|---------|
| `kind` | `workflow`, `agent`, `bash` or `monitor` |
| `task` | workflow name, agent / command description, or a count such as `2 shells, 1 monitor` |
| `step`, `steps` | workflow progress n/m (omitted for other kinds) |
| `elapsed` | workflow elapsed time as Claude renders it (`18m32s`) |
| `source` | `pane`, `transcript` or `pane+transcript`: which evidence proved the work in flight |

`list --json`, `status --json -v` and `session children --json` carry the same `background_work` object (omitted when nothing is in flight). When the work reports back the session settles to `waiting` (then `idle` once acknowledged) within one poll (#2473). An open menu (permission prompt, question) or an error banner outranks the work: such a session reads `waiting` / `interactive-menu` or `error` / `auth-401`, never `running`. A question in Claude's reply text ("Would you like me to ...?") is not a menu and does not stop the work from reading `running`.

`exit_code` (integer, omitted when unknown) appears with substate `process-exited` when a custom command session (`add -cmd` / `launch -cmd`) has exited: status `idle` for exit 0, `error` for a non-zero exit. `list --json` and `status -v --json` carry the same field; interactive shell sessions never report it, and a stopped session drops it. `session start` of a command that finishes at once still exits 0 (the result is the `process-exited` row, not a start failure). The command runs as `bash -c` as the pane's first process, so it does not load interactive shell rc files, and its pane stays dead after it exits; `session restart` runs it again. Older cores omit the field.

### session current

```bash
agent-deck session current [--json] [-q]
```

Auto-detect current session and profile from tmux environment.

```bash
# Human-readable
agent-deck session current
# Session: test, Profile: work, ID: c5bfd4b4, Status: running

# For scripts
agent-deck session current -q
# test

# JSON
agent-deck session current --json
# {"session":"test","title":"test","profile":"work","id":"c5bfd4b4","tool":"claude",
#  "group":"projects","account":"","parent_session_id":"","path":"/...","status":"running",
#  "tmux_session":"agentdeck_test_...","identity_file":"/.../runtime/identity/c5bfd4b4/identity.md"}
```

The JSON form is the machine-readable identity a session fetches from inside: `tool`, `account` and `parent_session_id` are always present (empty when unset); `group`, `tmux_session`, `is_conductor`, `forked_from`, `worktree_branch` and `identity_file` appear when set. The injected identity block (`[launch] inject_identity`) points the model here for the live record.

**Profile auto-detection priority:**
1. `AGENTDECK_PROFILE` env var
2. Parse from `CLAUDE_CONFIG_DIR` (`~/.claude-team` -> `work`)
3. Config default or `default`

### session recent

```bash
agent-deck session recent [--json] [--limit N]
```

CLI parity for the TUI's alternate-session toggle (`` ` ``) and MRU walk
(`Alt+←`/`Alt+→`, #2058): lists sessions most-recently-used first, backed by
the same persisted `last_accessed` column. Sessions that have never been
attached are omitted — there's nothing to rank them by. `--limit 0` removes
the cap (default 20).

```bash
agent-deck session recent
# 2026-08-23 07:21:34  FP-Agent-Desk                  a1b2c3d4
# 2026-08-23 07:20:19  Gog-Secure                      e5f6a7b8

agent-deck session recent --json --limit 5
```

### session primer

```bash
agent-deck session primer [id|title] [--json]
```

Inspects the resolved context-level for a session (global < group < session precedence) and prints exactly the primer/identity text its harness receives, or would receive on its next start/restart. Auto-detects the current session when `id` is omitted, like `session current`.

```bash
agent-deck session primer my-project
# Session:       my-project (8c211446-1700000000)
# Context level: primer
# Source:        group:conductor/workers
# Identity file: /.../runtime/identity/8c211446-.../identity.md
#
# # agent-deck session (primer)
# ...

agent-deck session primer my-project --json
# {"context_level":"primer","source":"group:conductor/workers","active":true,
#  "identity_file":"/.../identity.md","text":"..."}
```

When the session has instruction files (`--instructions-file`), the text includes their section and the output lists each file with its state: `ok` (in the block), `unreadable` (missing, not a regular file, not UTF-8 text) or `not_delivered` (over the per-file cap or the inline budget, so a pointer line stands in for it, or context level `none`), with a `reason`; `--json` has them as `instructions_files: [{"path","state","reason"}]` (also in `session show --json`).

`--json` adds `skip_reason` when the level is `none`; SSH/sandboxed sessions inject like local ones (`delivery` identifies inline or private stdin transfer and `identity_file` is empty). Against an older remote (`agent-deck remote <r> session primer`) that predates this command, the controller prints a one-line "remote does not support 'session primer'" message instead of forwarding raw stderr.

### session set

```bash
agent-deck session set <id|title> <field> <value>
```

**Fields:** title, path, command, tool, wrapper, channels, plugins, extra-args, model, color, favorite, claude-session-id, gemini-session-id, tool-session-id, account, idle-timeout, context-level, instructions-file, prompt-suggestions, wait-timeout, order, intended-switch (run `session set --help` for each). `account` and `model` also take `--intended "<reason>"` [`--intended-for 48h`] to mark a switch as on purpose.

Setting `account` auto-migrates the Claude conversation into the target account's config dir (same migration as `session switch-account`, but without the automatic stop/restart).

`context-level` sets the per-session harness context-level override (issue #2260): `none`, `primer`, or `full` (case-insensitive), persisted and applied on the session's next start/restart. An empty value clears the override so the session inherits the nearest ancestor group's or the global `[launch].context_level`. Precedence is global < group < session (see `config-reference.md`'s `[launch]` section); inspect the resolved value with `session primer`.

```bash
agent-deck session set my-project context-level primer
agent-deck session set my-project context-level ""       # clear: inherit group/global
```

`instructions-file` replaces the session's list of instruction files (#3206) with a comma-separated list of absolute paths (`~` and `$VAR` expanded; an unset variable is refused); an empty value clears it. Applied on the next start/restart, like `--instructions-file` on `add`/`launch`.

```bash
agent-deck session set Review instructions-file "$HOME/team/roles/review.md,$HOME/team/rules.md"
agent-deck session set Review instructions-file ""       # clear
```

`prompt-suggestions` sets the per-session override for Claude Code prompt suggestions: `children-off`, `on` or `off` (also `true`/`false`), applied on the next start/restart. `children-off` turns them off when the session has a parent and leaves a root session alone; an empty value clears the override so the session follows `[profiles.<profile>.claude].prompt_suggestions`, then `[launch].prompt_suggestions` (default `children-off`; see `config-reference.md`).

```bash
agent-deck session set my-worker prompt-suggestions on   # keep suggestions in a parented session
agent-deck session set my-worker prompt-suggestions ""   # clear: follow profile, then [launch]
```

`wait-timeout` sets the session's wait timer (Claude sessions): after a numbered question whose `(Recommended)` option is under the cursor has waited this long with nobody attached, agent-deck takes that option. It never answers permission, trust, login or security prompts, or a question about a destructive action. A Go duration of at least `1m`; `off` (or `0`) disables it for this session; an empty value falls back to `[sessions] wait_timeout` (default off). Applies live. See `config-reference.md` ("Wait timer").

```bash
agent-deck session set my-project wait-timeout 5m   # take the recommended option after 5 minutes
agent-deck session set my-project wait-timeout off  # never, even with [sessions] wait_timeout set
agent-deck session set my-project wait-timeout ""   # follow [sessions] wait_timeout
```

### session send-keys

```bash
agent-deck session send-keys <id|title> --text "TEXT" | --enter | --named-key KEY [--primary] [--json]
```

Low-level keystroke forwarding (exactly one of `--text`, `--enter`, `--named-key`; `--stream` is the TUI insert-mode transport). On a Claude session, `--enter`, `--named-key` Enter, Tab or Right, and a `--text` that is only a CR, a TAB or the cursor-right sequence are checked against the composer first. Key names match the way tmux reads them: in any case (`enter`, `TAB`, `right`), with `^X`, `C-X` and `c-x` as the same control key (`C-m`/`^M` is Enter, `C-i`/`^I` is Tab), plus `KPEnter` and the hex codes `0xd`/`0x9`; a key with another modifier (`S-Enter`, `M-Right`) is not checked. When the composer shows a prompt suggestion (or Claude's dim `Try "..."` placeholder, which uses the same renderer), Escape is pressed once (not while a turn is running, where Escape would interrupt it) and, because Claude does not clear a suggestion on Escape, the key is withheld with exit 1, `code: DELIVERY_FAILED`, `delivery: "composer_blocked"`, `reason: "prompt_suggestion"`. Type the text first (`--text`, then `--enter`) to submit. `--stream` and the TUI insert mode are a human at the keyboard and are not guarded. `--enter` is raw by design: it can submit unsent composer text, whatever is in the composer, including an operator's unsent draft.

`remote <name> session send-keys …` forwards the one-shot forms to the remote (this is how the Mac app's Stop button and Esc interrupt a session there: `--named-key Escape`). `--stream` and unknown options are refused before the remote is contacted, exit 2; a remote whose core lacks an option answers with its own error.

### session send

```bash
agent-deck session send <id|title> "message" [--wait|--stream|--no-wait] [-q] [--json]
agent-deck session send <id|title> --message-file <file|-> [--wait|--stream|--no-wait] [-q] [--json]
```

Use `--message-file` for long or multiline messages, or `--message-file -` for stdin. Do not combine it with an inline message.

Send envelope: a Claude-to-Claude or Claude-to-Codex send (`AGENTDECK_INSTANCE_ID` set) starts with `[agent-deck from:<your session id>]`. The receiver's reply is classified as a `send`; when you are not its parent, the reply also reaches your inbox as an urgent `reply` record and wakes an idle Claude sender, including when the receiver has no parent. This does not wait on the receiver's parent's backlog; the parent retains its own copy, and retries do not duplicate the reply. When the parent itself asked, its existing copy is the reply. For Codex, Agent Deck adds the tag only when the sending process runs under the registered Claude tmux pane. Queued sends retain that check from enqueue time. Automatic routing requires a local rollout and a Codex notify hook that echoes the delivered text, thread and accepted turn ID. A tagged send can wait up to two seconds for the turn ID even with `--no-wait`. A quoted envelope stays in the body below the actual sender. The existing Claude `launch` kickoff and long-turn attribution behavior remain unchanged.

Pi-to-Pi and Pi-to-Claude sends include the same envelope as source attribution. A receiver that does not know the sender runs `agent-deck session show <sender-id> --json` and reads `tool`; when it is `pi`, results come back explicitly with `agent-deck session send <sender-id> "answer"`, never as an assumed automatic inbox reply. This does not opt Pi into Claude-compatible transport or transcript handling, and does not change Pi launch kickoff behavior.

`--no-tag` or `[send] tag_sends = false` disables attribution. Human shells, unsupported sender/target pairs, drafts, bare slash commands, Pi `!`/`!!` commands, heartbeats, self-sends and already-enveloped messages to Claude or Pi stay unchanged. Every JSON receipt reports `tagged`; the prefix counts toward all delivery and length guards. A receiver whose turns are not reported must answer explicitly with `session send`.

`--json` on its own (no `--wait`, `--stream`, `--no-wait`, `--draft` or `--defer-if-busy`) returns at once with the queued record (`send_id`, `state`, `verdict`) plus the sync keys `success`, `delivery:"queued"`, `submitted:false`, `confirmation:"unknown"`; `session send-status <send_id> --json` follows it to `delivered`/`unknown`. Claude accepts the message while busy; Codex, Pi, shell and unknown harnesses are typed when idle.

`--require-input-prompt` (guarded send) refuses instead of typing into a harness menu. The pane is checked immediately before every keystroke batch (paste, each fallback chunk, every Enter) under the per-target send lock, and the send always takes the tmux transport, with two exceptions under `send_transport = "auto"`: an inbox wake that agent-deck itself sends (`AGENTDECK_SEND_MACHINE=1`, see below) and an unattended timer send run with `AGENTDECK_SEND_UNATTENDED=1` (the conductor heartbeat, standing orders, or a timer of your own) take Claude's messaging socket when one resolves, and only their typed fallback is guarded. Before typing, an open menu exits 1 with `delivery: "menu_open"` and a missing input prompt with `delivery: "composer_blocked"` (error text `no keys typed`); a wake (`AGENTDECK_SEND_MACHINE=1`) refused this way exits with exit status 3, the only status the notify daemon retries. A busy Claude whose framed composer is empty counts as a ready prompt (Claude Code queues the message); a busy composer holding a draft still refuses; after typing, only a real menu withholds Enter and reports `typed_not_submitted`. A menu needs picker evidence (a navigate / Enter to select / Enter to confirm instruction, or menu words beside two or more choices); text in the input box or a delivered message quoting "Allow once" is not one. `--draft`, `--no-wait` and the queue keep the guard; a remote that does not list the flag in its `session send --help` is refused before anything is sent.

`--require-draft-composer` (with `--draft` only; exit 2 without `--draft`) refuses targets that do not have a verified multiline agent composer (`claude`, `codex`, `gemini`, `antigravity`, `opencode`, `devin`, `cursor`, `omp`, `pi`) before waiting or touching the pane (exit 2, `delivery: "composer_blocked"`, `untyped: true`), proves immediately before pasting that the pinned pane's live foreground process group is that agent rather than a shell or opaque proxy, and pastes strictly through tmux's framed paste transport with no fallback to unframed `send-keys -l`. Cross-host `x` output forwarding in the TUI always sends `--draft --require-input-prompt --require-draft-composer --message-sha256`, so older remotes without the option reject it during flag parsing and type nothing.

`session queue list <session> --json` lists those durable queued sends (`id`, `text_preview`, `enqueued_at`, `state`; also the `queue` array of `session show --json`, capped at the newest 100 with `queue_count` and `queue_truncated`; `--queue-full` lifts the cap). `session queue release <id> --json` asks the target's worker to send a still queued entry now, and `session queue cancel <id> --json` removes it before any typing. Both report an `outcome`: `delivered`, `unconfirmed`, `refused` (nothing typed), `cancelled`, `already_sent` (with the child's `delivery_evidence`), `not_found` or `unknown`; see docs/macapp-core.md "Queue control". `remote <name> session queue …` forwards to the remote; an older remote answers `session queue is unsupported on this remote`.

`--idempotency-key KEY` (queued sends only: `--queue`, or `--json` on its own) makes a send safe to retry when its reply was lost or the caller died before saving the `send_id`: a repeat with the same key, target and text returns the first record with `idempotent_replay: true` and queues and types nothing, for 7 days after that send ends (`send-status` retention); the replay is answered before the budget check and is not counted as a new send. The same key with another target, text, `--require-input-prompt` or `--ignore-budget` is refused (exit 1); a key is 1-128 characters of `A-Z a-z 0-9 . _ : -` and cannot be combined with `--image` (exit 2). A send that failed at once (target not running) replays as failed, and a cancelled one as cancelled (exit 1): retry either under a new key. `remote <name> session send … --idempotency-key` is refused before anything is sent when the remote's `session send --help` does not list the flag.

`--message-sha256 HEX` (64 lowercase hex characters) refuses the send with exit 2, before anything is looked up or queued, unless the message (after trailing newlines are trimmed) has that sha256. A message read from stdin has no end marker, so over a link that drops mid-upload the remote would read a cut message as a whole one; the remote Chat mode always sends it.

```bash
git diff | agent-deck session send my-project --message-file -
agent-deck session send my-project --message-file task.md --wait
```

Default behavior:
- Waits for agent readiness before sending.
- Verifies processing starts after send.
- Presses `Enter` at most once per message.
- `delivery: "unverified"` with exit code 1 means that agent-deck pressed Enter but could not confirm that the agent took the message. Look at the session before you send the message again, or it may arrive twice. With exit code 0, `unverified` means the message was sent and agent-deck saw no sign either way.
- If you have switched off Hermes' status row, long messages to it are refused; switch it on or send shorter ones. A queued message that is refused this way ends as `failed`, with the reason.
- Never sends interrupt keys (Ctrl-C) into a target, whatever it observes.

**Read `confirmation`, not the human text.** `--json` carries a stable 3-way `confirmation` field (`confirmed` / `unknown` / `failed`) — that is the contract to branch on. `delivery` is a separate, finer-grained diagnostic string (14 possible values, listed below) for logging and debugging, not for scripted decisions: several `delivery` values map to `confirmation: "unknown"` (exit 0, or exit 1 when agent-deck pressed Enter but could not confirm that the agent took the message; neither is a proven failure), and only a handful map to `confirmation: "failed"`.

Delivery verdict (`--json` also carries `delivery` and a machine-checkable `submitted` boolean):
- `submitted` (exit 0, `submitted: true`, `confirmation: "confirmed"`): positive evidence the target accepted the message and began its turn. On a Codex target this includes Codex's own pane acknowledgement: the message left the composer and now sits in the transcript as a `›` cell with Codex output below it, or Codex's live status row (`• Working (6s • esc to interrupt)` and its variants) is running while the body is on screen outside the composer and outside the queued follow-up inputs. A lane that was already working counts the same, because the composer no longer holds the message. A body still in Codex's composer after every check is `unverified` (exit 1), and one parked in the queued follow-up inputs stays `delivered`.
- `queued` (exit 0, `submitted: false`, `confirmation: "unknown"`): Claude targets only. The target was mid-turn per its hook-driven status before the send, the body newly arrived in its pane, and Claude's composer showed its own "Press up to edit queued messages" placeholder (the composer element itself, not those words anywhere in the pane). Claude takes it up when the current turn ends. Do not resend. `submitted` on a Claude target is confirmed by the message's own record appearing in the transcript, or by the hook status flipping from idle to running once the body has landed.
- `queued_socket` (exit 0, `submitted: false`, `acknowledged: false`): written to the target's Claude Code messaging socket (opt-in `send_transport = "auto"`) after identity verification; Claude's inbox sends no ack, so this means only "the bytes were written", not that the turn started.
- `delivered` (exit 0, `submitted: false`, `confirmation: "unknown"`) — the message body reached the target and Enter was sent, but the tool exposes no submission signal (a shell, an unknown tool) or its signal didn't arrive in the window; this is the honest "delivered-unconfirmed" outcome, not a failure.
- `unverified` (exit 0, `confirmation: "unknown"`): the payload was small enough to rule out the overflow failure mode, but neither a Claude-shaped submission signal nor a content-arrival check reached a verdict — genuinely unknown, not "probably failed". With exit 1 and `code: DELIVERY_FAILED` it means: Enter was pressed, but the message is not confirmed. The error says what was seen (the input box still showed it, nothing showed that the agent took it, a question or a menu is open, the session is gone, or Claude holds it in its queued messages). Look at the session before you send it again; it may have the message already. No other failure is reported once the Enter went out.
- `line_too_long`, `menu_open`, `pane_gone`, `typed_not_submitted`, `no_evidence`, `send_failed`, `composer_blocked`, `socket_write_failed` (exit 1, `confirmation: "failed"`, `code: DELIVERY_FAILED`): not delivered: no Enter went out for the message (a composer holding a draft, an open menu, a gone pane) — see the error text for whether a retry is safe. (There is no `typed` verdict — that pre-#1793 catch-all was replaced by `delivered`/`unverified` above so the exit code follows the evidence instead of its absence.)
- `not_ready` (exit 1, `submitted: false`, `confirmation: "failed"`, `code: INVALID_OPERATION`): the target did not become ready for input within the readiness budget, so nothing was typed. A queued send retries until its deadline. Without a deadline, repeated refusals fail about ten minutes after the first `not_ready`. A direct send may be repeated.
- What a failed send left in the target's input box (`composer_residue`). agent-deck never removes or submits anything in another session's input box: no Backspace, no clearing, no automatic cleanup of its own leftovers; it only reports them. `none`: nothing was typed (only on a refusal before any keystroke: `composer_blocked`, or the `--require-input-prompt` guard refusing before typing). `left` (`typed_not_submitted`): the send typed and the input box now shows text, or could not be read (then unverified); the error says "this send's text is still typed, unsubmitted, in the target's input box; a person must submit or clear it", and `composer_residue_verified` says whether what is there was verified as only this send's text (unverified adds "it may be mixed with other text"; image placeholders such as `[Image #N]`, which Claude makes from file paths in a pasted body, are never verified). `absent`: the send typed (or may have) but the input box now reads empty, so something other than this send emptied it and the message may have been submitted; do not blindly resend (`typed_not_submitted`, or `send_failed` when the transport itself failed). Tools without a full-body input reader (Codex, Gemini, OpenCode, pi, shells) get no `composer_residue` after typing: unknown, never `none`. When a send leaves text (`left`), agent-deck records a hash of it per target (no text on disk, private files, kept up to 7 days). A later send refused with `composer_blocked` then says what the input box holds in `composer_holds`: `agent_deck_residue` (the box matches, by hash, the unsent message a failed agent-deck send left and verified as only its own; a person may have typed or recalled the same text since, so check before clearing; with `residue_sender` and `residue_age_seconds`), `agent_deck_residue_unverified` (the box matches what a failed send saw there, but that was never verified as agent-deck's: it may be partly or wholly a person's draft), `unknown_text` (agent-deck left a message there but the box has changed since), `other_text` (no leftover on record: a person's draft?) or `unreadable`. The record only makes the refusal informative; it never causes a key press, and it expires when a later send sees the input box empty.

With `--wait` or `--stream` on a Claude target, the reply is bound to the transcript record of this exact message: a message queued behind a live turn waits for its own turn to start, the read begins after that record, and it stops at the next human prompt (an interrupted turn is reported as incomplete or as a stream error, not as the next turn's answer). Slash commands and non-Claude tools keep the timestamp-based best-effort reply.

Claude conversation identity (additive; Claude-compatible targets only, other tools' receipts are unchanged): `--json` receipts carry `claude_session_id`, the native Claude conversation the message went to (the same value `session show --json` and `session output --json` report), omitted while it is not known yet (a fresh session before Claude writes its transcript). The queued `--json` receipt and `session send-status --json` carry it too; once the send has `landed` it names the conversation whose transcript holds `landed_row_id`. A `--json --wait` reply bound to its transcript record also carries `claude_turn_uuid`, the uuid of that user record, and `claude_session_id` from the same record; it is the Claude counterpart of Codex's `accepted_turn.codex_session_id` + `codex_turn_generation`.

### session ref

```bash
agent-deck session ref <source> <target> [--print] [--json] [-q]
```

Hands `<target>` a reference to `<source>`; nothing moves and `<source>`'s output is never pasted. The reference names the source's title, id, project path and status, the command that reads it, and its transcript path when it is known locally:

```
[ref] session "auth fix" (a1b2c3d4-1700000000) · /work/auth · status idle
read it with: agent-deck -p work session output a1b2c3d4-1700000000 -q
transcript: ~/.claude/projects/-work-auth/<id>.jsonl
```

By default the same content is typed into the target's composer (its first, managed window) as one line, with a trailing space, and Enter is never pressed: you or the agent's operator submit it. A vim-mode composer is put into insert mode first. `--print` types nothing and prints the text; the target need not be running. The TUI's pick/drop and the macOS app's drag use the same path.

Refused, with nothing typed: the same session twice (`same_session`), sessions in different profiles (`cross_profile`), remote SSH sessions on either side (`source_remote`, `target_remote`), a target that is not running (`target_not_running`, insert only), has no tmux pane or a pane that cannot be read (`target_no_pane`), or shows a menu or permission prompt (`target_menu_open`, insert only: typed digits, y/n/a or a vim-mode Escape would answer it, so answer it first; the check runs before every keystroke batch, the same rule `session send` uses), or has a vim-mode composer and is working (`target_busy_vim`, insert only: the pane or the status reads running, and the Escape that enters insert mode would interrupt the turn; drop again when it is waiting). Menu detection covers Claude and Codex menus (permission dialogs, AskUserQuestion pickers, Codex approvals) plus, for any tool, a numbered `❯ N.` selection line or an "Enter to confirm" / "Esc to cancel" footer. A prompt drawn another way (for example a Gemini or OpenCode approval with a different marker) is not recognised, so check such a target before dropping. The pane is read right before each batch; a dialog that opens in the few milliseconds between that read and the keys is not caught. A failed insert is `insert_failed`. `--json`: `{"ok":true,"source":{"id","title","path","status","tool","transcript","profile"},"target":{"id","title"},"text":"...","line":"...","inserted":true}`; on refusal `{"ok":false,"error_code":"same_session","code":"INVALID_OPERATION","error":"..."}` with exit 1 (exit 2 when a session is not found).

### session image-upload

```bash
agent-deck session image-upload <id|title> --name <uuid>.<png|jpg|gif|webp|pdf> [--json] < file
```

Stages an attachment from stdin on the host that owns the session (works through `remote <host> session image-upload` too) and prints its absolute path (`--json`: `{"path": "...", "bytes": n}`). Pass that path to `session send <id> --image <path>` on the same host. At most 20 MiB; names with separators or traversal, empty input and existing targets are refused (exit 1). Files live in an owner-only `macapp-uploads/<session id>/` folder beside the profile's state database, removed with the session and pruned after 7 days.

### session approve

```bash
agent-deck session approve <id|title> [once|always|session|N] [--timeout 5s] [-q] [--json]
```

Resolves one currently visible Codex numbered approval menu. It validates that
the same menu is still visible immediately before sending one digit keypress,
then verifies that the original prompt clears. It never sends Enter or retries
the decision automatically. Do not use `session send <id> "1"` for a Codex
approval: that path sends composer text followed by Enter.

### session command

```bash
agent-deck session command [--json] [--dry-run] [--timeout 120s] [--wait-idle 0s] [--background] [--result-file PATH] [<id|title|current>] "/<command> [args]"
```

Runs a Claude Code client command (`/model`, `/compact`, `/clear`, `/exit`, any other slash command or skill) on a Claude session and verifies the outcome from the screen. It proves the composer is empty and the agent idle before typing anything, closes the autocomplete picker deterministically, aborts if the picker would pick a different entry, submits, then waits for the evidence. Use it instead of `session send` or `tmux send-keys` for every slash command.

- `<session>` omitted (one positional argument starting with `/`) or the literal `current`: the session owning the current tmux pane.
- `--wait-idle D`: poll up to D for the target to be idle with an empty composer before acting (a busy target, or a session targeting itself).
- `--background`: detach a child that runs the same command with `--wait-idle` (300s when 0) and writes the result JSON to `--result-file` (default a temp file); returns at once with `{"ok":true,"queued":true,"result_file":"..."}`. Required when a Claude session targets itself, since it is busy until its turn ends.
- `--dry-run`: read only; prints the plan and the preflight state, types nothing.

`--json` result, exit 0 only when `ok`:

```json
{"ok":true,"session":"api","session_id":"8c211446","command":"/model claude-haiku-5-5","kind":"model",
 "before":"Fable 5.1","after":"Haiku 5.5","evidence":["Set model to Haiku 5.5 ..."],
 "steps":["preflight: composer empty, idle","typed","picker closed","submitted","verified"]}
```

`code` and `error` are present only on failure. An unknown session exits 2: with `--json` it prints the same result object with `"code":"not_found"`, without it a plain error line.

`kind` is `model`, `compact`, `clear`, `exit` or `generic`. Verification: model = the `Set model to X` echo; compact = the `Compacted` notice; clear = transcript redrawn with only the `/clear` echo; exit = Claude exits, the pane is gone and the session status is `stopped` (the `session stop` path, never other sessions); generic = the command echoed in the transcript and gone from the composer, or, when a long first response scrolled the echo off, the composer cleared and the transcript changed after Enter. The model id is matched to Claude's echo by family, version and the `[1m]`/`(1M context)` variant on token boundaries: `opus` (any Opus), `opus[1m]`, `claude-opus-5-5` (exactly 5.5); `s` or `opus-4` do not match Sonnet or Opus 4.6.

Failure `code` values: `invalid_command`, `refused_command` (`/login` and `/logout` are never run: they act on the Claude config dir every session using it shares), `not_found` (exit 2), `not_running`, `unsupported_tool` (only Claude targets for now), `composer_draft` (unsent text in the composer, nothing typed), `agent_busy`, `dialog_open` (a selection or trust dialog where Enter could exit Claude, before typing; or, after submitting, a dialog with the command echo not visible above it, which may be a skill's own prompt, so it is left untouched), `no_prompt`, `unknown_command` (the picker would select a different entry; the text was removed, nothing submitted), `type_mismatch` (the composer did not show exactly the typed text; the line was cleared with Ctrl+U, nothing submitted), `verify_timeout` (submitted, outcome not seen in time), `command_error` (Claude printed an error such as Unknown command), `interactive_command` (the command opened a dialog, e.g. bare `/model`; it was cancelled), `enter_not_accepted` (Enter did not submit; the typed text was removed), `pane_gone`, `send_failed`, `unsupported_vim_mode` (vim composer), `stop_failed` (`/exit` ran but the stop could not be recorded), `unknown_model` (no `/model` picker entry matches; the picker was cancelled and the error lists its entries), `default_saved` / `default_changed` (Claude saved the requested model as the default for new sessions; the error names the settings.json `model` change, and nothing is restored for you). `/model <id>` switches the current session only: the primitive never types the id after `/model` (typed that way Claude also saves it as the default). It opens the `/model` picker, moves to its first row, walks down to the first entry that matches the id (family, version and `[1m]`/1M variant; an alias such as `haiku`, `sonnet`, `opus` picks the first entry of that family as the picker lists them, `default` the Default entry, a full id such as `claude-haiku-4-5-20251001` its exact version), and presses `s` (this session only) once that entry is highlighted on two frames in a row. It then checks the `model` key of the session's settings.json (the `CLAUDE_CONFIG_DIR` in the session's tmux environment, else the one agent-deck resolves), read right before the submit: only a change to the requested model counts as `default_changed`; a change to another value was made elsewhere and is noted as evidence. A verified switch to an id or alias is stored as the session's model (like `session set <id> model`), so a restart, a crash restart or a fork starts on it (a fork always inherits it: a model filled in from `[claude].default_model` does not count as the fork's own). The typed id or alias is what is stored, because Claude's picker shows display names, not ids; Claude resolves an alias again on restart, so `opus` may then start a newer Opus than the entry picked now. Pin a full id to avoid that. `/model default` clears the stored model (restart uses the configured default); a display label such as `Haiku 5.5` switches but is not stored. A `/model` typed by hand in the pane is not seen by agent-deck and is not stored; use `session command` or `session set <id> model`. Never retry `composer_draft`, `unknown_command` or `dialog_open` automatically.

### session commands

```bash
agent-deck session commands [--json] [<id|title|current>]
```

Lists the slash commands and skills a Claude session can run: Claude Code's built-in list plus the session's `CLAUDE_CONFIG_DIR` and project `.claude` commands, skills and enabled plugins. Nothing is typed into the pane, so it is safe on a busy session. `--json`: `{"session":"api","commands":[{"name":"/model","source":"builtin","description":"..."},{"name":"/catchup","source":"user"},{"name":"/voice-mode:on","source":"plugin:voice-mode"}]}`.

### session output

```bash
agent-deck session output [id|title] [--json] [-q] [--pane] [--copy] [--max-tokens N] [--if-version V]
```

Get the last response from a session. Default text output strips ANSI and is
bounded to approximately 25,000 tokens (configurable with `--max-tokens`), with
an explicit omission marker and a durable full-output path when truncated.
`--json`, `-q`/`--quiet`, and `--copy` preserve the full source for compatibility;
`--pane --json` is the raw ANSI-preserving transport used by remote previews.

Change detection for pollers (additive): `--json` carries `content_version`, an
opaque version of the transcript file the response was parsed from (omitted for
pane or fallback responses). `--json --if-version V` answers
`{"success":true,"unchanged":true,"content_version":V,...}` without `content`
while that file is unchanged; it costs one stat, parses nothing and is not
logged as a read. Any change returns the full response with a new version.

Run from inside another session, a plain text read of a Claude child (no
`-q`/`--quiet`, `--json`, `--copy` or `--pane`, not clipped by
`--max-tokens`, not a pane fallback), the way an agent reads a child from its
Bash tool, is remembered per reader and child as the transcript record it
printed and when. An inbox notice for that exact turn (same `turn_uuid`)
withdraws itself (no wake, no Stop block, no injected record) only when the
read came at or after the notice's time, i.e. after the turn ended. A
mid-turn peek, a read that showed an earlier record, and a notice built
while a tool call was newer than the turn's text (the final reply not yet
written) withdraw nothing. Scripts and poll loops (`session output -q child
| grep -q DONE`, `--json` dashboards, `launch-subagent.sh --wait`) never
withdraw anything. Questions, errors and overflow digests are always
delivered. `inbox drain` reports what it withdrew on stderr (`withdrawn N
record(s) ...`, or one JSON object `{"withdrawn": N, "withdrawn_records":
[{"child_session_id", "child_title", "turn_uuid"}]}` with `--json`; stdout is
unchanged). The comms ledger consumers do not consult reads; there a read
result is delivered as before.

### session context

```bash
agent-deck session context [id|title] [--tab overview|breakdown|verify] [--item <id>] [--all] [--capabilities] [--json] [--strict]
```

Show what is loaded into the agent's context for a session — the instruction-file
hierarchy, skills, agents, deferred tool names and MCP servers — ranked by what
each costs, with the lever (file to edit, directory to delete, command to run)
for everything the user controls.

Every figure states its provenance on two independent axes: whether the *text*
is verbatim as the harness injected it, reconstructed from the same sources the
harness reads, or absent; and whether the *number* was measured by the provider,
estimated, obtained by subtraction, or unknown. An unknown renders as `—` and is
never summed as zero, and a total containing one is prefixed `≥`.

- `--tab overview` (default) — the occupancy gauge and one row per category.
- `--tab breakdown` — every item ranked, actionable first, with its id and lever.
- `--tab verify` — the arithmetic: anchor, attributed, residual, coverage,
  invariant violations, and what the adapter declared it could achieve.
- `--item <id>` — one item's provenance, lever and verbatim text. Accepts any
  unique id prefix.
- `--capabilities` — what this harness can report, without inspecting anything.
- `--json` — the full report on a stable schema (`schema_version`), whatever the
  tab. Unknown token counts encode as `null`, never `0`.
- `--strict` — exit 3 when the report fails its own reconciliation. Without it
  the command exits 0 for any report it managed to produce, including an honest
  "token accounting unsupported for <tool>" inventory.
- `--verify` — the only mode that writes anything: types the harness's own accounting
  command (`/context` on Claude, `/status` on Codex) into the **live** session and reads
  the panel back, so it always asks for confirmation first (`--yes` skips the prompt, for
  CI/non-interactive callers — never combine `--verify` with a non-interactive shell
  without `--yes`, or it will hang waiting for a confirmation no one can answer). It waits
  for the agent to go idle first (`--verify-ready-timeout`, default 2m) and moves an unsent
  draft out of the composer, but the accounting command still joins that session's
  conversation for good. `--tolerance-pct` (default 10) and `--tolerance-tokens` (default
  500) set how much disagreement with the harness's own figure still counts as agreement.
  The TUI's `C` context hotkey never triggers `--verify`.
- `--timeout <dur>` (default 20s) aborts the whole inspection; `--verify-timeout <dur>`
  (default 30s) is the narrower wait for the harness's own panel to render during `--verify`.
- `--glossary` — define every term these screens use (adapter, basis, anchor, residual,
  CAPT/RECON/ABSENT) and exit; `--verbose` includes the per-category notes on how each
  figure was obtained.

Claude Code sessions are fully supported (measured first-turn anchor, verbatim
skill/agent/tool listings, reconstructed CLAUDE.md chain). Harnesses with no
readable accounting still get a populated inventory with `—` for every figure.

```bash
agent-deck session context my-project --tab breakdown
agent-deck session context my-project --json | jq '.report.reconciliation'
agent-deck session context my-project --verify --yes   # CI-safe: skips the confirmation prompt
```

Exit codes: `0` done (with `--verify`, every graded group agreed within tolerance) · `1` could not run (bad arguments, no live pane, unreadable panel — nothing was compared) · `2` no session matched · `3` `--strict` reconciliation/invariant failure · `4` `--verify` disagreement beyond tolerance · `5` `--verify` had nothing gradable (never read this as a pass).

### session children

```bash
agent-deck session children [id|title] [--json] [-q] [--all | --follow] [--until-done] [--interval <dur>] [--heartbeat <dur>]
```

Archived children are hidden by default. Use `--all` to include them in a one-time listing. Each `--json` child has an `archived` boolean. The `--follow` stream excludes archived children and emits `removed` when a child is archived.

List a session's sub-sessions, plus the sessions that report to it (launched from inside a sub-session), with live status and last completion history. A row's `reports_to` (in `--json`) names the session that launched it and receives its records; a nested worker shows under both its tree parent and its launcher. Completion fields (`done_status`, `done_summary`, `done_at`) describe the last asserted completion; live `status` (running/waiting/idle/error/queued) determines the current turn — a session can show completion history and still be `running` again. Defaults to the current session. Read-only: never clears the inbox, so poll it as often as you like.

`--follow` streams JSONL events instead of a single snapshot: `snapshot` (initial per-child state), `added`, `status` (from/to transition), `done` (completion sentinel), `removed`, `error`, plus a periodic `heartbeat` (default 60s, `--heartbeat 0` disables). `--until-done` exits 0 once every child either needs input or is terminal (waiting, idle with completion history, error, or stopped). `--interval` tunes the poll cadence backing `--follow` (default 2s).

```bash
agent-deck session children --json
agent-deck session children --follow --until-done
```

### session metrics

```bash
agent-deck session metrics <id|title> [--json] [--since 24h]
agent-deck session metrics --all [--json] [--since 24h]
agent-deck remote exec <name> session metrics <id> --json
```

Per-session numbers for evals, derived on demand from the profile's local session event journal (see `[health] session_events` in the configuration reference). Nothing is probed: the command reads the journal once, the dead-letter stores once, and the task-worker completion records once.

| Field | Meaning |
|-------|---------|
| `turns.count` / `turns.measured` | Turns observed (a status leaving `running`); `measured` is how many also had an observed start, so `p50_ms`/`p95_ms` (running → waiting/idle) come only from those. |
| `waiting_ms` | Time the session sat at `waiting` (for input) in the window, including an open interval up to now. |
| `sends.*` | Sends with outcome `confirmed`, `delivered-unconfirmed` or `failed`; `unconfirmed_rate` excludes unknown outcomes; `ack_p50_ms`/`ack_p95_ms` are send-to-confirmed-accept times for confirmed sends only. |
| `restarts` | `session restart` runs (single and `--all`). |
| `dead_letters` | Records in the dead-letter and `_unowned` stores for this session. |
| `worker` | Task-worker completion (status, created → finished duration) when a completion record exists. |
| `last_status_change` | Last observed status, when, and its age. |
| `journal` | `ok`, `no events`, or `disabled` (kill switch off; any numbers are history). |

Unknown values are `null`, never `0`. `--all` returns a JSON array for every session with events in the window. Over `remote exec`, an older remote without the command answers with one line saying so (exit 2).

**How to read these numbers.** Turn duration is measured at the daemon's poll cadence (1–3 s), so treat it as coarse: compare medians across many turns, not single values. A rising `unconfirmed_rate` means sends are landing without a visible accept signal (a busy composer, a tool without hooks), a rising `waiting_ms` means the session is blocked on a human, restarts and dead letters are the "something broke" counters. An eval compares two builds on the same window: `agent-deck health --json` gives the profile roll-up (turns/day, median turn, unconfirmed send rate, restarts/day, sessions with dead letters).

### session annotate

```bash
agent-deck session annotate <id|title> [--hint k=v] [--set-hint k=v] [--unset k] [--tag t] [--remove-tag t]
    [--ticket id] [--why text] [--decision text] [--outcome worked|failed|...] [--note-stdin] [--json]
agent-deck session annotate --self [...]          # the calling session (AGENTDECK_INSTANCE_ID)
agent-deck remote exec <name> session annotate <id> --outcome worked
```

Records durable intent about a session for recall (`docs/recall.md`): hints are single-valued per key (setting a key again replaces it), tags are a set. With no edit flags it prints the current hints, tags and harness links. `--note-stdin` stores stdin as the `note` hint (8 KiB cap). Exit 2 when the session is unknown. `--json` returns `hints`, `tags`, `links` and the applied `changes`.

```bash
agent-deck session annotate auth-fix --decision "root cause was clock skew" --outcome worked --tag clock-skew
agent-deck session annotate auth-fix --set-hint ticket=SB-413 --remove-tag flaky --unset why
agent-deck session annotate --self --note-stdin < summary.md
```

### recall

```bash
agent-deck recall backfill [--since 90d] [--budget 5m] [--force] [--json]
agent-deck recall sweep [--full] [--force] [--json]
agent-deck recall status [--json]
agent-deck recall sessions [--harness claude|codex|pi|gemini|opencode|hermes] [--profile P] [--project PATH] [--since 30d] [--hint k=v] [--tag t] [--session ID] [--subagents] [--limit 20] [--json]
agent-deck recall search "<q>" [same filters] [--role user|assistant] [--phrase] [--phrase-scan-limit 2000] [--limit 20] [--no-sweep] [--remote <host>]... [--all-remotes] [--json]
agent-deck recall show <session> [--tier card|excerpt|raw] [--turns 40] [--json]
agent-deck recall context <session> [--tier card|brief|excerpt] [--budget 4000] [--into current|<session>] [--no-wait] [--json]
agent-deck recall open <session> [--title T] [--dry-run] [--json]
agent-deck recall enrich [--cost-class cheap] [--kind lost_time,session_kind,outcome] [--limit N] [--budget 30s] [--retry-failed] [--force] [--json]
agent-deck recall gc [--keep-days 30] [--json]
agent-deck recall rebuild [--force] [--json]
agent-deck recall export --cards [--since 30d] [--json]
agent-deck recall import --host <alias> [file|-] [--json]
agent-deck recall pull <host> [--full] [--json]
agent-deck recall mcp
agent-deck remote <host> recall search|sessions|show|context|export|status|timeline|follow ...
```

The transcript index over every harness on the machine (`docs/recall.md`); every command needs `[recall] enabled = true` and exits 2 otherwise, except the rows reads (`recall timeline`/`follow` without `--v1`): a local run serves them with recall off, while a relayed read or another non-interactive ssh exec still needs it (the latter unless `AGENTDECK_LOCAL_READ=1`; `docs/recall-timeline.md`, "Rows"). `<session>` is the `#number` from a listing, a harness conversation id or unique prefix, or an agent-deck session id. The TUI `G` key is the same search over the same index (typing = `search`, the preview = `show`, Enter = `open`). `backfill`/`sweep`/`rebuild` exit 3 while a session of the active profile is `running` or the load is above `max_loadavg` (`--force` overrides) and while another sweep holds the lock. `search` ranks sessions (title/hint/tag hits first, then body hit count, then recency), AND-s terms, keeps identifiers like `SB-412` whole, joins `--hint`/`--tag` against `state.db` live, applies the structural filters before the 5,000-message body ceiling (newest matches first), runs a 150 ms / 32 MB sweep first and reports what it deferred; `--phrase` verifies the literal phrase and reports how many candidates it checked. `open` starts the bound session (any harness, under the profile whose `state.db` holds the link) or re-registers a Claude transcript with `add --resume-session`; an unowned Codex/pi/Gemini/OpenCode/Hermes conversation exits 2 with the `recall show` command to read it. Sweeps read links, hints and tags from every profile's `state.db` and write cost events to the profile that holds the link. Every `sweep` drains `recall/queue.jsonl` (the lines Claude hooks, `session stop`, `worker_done` and the daemon's turn-end edge append) and parses those files first; `status` reports `queued`, `by_harness` and the harness roots. `--json` returns `result` (search: `hits`, `candidates`, `ceiling_hit`, `scanned`, `verified`) plus an `index` note (`swept`, `deferred`, `deferred_bytes`).

Phase 4 (`docs/recall.md` "Phase 4"): `show` and `context` print the derived artifacts (`lost_time`, `session_kind`, `outcome`, written by the rules classifiers in `rules.json` over the indexed rows) and mark one whose session changed since it was produced as `[stale ...]` (in the text of every `show` tier and of `context --tier brief|excerpt`; under `--json` every tier carries `stale`); every sweep drains the classifier queue within its budget and `enrich` drains the rest, first queueing every session whose artifacts are stale or missing, so `enrich` after a stale marker always rewrites it (exit 3 under the load gate; `--cost-class llm` is never drained automatically and exits 1). `context` renders a session as plain text for any harness (`card` about 60 tokens, `brief` adds the derived lines and touched files, `excerpt` adds the newest turns under `--budget`); `--into current` delivers it to the calling session (`AGENTDECK_INSTANCE_ID`) through `session send`, `--into <session>` to another one (an `--ssh` target is refused unless `[recall] remote_cards = true`, exit 2); a card pulled from another machine stops at `brief` (exit 2). `search --remote <host>` / `--all-remotes` run the same search on each remote's own index over SSH (one round trip each, nothing copied), print its hits under the remote's name labelled `remote <host>`, and put them in `remotes[]` under `--json`; a remote whose agent-deck predates recall, has `[recall] enabled = false`, or runs v1.16.13 without the phase-4 verb asked for (`pull`, remote `context`, remote `export`) is reported in one line naming its version and the fix, the command exits 1, and under `--json` that remote's entry (or, for the forwarded `remote <host> recall ...` form, the whole output) is `{error, remote, remote_version}`. `export`, `import` and `pull` need `[recall] remote_cards = true` on both ends (exit 2 otherwise): `export` writes NDJSON cards (never bodies, offsets or paths) stamped with the machine's `host_uid`; `import` requires an explicit `--host` alias and refuses a stream without a `host_uid`, a `host_uid` that disagrees with the one recorded for that alias, a machine already imported under another alias, and this machine's own cards; `pull` runs `export` on the remote from the last cursor and imports. Pulled rows are cards only (`digest_only`, labelled in every listing). `mcp` serves `recall_search`, `recall_show` and `recall_context` over stdio; `mcp list` offers it as the built-in `recall` entry while `[recall] enabled = true`, so `mcp attach <session> recall` works like any MCP.

```bash
agent-deck recall search "clock skew" --since 30d --profile work
agent-deck recall search SB-412 --hint ticket=SB-412 --phrase --json
agent-deck recall search "retry budget" --all-remotes --json
agent-deck recall show 91fd7978 --tier card
agent-deck recall context 91fd7978 --tier brief --into current
agent-deck recall open 91fd7978 --dry-run
agent-deck recall enrich --json
agent-deck mcp attach my-session recall && agent-deck session restart my-session
```

### session set-parent / unset-parent

```bash
agent-deck session set-parent <session> <parent>
agent-deck session unset-parent <session>
```

Both drop `reports_to`. `unset-parent` also detaches a top-level worker that only reports to the sub-session that launched it, and says which link it cleared; it refuses a session with neither link.

### session switch-account

```bash
agent-deck session switch-account <session> <account>
```

Moves a session — conversation included — to another configured Claude account: stops the session, migrates the Claude conversation file into the target account's config dir (copy-only, with a destination backup and size verification), sets the account, and restarts with `--resume`.

Claude Code may key one working directory under several project directories (the path as typed, its macOS `/private` form, its realpath). Every copy of the conversation under those keys in both accounts is considered; the newest by last event wins (tie: longest), it is installed under every key in the target, each copy it replaces is backed up next to it, and a newer target copy is never overwritten (`--archive-destination` forces the source copy). The receipt names the chosen copy; `--json` carries every candidate with its newest event, size and line count under `transcript`, plus `installed` and `backed_up` paths.

```bash
agent-deck session switch-account "My Project" work
```

Accounts are the profiles named in `config.toml` (`[profiles.<name>.claude].config_dir`).

### switch - Show any session in the Mac app

```bash
agent-deck switch "api server"          # id, id prefix, title, part of a title, group words
agent-deck switch "voice 0956" --json   # {status, query, session, via, candidates, elapsed_ms}
agent-deck switch docs --no-attach --wait 5s
agent-deck switch "api server" --viewer           # in the terminal where the user reads the calling session
agent-deck switch "api server" --viewer-of docs   # in the terminal where the user reads "docs"
```

Resolves exact id, unique id prefix, exact title (any case), then a fuzzy title and group match; numbers must match exactly and archived sessions are left out. On the Mac it opens `agentdeck://focus?session=<id>`; elsewhere it publishes `macapp.switch` and waits `--wait` (default 2s) for `macapp.switch.ack`. With no app it attaches in the terminal, or with `--json`/`--no-attach` reports `queued`. Exit 2 = no match, exit 3 = ambiguous (up to five `candidates`). Not `session switch`, which changes a session's harness or account.

`--viewer` / `--viewer-of <id|title>` skip the app: the most recently active terminal (of your own user only) viewing the calling session, or the named one, shows the match, and no other terminal moves. Same tmux server: that client switches (a TUI in it follows). Other server: the agent-deck TUI's client detaches and the TUI attaches the match through its focus request; a plain terminal is replaced by `agent-deck session attach <id>`. Nobody viewing: nothing moves, exit 4, `{status:"no_viewer"}`. The JSON adds `viewer_of` `{id, title}` and `client` (the moved tty); `via` is `terminal`, `tui` or `none`. `--viewer` outside a session or an unknown `--viewer-of` exits 2. Without the flags the Mac app path is unchanged. Details: `docs/switch.md`.

### todo - The owner's to-do list

```bash
agent-deck todo add "call the bank" [--source voice|cli|phone|mac|tui] [--session <id>] [--json]
agent-deck todo list [--all] [--json]   # {todos:[item], open, done}
agent-deck todo done bank --json        # by id or words: {status:"done", todo, open}
agent-deck todo undo 3 ; agent-deck todo remove 3
```

One list per host (`<data dir>/todos.json`), shared by every profile; it lives on the host the clients read, and two hosts have two unsynced lists. An item is `{id, text, created_at, done_at|null, source, session_id?}`; ids are short numbers that are never reused. `done` with words ticks off the one open item whose text has every word (the same word, or a 4+ letter prefix at most 2 letters short; Devanagari words keep their vowel signs); look-alikes never match, an exact whole-text match wins, a repeat answers `already_done`, a query of only filler words names nothing, and a number (`12`, `#12`) is only ever an id. Two or more matches change nothing: exit 3 with `{status:"ambiguous", candidates}`. Exit 2 = no match (`not_found`), 1 = error. `--source` on `done`/`undo`/`remove` is the event's `by`. Every change publishes `todo.changed` `{action, id, open, by}` (no text) on every profile's events bus. Web: `GET/POST /api/todos`, `POST /api/todos/{id}/done|undo|remove`. TUI: `alt+o`. Details: `docs/todos.md`.

### open - Show a page in the macOS app Browser panel

```bash
agent-deck open report.html                       # from inside a session
agent-deck open ./site/ --session "My Project"    # a directory opens its index.html
agent-deck open https://example.com/dashboard
agent-deck open report.html --browser-profile work --wait 10s  # Browser panel profile; ack wait (default 3s, max 2m)
agent-deck open notes.md --json                   # {status, where, session, title, path, url, page_id, page_title, name, kind, phone, elapsed_ms}
agent-deck open --last --session "My Project" --json   # re-open the newest page (exit 2: none)
agent-deck open --list --session "My Project" --json   # pages of the session, newest first
agent-deck open --show <page-id> --session "My Project" [--json]  # one self-contained HTML document
```

Use this to show the user an HTML report. `--session` defaults to the calling session (`$AGENTDECK_INSTANCE_ID`, then the agent-deck session owning the calling tmux session) and is required outside one; ids match exactly and duplicate titles are refused. Paths are made absolute and must be regular files; URLs must be absolute `http`/`https` without credentials. The request is a `macapp.open` frame on the host's own event bus, so it works the same on remote hosts. Exit 0 prints `Opened in AgentDeck (session <title>)` when the app acknowledged within `--wait` (default 3 s), else `Queued for AgentDeck: it opens when the app is connected`; a refused target, a disabled bus or an app rejection exits non-zero. A file under the session's project path or a `[web] file_link_roots` entry, and every URL, also joins the session's page list for the phone app (Pages panel; `where` is `phone` or `both` in `--json`); a file elsewhere stays Mac-only (`"where":"mac","phone":"outside_roots"`). Markdown is rendered for the phone. Details: `docs/macapp-open.md`, how to use it: [open-page.md](open-page.md).

### ask - Ask the owner for a secret, a choice or a short text

```bash
agent-deck ask secret conductor/GH_TOKEN --reason "GitHub key with workflow permission" [--replace]
agent-deck ask choice "Which database?" --option staging --option prod
agent-deck ask text "Which branch?"
```

The owner answers in the Mac app dialog, the TUI modal, or with `agent-deck ask answer <id>` in his own terminal. A secret goes straight to `/usr/local/bin/deck-secret`; the command prints only `stored scope/NAME (replaced=no, by app)` and never the value. Choice and text print the answer only. `--session`, `--wait 10m` (max 30m), `--fallback-after 20s`, `--no-fallback`, `--json`. Exit 0 stored/answered, 2 refused, 3 cancelled, 4 timed out, 5 nothing can show it or no vault. Dialog side: `ask deliver <id>` (header line + value on stdin), `ask cancel <id> --nonce N` (the nonce that dialog announced; `--unshown` instead for a request no dialog showed), `ask show <id> --json`, `ask list --json`. See `docs/ask.md`.

### browser - Drive the session's Browser panel in the macOS app

```bash
agent-deck browser open https://example.com/dashboard --new-tab
agent-deck browser tabs
agent-deck browser read --outline              # text, or an outline with element refs
agent-deck browser click --ref e12             # or --selector S, or --text T
agent-deck browser type --selector 'input[name=q]' --text 'query' --submit
agent-deck browser shot --full                 # prints the image path; --out FILE to choose it
agent-deck browser close --tab t2
```

Needs two opt-ins, neither a security boundary: `agent-deck config set browser.enabled true` (or `profiles.<name>.browser.enabled` for one profile; while off every op exits 2 with JSON code `BROWSER_DISABLED` and nothing is written) and `[macapp] plugins = true` (while off, exit 1). On a host the app reaches as a remote, `open` and `browser open` refuse loopback, private and link-local addresses; large results (page text, shots) go to a 0600 side file, not the events log. The op comes first. Common flags: `--session <id|title>` (default `$AGENTDECK_INSTANCE_ID`, then the agent-deck session owning the calling tmux session), `--json` (print the app's response), `--timeout` (default 30 s; 120 s for `click` and `type`). Each request is a `macapp.browser.request` frame on the host's own event bus, answered by the owner's app with `macapp.browser.response`, so it works the same on remote boxes; the URL scheme is never used. `open` targets follow the `open` rules. Exit codes: 0 ok (an unanswered `open` prints `Queued for AgentDeck: it opens when the app is connected`), 1 error (refused args, `[macapp] plugins` off, unknown session, `not_your_tab`, `bad_args`, `unknown_session`, `refused_url`), 3 `not_connected` (no answer in time), 4 `owner_driving`. Shots go to `<data dir>/runtime/browser-shots/<session id>/<req_id>.jpg` unless `--out` is given. Details: `docs/macapp-browser.md`.

### file bundle - Export a page folder (read-only)

```bash
agent-deck file bundle /abs/report/index.html --session <id> > report.tar
```

Streams an uncompressed tar of the folder (a file argument exports its parent folder, so relative assets keep their paths). Capped at 20 MiB including tar overhead; when a file's folder is bigger, the page, the files it references and then the smallest other files that fit are exported, and an export that cannot fit names the biggest files; symlinks and special files are refused; nothing is written on the host and no partial archive is emitted on failure.

## Fleet Recovery Commands

Recovery from a *fleet-wide* session death: every managed pane on the host gone
at once (a killed tmux server, a host reboot, an auth cascade that made the
agents exit). For a single session use `session restart`; for sessions whose
pane is still alive but whose control pipe broke use `session revive`.

### fleet status

```bash
agent-deck fleet status [--group <path>] [--include-idle] [--json]
```

Reports which sessions the registry believes are alive but whose tmux session is
gone. **Read-only** — no restarts, no writes. Prints a `MASS DEATH detected` line
when the down set is large enough (both in absolute count and as a share of
should-be-alive sessions) to be a fleet-wide event rather than one crash.

A session is only counted as down after two independent tmux probes agree it is
gone (`--confirm-probes`), because a single `has-session` miss right after a tmux
server restart is not proof of death.

Sessions you stopped or queued, and archived sessions, are never counted. Status
`idle` is excluded by default (it is also the status of a session that was added
but never started) — `--include-idle` opts in.

### fleet recover

```bash
agent-deck fleet recover                       # plan only (dry run)
agent-deck fleet recover --yes                 # actually recover
agent-deck fleet recover --yes --spacing 8s --limit 10
agent-deck fleet recover --yes --group agent-deck --json
```

Restarts the down sessions **one at a time**, waiting `--spacing` (default 5s,
jittered) between boots and verifying each boot before starting the next.
Sequential spacing is the point: a burst of simultaneous agent boots is what
forks a shared rotating OAuth refresh token and 401s the whole fleet.

**Dry run by default.** Without `--yes` the command prints the plan (order,
waits, estimated runtime) and exits without restarting anything.

Each boot is verified before the next begins: the pane must be back AND the
session must reach a state only a booted agent produces. A restart that returns
successfully but never proves it booted is reported as `unverified`, never as
`recovered`.

The sweep halts early when the trouble looks systemic:

| Brake | Flag | Default | Why |
|-------|------|---------|-----|
| Consecutive failed restarts | `--max-failures` | 3 | Three failures in a row means a common cause; grinding through the rest multiplies the damage |
| Sessions that restart and then die immediately | `--max-dead-boots` | 3 | A pane that is gone again by verification time means the session exited on boot — the way a dead credential actually presents (the agent quits on the 401, so there is no banner to read). Three in a row is a host- or credential-level fault (`0` disables) |
| Sessions booting into an auth failure | `--auth-halt-after` | 2 | Restarting the fleet against a broken credential deepens the cascade (`0` disables) |

A slow boot is not a dead one: a pane that is up but still `starting` when the
verify timeout expires is reported `unverified` and does not trip any brake.

A halted sweep exits non-zero (with `--json` too) and reports the reason.

Options:

```bash
--yes                    Actually restart (without it, plan only)
--dry-run                Force plan-only mode even with --yes
--spacing <dur>          Gap between boots (default 5s; 0 disables — not recommended)
--jitter <fraction>      Random +/- fraction applied to each gap (default 0.2)
--limit <n>              Restart at most N sessions (0 = all)
--verify-timeout <dur>   How long one session may take to prove it booted (default 30s)
--verify-poll <dur>      Verification poll interval (default 500ms)
--max-failures <n>       Halt after N consecutive failed restarts (default 3)
--max-dead-boots <n>     Halt after N consecutive boots whose pane died immediately (default 3, 0 disables)
--auth-halt-after <n>    Halt after N auth-failed boots (default 2, 0 disables)
--group <path>           Only consider sessions in this group and its descendants
--include-idle           Also treat status=idle sessions as down
--confirm-probes <n>     Probes that must agree a session is gone (default 2)
--confirm-delay <dur>    Delay between confirming probes (default 750ms)
--min-dead <n>           Minimum down sessions for a mass-death verdict (default 3)
--dead-fraction <f>      Share of should-be-alive sessions that must be down (default 0.5)
--json, -q               Machine-readable / minimal output
```

Recovery only ever writes the rows it restarted, one at a time, through a
targeted write with no table sweep — a session added by another process during
the (multi-minute) sweep can never be lost.

## Autostart Commands

Opt-in, once-per-boot session autostart. Only local, non-archived sessions you
explicitly enable are started after a host reboot, at most once per boot per
enable toggle. Sessions stopped deliberately (`session stop` or `/exit`) stay
stopped across reboots until started again.

A group's `max_concurrent` still applies (new groups default to 1). Autostart
never queues: when live sessions fill the group, the start counts as a failed
attempt and is retried up to `--max-attempts`, then again on the next boot. Raise
the group's limit to start several of its sessions. Sessions already `queued`
are left to the queue.

### autostart list

```bash
agent-deck autostart [list] [id|title] [--json] [-q]
```

Lists local sessions in the resolved profile with their autostart policy (`on`/`off`),
current session state, and current-boot outcome (`handled`, `pending`, `stopped (manual)`,
`retrying (N/3)`, `retry-limit (3/3)`, or `missing` for deleted registrations).

### autostart enable / disable

```bash
agent-deck autostart enable <id|title> [--json]
agent-deck autostart disable <id|title> [--json]
```

Matches only an exact session ID or unique exact title (preserving whitespace).
`enable` refuses missing, archived, and remote/SSH sessions. `disable` never
stops a running session and can clear stale registrations for deleted sessions.
Toggling `disable` then `enable` mints a fresh token so the session can retry
during the current boot without resetting other sessions' boot ledger.

### autostart install / uninstall / status

```bash
agent-deck autostart install [--dry-run] [--profile-only] [--enable-linger] [--json]
agent-deck autostart uninstall [--dry-run] [--json]
agent-deck autostart status [--json]
```

Installs, removes, or inspects the per-user once-per-boot service:
- **Linux**: `systemd --user` oneshot unit (`agent-deck-autostart.service`,
  `KillMode=process`, `RemainAfterExit=yes`). Carries `PATH`, `TERM`, `XDG_*`,
  `TMUX_TMPDIR`, and non-`worker-scratch` `CLAUDE_CONFIG_DIR` (a folder set in
  `config.toml` still wins over the unit's `CLAUDE_CONFIG_DIR`). Does not
  modify `loginctl` lingering unless `--enable-linger` is explicitly passed.
  `uninstall` also works without a running systemd user manager by removing the
  unit file and `default.target.wants` symlink directly.
- **macOS**: LaunchAgent (`com.agentdeck.autostart.plist`, `RunAtLoad`,
  `/bin/sh -c 'exec "$0" ...'` wrapper for BTM upgrade resilience).

### autostart run

```bash
agent-deck autostart run [--once] [--watch] [--all-profiles] [--poll 15s] [--retry 60s] [--max-attempts 3] [--json]
```

Runs the once-per-boot reconciler. By default runs a bounded boot pass (retrying
only retryable failures up to `--max-attempts` with `--retry` backoff) and exits
cleanly. Pass `--once` for a single immediate pass, or `--watch` for continuous
polling. A manual `session stop` or `autostart disable` racing in the brief
window between the pass's final pre-start check and tmux spawn can still be
superseded by the in-flight start.

## Worktree Commands

### worktree list

```bash
agent-deck worktree list
```

Lists worktrees and their associated sessions.

### worktree info

```bash
agent-deck worktree info <session>
```

Shows detailed worktree info for a session.

### worktree cleanup

```bash
agent-deck worktree cleanup [--force]
```

Finds orphaned worktrees/sessions. Dry-run by default; `--force` performs the cleanup.

### worktree checkpoint

```bash
agent-deck worktree checkpoint save --output FILE [--note FILE]
agent-deck worktree checkpoint preview FILE
agent-deck worktree checkpoint restore FILE --path NEW_PATH [--expect SHA256]
```

Move tracked text changes and a handoff note between Git checkouts at a known
base commit. Restore creates a new detached worktree outside the existing
worktrees. See [the worktree guide](https://github.com/asheshgoplani/agent-deck/blob/main/docs/guide/worktrees.md#save-and-restore-a-task-checkpoint)
for supported changes and file handling.

### worktree trust-hooks

```bash
agent-deck worktree trust-hooks <repo> [--hook setup|destruction] [--yes] [--revoke]
```

Reviews and approves the repository's `.agent-deck/worktree-setup.sh` / `worktree-destruction.sh`. Each hook is printed first (path, symlink target, command, sha256, first 20 lines). On a terminal it asks y/N; without one it refuses unless `--yes` is given. `--hook` limits it to one hook; `--revoke` forgets the approvals. `trust-scripts` is the older name and still works.

An approval is bound to the script's bytes, resolved path and interpreter (executable via `#!` vs `sh -e`); any change asks again. Unapproved hooks are skipped by `launch -w`, `add -w`, `worktree finish` and the other worktree commands when there is no terminal to ask on, with a one-line notice naming this command.

Global flags for one invocation: `--run-hooks` (older name `--allow-repo-scripts`, env `AGENT_DECK_ALLOW_REPO_SCRIPTS=1`) runs unapproved hooks after printing their sha256 and records nothing; add `--trust` to record the version that ran.

## MCP Commands

### mcp list

```bash
agent-deck mcp list [--json] [-q]
```

### mcp attached

```bash
agent-deck mcp attached [id|title] [--json] [-q]
```

Shows MCPs from LOCAL, GLOBAL, PROJECT scopes.

### mcp attach

```bash
agent-deck mcp attach <session> <mcp> [--global] [--restart]
```

- `--global`: Write to Claude config (all projects)
- `--restart`: Restart session immediately

### mcp detach

```bash
agent-deck mcp detach <session> <mcp> [--global] [--restart]
```

## Secret Commands

Store API keys and tokens once and refer to them from any env map as `secret:NAME`. Guide: [docs/guide/secrets.md](https://github.com/asheshgoplani/agent-deck/blob/main/docs/guide/secrets.md).

```bash
agent-deck secret set openai                       # hidden prompt, typed twice
pbpaste | agent-deck secret set anthropic          # or the value on stdin (one trailing newline dropped)
agent-deck secret set gh --from-env GH_TOKEN       # or from a variable in this shell
agent-deck secret list [--json]                    # names, backend, date; never values
agent-deck secret rm openai
agent-deck secret push openai gpu-box [--as oa]    # copy to a remote over ssh stdin
```

```toml
[tools.codex]
env = { OPENAI_API_KEY = "secret:openai" }
```

`secret:NAME` works in `[tools.X].env`, `[groups.X.claude].env`, `[conductors.X.claude].env`, `conductor setup --env` and `session restart --env KEY=secret:NAME`. The value goes only into a 0600 launch env file that the pane sources and then deletes, never into a command line, log or JSON. A re-run of the pane command outside agent-deck (tmux respawn) gets no secrets; restart from agent-deck. A value given as an argument (`secret set NAME VALUE`) is refused. Secrets are per profile (`-p`). Storage: macOS Keychain, Linux Secret Service (`secret-tool`) or a 0600 file in the profile dir; see `[secrets] backend` in the config reference. A missing secret leaves the variable unset with a pane warning; ssh (`--ssh`) and Docker-sandboxed sessions do not get `secret:` values (pane warning). Exit codes: 0 ok, 2 bad usage, bad name, empty value or not found, 1 other errors.

## Skill Commands

Skills are discovered from configured sources and attached per project for supported runtimes.

### skill list

```bash
agent-deck skill list [--source <name>] [--json] [-q]
agent-deck skill ls
```

`--source` filters by source name (for example `pool`, `claude-global`, `team`).

### skill attached

```bash
agent-deck skill attached [id|title] [--json] [-q]
```

Shows:
- Manifest-managed attachments from `<project>/.agent-deck/skills.toml`
- Unmanaged entries currently present in the managed project skill roots (`<project>/.claude/skills` and `<project>/.agents/skills`)

### skill attach

```bash
agent-deck skill attach <session> <skill> [--source <name>] [--restart] [--json] [-q]
```

- `--source`: Force source when name is ambiguous
- `--restart`: Restart session immediately after attach for Claude, Gemini, and Codex sessions

Attach target root is runtime-specific:
- Claude-compatible sessions -> `<project>/.claude/skills`
- Gemini, Codex, and Pi sessions -> `<project>/.agents/skills`

### skill detach

```bash
agent-deck skill detach <session> <skill> [--source <name>] [--restart] [--json] [-q]
```

- `--source`: Filter by source when detaching
- `--restart`: Restart session immediately after detach for Claude, Gemini, and Codex sessions

### skill source list

```bash
agent-deck skill source list [--json] [-q]
agent-deck skill source ls
```

### skill source add

```bash
agent-deck skill source add <name> <path> [--description "..."] [--json] [-q]
```

### skill source remove

```bash
agent-deck skill source remove <name> [--json] [-q]
agent-deck skill source rm <name>
```

## Group Commands

`-g/--group` on `add`, `launch`, `session fork` and `session move --group` resolves the same way: a unique short name goes to the existing group's full path (`workers` → `deck/team/workers`), a name shared by several groups is an error that lists them, and an unknown name is created as typed.

### group list

```bash
agent-deck group list [--json] [-q]
agent-deck group show <name> [--resolved] [--json]   # --resolved adds the effective claude config
```

`group list` counts each group's sessions together with its subgroups'. Like `status`, it leaves archived sessions out of every count: the per-group session count and status counts and the total (`session_count`, `status` and `total_sessions` in `--json`). A group whose sessions are all archived is still listed, with a count of 0, as an empty group is.

### group create

```bash
agent-deck group create <name> [--parent <group>] [--default-path <dir>] [--max-concurrent N]
agent-deck group update <name> [--default-path <dir> | --clear-default-path] [--max-concurrent N]
```

`--max-concurrent`: 0 = unlimited, 1 = serial, N = cap. Flags may follow the name.

### group delete

```bash
agent-deck group delete <name> [--force]
```

`--force`: Move the sessions of the group and its subgroups to the parent group (to My Sessions for a root group) and delete.

### group move

```bash
agent-deck group move <session> <group>
agent-deck group move <group> --to-profile <name> [--force]   # move every session in the group to another profile
agent-deck group change <group> [<dest>]                     # reparent a group (no dest = root)
agent-deck group reorder <name> --up|--down|--position N
agent-deck session move <id|title> <new-path> [--group <g>] [--copy] [--no-restart]
agent-deck session move <id|title> --to-remote <name> [--force] [--transfer-id <id>]
agent-deck session move <id|title> --from-remote <name> [--force] [--transfer-id <id>]
```

Use `""` or `root` to move to default group. `session move` moves a session to a new path and carries its Claude history along. `--to-remote` moves a local session to an attached remote deck and `--from-remote` brings one back; both preflight the destination before stopping the source, carry inert metadata and conversation history, and ask before cancelling an active turn or a foreground command in its shell (`--force` confirms that cancellation in the non-interactive CLI). The destination rebuilds the launch command from its own tool allow-list and local config and leaves the moved session stopped. Pass `--transfer-id <id>` to reconcile an unknown outcome. Both hosts need an agent-deck version that supports the transfer.

The move uses `session transfer-preflight` to check the destination and `session transfer-status` to verify its receipt, resume ID and history. Remote `session transfer-export --expected-id <id>` checks the selected ID before stopping anything. `session transfer-cleanup <id> <transfer-id> <generation> --fingerprint <hash>` requires the destination-confirmed fingerprint to match the recorded export. In both directions cleanup rereads the source and retains it if its snapshot or spawn generation changed, it has a live pane, or the tmux lookup fails.

OpenCode 2 moves the selected chat through its native export/import commands and requires OpenCode 2 on both hosts and the project or a parent directory in the destination's `[security] trusted_folders`. Claude Code, Codex, Gemini CLI, Pi, and Oh My Pi move their transcript files; Oh My Pi chats that reference external image data are refused. The project must be outside the destination's Agent Deck and harness data directories. New files use `0600` instead of the source permissions. Only shell sessions can move without history. A failed export or confirmed import failure triggers a restart attempt for a previously running source; it cannot restore a cancelled command or turn. If the import outcome is unknown in either direction, the source stays stopped. Retry with the `--transfer-id` shown in the error before starting either copy. With `--json`, the error code is `TRANSFER_UNRESOLVED` and `transfer_id` contains the retry ID.

## Profile Commands

Select a profile with `-p <name>` before the command or set `AGENTDECK_PROFILE`.
The flag takes precedence. The rule is applied where the profile's session
store is opened. If the name is unknown, a command that opens the store (such
as `list`, `status`, `session send`, `inbox` or `group list`) exits nonzero,
lists the existing profiles on stderr (also those found only under the other
data root) and creates nothing. Reads of other per-profile data refuse an
unknown profile the same way: `trace`, `trace stats`, `trace ingest`,
`events stats`, `events follow`, `list --cached --json`, `inbox export`,
`session start`/`stop`, `ask list` and `stats`. `todo` is host-wide, and
`secret` keeps its own per-profile store that `secret set` may start
before the session store exists, so both are unaffected. A profile name is one
literal directory name: `%`, `#` and `?` in it are ordinary characters.
Commands that never open the store, such as
`doctor`, `remote list` or `system stats`, are unaffected. The TUI, `web`,
`add`, `launch`, `try`, `conductor setup`, `group create`, `watcher create`
and `openclaw sync` create a missing profile on first use and, like
`profile create`, report it once on stderr. Hook callbacks (`hook-handler`,
`codex-notify`, `trace hook`, the statusline and usage feeds) skip an unknown
profile quietly and never create it. Conductor `status` and `list` report a
conductor whose profile is gone as `profile missing`. On a remote host,
`[remotes.*] profile` must name a profile that exists there; create it with
`agent-deck profile create <name>` on that host. The default profile still
works on a fresh install. A missing profile inferred from `CLAUDE_CONFIG_DIR`
still warns and falls back to the default.

```bash
agent-deck profile list
agent-deck profile create <name>
agent-deck profile delete <name> [--yes]   # refuses while any of its sessions runs; --json needs --yes
agent-deck profile default [name]
```

## Conductor Commands

```bash
agent-deck conductor setup <name> [--description "..."] [--heartbeat|--no-heartbeat]
agent-deck conductor teardown <name> [--remove]
agent-deck conductor teardown --all [--remove]
agent-deck conductor status [name]
agent-deck conductor list [--profile <name>]
```

- `setup` creates `<conductor dir>/<name>/` plus `meta.json` (conductor dir: `[conductor].dir`, else `~/.local/share/agent-deck/conductor`, with legacy `~/.agent-deck/conductor` as a fallback) and registers `conductor-<name>` session in the selected profile.
- Re-running `setup <name>` without `--agent` keeps the conductor's existing agent (new conductors default to `claude`); pass `--agent` explicitly to switch. On a switch, the previous agent's instructions file (`CLAUDE.md` / `AGENTS.md` / `HERMES.md`) is deleted only if it still matches the generated template; an edited file is renamed to `<file>.bak-<timestamp>`.
- `setup` also installs shared `<conductor dir>/CLAUDE.md` (or symlink via `--shared-claude-md`).
- Heartbeat timers run per conductor (default every 15 minutes) and can be disabled with `--no-heartbeat`.
- Heartbeat sends use non-blocking `session send --json --no-wait` to avoid timeout churn when sessions are busy. A send the idle gate skipped or a muted trigger dropped (`"skipped": true` / `"muted": true`) is not saved as delivered, so the same tick is offered again next time.
- `heartbeat.sh` takes `<conductor dir>/<name>/heartbeat.lock` with `flock -n` (a second run exits 0; without `flock`, as on macOS, it runs unlocked). When the conductor is `error`, `stopped` or missing it appends `heartbeat: conductor <name> is <status>; heartbeat not sent` to `heartbeat.log` and queues one `conductor notify --tier urgent` item, once per outage (cleared when it is `idle` or `waiting` again).
- Bridge daemon is installed only when Telegram and/or Slack is configured in `[conductor]`.
- Transition notifier daemon (`agent-deck notify-daemon`) is installed by setup and sends event nudges on `running -> waiting|error|idle` transitions (parent first, then conductor fallback).

### notify / outbox / tier-filter - What reaches the human (#2469)

```bash
agent-deck conductor notify --tier urgent|info [--conductor <name>] [--json] "<text>"   # or --message-file FILE
agent-deck conductor outbox [--json] [--conductor <name>] [--all] [--ack <id>...]
agent-deck conductor tier-filter --json [--conductor <name>] [--reply-id <id>] < reply.txt
agent-deck conductor tier-filter --json [--conductor <name>] --ack <reply-id>
```

| Command | Description |
|---------|-------------|
| `notify` | Queue one item for the human in the durable outbox `runtime/human-outbox/<conductor>.jsonl` (`{id, ts, tier, text, th, acked}`, text capped at 4000 B). The same text within 24 h is one record. Use it from any turn (wake-nudge, Stop-block): replies outside a heartbeat are not forwarded. Urgent never dedups into info: an `info` item with the same text still pending is upgraded to `urgent`, one already delivered gets a new `urgent` record. |
| `outbox` | List unacked items (`--all` adds delivered ones), or `--ack` ids once delivered; acking twice is a no-op. The bridge polls this every 5 s, forwards each `urgent` item at once as its own `[<name>] <text>` message (at most 10 per poll) and acks it only after a channel accepted it; queued `info` leaves as separate digest messages of at most 20 items. A chunk Telegram cannot parse as HTML is resent as plain text. Unacked items expire after 72 h, and at most 200 items are kept per conductor (acked first, then info, then urgent are dropped). |
| `tier-filter` | Apply the tier rules to a conductor reply on stdin: `NEED:` / `[urgent]` / `URGENT:` lines go to `send_now` (escalated once as `STILL BLOCKED (N cycles, no reply)` on cycle `[conductor] need_retire_cycles`, then dropped; counts persist in `<conductor>.need.json`), `[info]` / `INFO:` lines are queued, `[STATUS]` and prose stay local. Output `{"send_now":[...],"queued":n,"digest_due":bool,"digest":[...]}`; `digest` holds the unacked info items when `[conductor] human_digest_minutes` passed since the last digest, or whenever there is something to send now. `--reply-id <id>` names a reply the caller delivers itself (the bridge passes the reply's hash, or a fresh id per heartbeat tick): its retire counts stay pending until `--ack <id>` confirms a channel accepted the message, so an undelivered reply (stale token, platform outage), retried or followed by new replies, never advances a line toward `STILL BLOCKED` or the drop. A reply with nothing to send commits at once; an ack for a superseded or already-acked id is a no-op (`{"conductor":...,"reply_id":...,"committed":false}`). Without `--reply-id` the counts commit at once. The outbox and the ledger are owner-only (directory `0700`, files `0600`). |

Without `--conductor`, the name comes from the calling session's title (`conductor-<name>`, via `AGENTDECK_INSTANCE_ID`).

## Inbox Commands

### peek - Show pending records without consuming

```bash
agent-deck inbox peek [--json] [<session-id>|self]
```

Read-only view of the parent's pending records, rendered as the prompt-time drain injects them (`[tier] title (id): status` plus the child's text). Nothing is consumed or marked.

### stats - Communication counters per parent

```bash
agent-deck inbox stats [--json] [<session-id>|self]
agent-deck inbox stats [--json] --all
agent-deck inbox stats --reset <session-id>
```

Read-only counters (#2469) kept per parent under `runtime/inbox-stats/`: records by tier (`records_urgent`, `records_info`, `records_legacy`), turns suppressed (`noise_suppressed`, `dedup_suppressed`), wakeups (`wakeups_urgent` counts wake sends dispatched; a dispatched send that then refuses in the parent's pane, because of typed text in its input box or an open menu, still counts, and is logged as `wake_nudge_dispatch_failed`; `wakeups_digest`, `wakeups_suppressed`, and `wakeups_gated` for records that could wake but dispatched nothing because the parent is not a wake target, was busy or was debounced; a record that is not a reply wakes only a conductor, or any idle Claude or `codex` parent with `[inbox] wake_parents = true`), delivery (`drains`, `records_delivered`, `bytes_injected`, `text_bytes`), notices withdrawn because the parent already read the child's result with `session output` (`wakeups_withdrawn`, `records_withdrawn`) and `last_urgent_latency_ms`. The text form adds the signal ratio (recorded turns over observed turns). Nothing is consumed.

Every record drained with `inbox drain` now carries `tier`, `trigger`, `text` (the child's new text, capped), `text_hash`, `turn_uuid`, `question` and `seq`; the text form prints the text indented under the record line.

### dead-letter - Inspect and resolve terminal delivery failures

```bash
agent-deck inbox dead-letter list [--json]
agent-deck inbox dead-letter show [--json] <record-id>
agent-deck inbox dead-letter retry [--json] <record-id>
agent-deck inbox dead-letter purge [--json] --older-than <duration>
agent-deck inbox dead-letter purge [--json] --yes
```

`list` and `show` (#2111) are read-only forensic inspection of every physical
record, including malformed and undecodable ones: they intentionally do
include the raw on-disk bytes (base64 in `--json`) so a broken record can be
diagnosed without routing or repairing it. They never consume or mutate a
store, and each record's `ref` identifies an exact source snapshot and byte
offset — any append or rewrite to that source invalidates old refs, so a
stale `show <ref>` is refused rather than silently pointing at the wrong
record. `list`/`show` output also includes each record's `id`: a content hash
that stays stable across unrelated changes elsewhere in the same store, and
is what `retry`/`purge` (#2062) actually key off (accepting a unique prefix).

`retry` re-resolves the child's current parent and commits the event to that
parent's durable inbox before removing exactly the delivered dead-letter record.
If the child or parent no longer exists, or the target remains undeliverable,
the command exits non-zero and retains the record. `retry` may act on an
`_unowned` record (it is redelivered like any other).

An unbounded purge requires `--yes`. `--older-than` is the non-interactive,
bounded alternative; corrupt or undated records are never selected by an age
bound. Unlike `retry`, `purge` never removes a record from the `_unowned`
discovery ledger — that ledger has no ack path, so only the TTL sweep
(`SweepInboxByTTL`, the same 7-day-default horizon `inbox` events use) may
reclaim one; purging otherwise would erase the only evidence a remote
session had stalled. `purge`'s human-readable summary reports how many
`_unowned` records were skipped; the count still shows up in `inbox drain`'s
pending total until the TTL sweep clears it.

`retry` and `purge` both accept `--json`, printing a JSON array of
`{"id", "action", "outcome", "reason"}` objects — one entry per record
retry/purge actually considered, including any `_unowned` record purge
skipped (`outcome: "skipped"`) — instead of the human-readable summary line.

## Remote Commands

Manage agent-deck instances running on remote SSH servers. Remote sessions appear alongside local sessions in the TUI and CLI.

Registered remotes are named fleet endpoints. They are separate from the per-session SSH destination used by `agent-deck add --ssh`.

Remote configuration is stored in `$XDG_CONFIG_HOME/agent-deck/config.toml` (default `~/.config/agent-deck/config.toml`) under the `[remotes]` map.

### remote add

```bash
agent-deck remote add <name> <user@host> [options]
```

| Flag | Description |
|------|-------------|
| `--agent-deck-path <path>` | Path to the agent-deck binary on the remote (default: `agent-deck`) |
| `--profile <name>` | Remote profile to use (default: `default`) |

Registers a remote instance. If agent-deck is not found on the remote, it is installed automatically. Remote names must be alphanumeric and may contain underscores or hyphens (no spaces, slashes, dots, or colons).

### remote remove / rm

```bash
agent-deck remote remove <name>
agent-deck remote rm <name>
```

Removes a remote from configuration.

### remote pause / resume

```bash
agent-deck remote pause dev
agent-deck remote resume dev
```

Pause sets `paused = true` under `[remotes.dev]` without contacting the host. This controller skips new status polls, version checks, automatic updates and scheduled talkback until you resume. `remote list` still shows the remote as `paused` (`"paused": true` in JSON). The pause survives `remote list --retry`. Fleet-wide `remote sessions` and `remote update` skip paused hosts. Explicit commands such as `remote sessions dev` can still connect.

### remote list / ls

```bash
agent-deck remote list [--json] [--check]
agent-deck remote ls [--json] [--check]
```

Lists all configured remotes. The VERSION column shows the agent-deck version each remote last reported (learned by the TUI poll, `remote update`, or `--check`), with `↑` when it is older than this controller; `-` means never checked. `--check` asks every unpaused remote now (its version, then its `update --timer-status --json`) and refreshes that cache. Use `--json` for scripting (`version`, `version_checked_at`, `outdated`, and `timer: {installed, kind, active, last_run, next_run, legacy_unit, note}` plus `timer_checked_at` once a check has read it). Once a `--check` has read it, the last text column ends with the remote's timer (`timer active (systemd)`, `timer none (nudge only)`, `timer unknown`). A remote whose binary is too old for `--timer-status --json`, or that is unreachable, reports `"kind": "unknown"` and the command still succeeds; `kind: none` means the remote updates only when this controller nudges it, which `remote update --install-timer <name>` fixes.

### remote sessions

```bash
agent-deck remote sessions [name] [--json] [--with-errors|--json-envelope]
```

Fetches active sessions from all unpaused remotes, or from a specific remote if `name` is provided. Displays title, tool, live status, and session ID. Use `--json` for scripting: it emits a bare array of sessions, so consumers piping through `jq '.[]'` keep working. If any remote cannot be reached the command exits `1` in every mode: text mode prints the error, and bare `--json` writes `[name] Error: ...` to stderr while stdout stays a bare array of the sessions from the reachable remotes.

To also get the failures in the JSON output, add `--with-errors` (or the equivalent `--json-envelope`, which implies `--json`): the output becomes `{"sessions": [...], "errors": [{"name", "host", "error"}]}`, and the exit code is `1` if any remote failed, as in the other modes. This envelope is always opt-in, so the plain `--json` shape stays stable for existing scripts.

In the TUI, remote sessions use the same status indicators and nested group tree as local sessions. A remote session whose `parent_session_id` (included in `--json` when set) names another session in the same remote group, such as a conductor's child, is shown one level under that parent; when the parent is not listed there it is shown flat. Each `--json` row also carries `favorite: true` when the session is a favourite on the remote (the key is absent otherwise, and from remotes too old to report it), so a remote favourite needs no separate `remote <name> list --json` call. Remote headers and groups can be collapsed, and `K`/`J` preserve a manual order within each remote group, moving a conductor's child only among its siblings. A session's location (local or SSH host plus remote path) is part of its identity, so identical titles at different locations do not collide.

Fresh, unselected remote sessions use bold titles for running and waiting sessions and underlined titles for errors, matching local rows.

### remote conversation and status reads

```bash
agent-deck remote <name> recall timeline <session> --json [--tail N | --since <cursor> | --before <before_cursor> --limit N] [--kinds a,b] [--skip-empty-body]
agent-deck remote <name> recall follow <session> --after <cursor|end> --jsonl [--status]
agent-deck remote <name> events follow --jsonl [--since <cursor>] [--kind <prefix,...>] [--session <id>] [--profile <name>]
agent-deck remote <name> events publish --kind macapp.open.ack|macapp.switch.ack|macapp.browser.response|macapp.app.focus|macapp.ask.seen --session <id> --data-file - < reply.json
agent-deck remote <name> session send-status <send-id> --json
```

Forwards the local read to the owner host and prints its output unchanged (rows v2 snapshots, follow frames, event frames, send-status records), in one SSH round trip on a dedicated channel; one-shot calls never open the persistent remote channel. Flags are checked on the owner host inside that same channel: an owner whose core predates the verb or flag answers exit 1 and, for `--json`/`--jsonl`, one `{error, remote, remote_version}` object whose `error` contains `unsupported remote command`, so clients fall back. Snapshots and send-status have a five minute deadline. A follow streams until the controller's stdin closes or the controller is terminated; the owner host then terminates and reaps its own reader. Stdin is the lifetime signal: a follow started with stdin from `/dev/null` (`</dev/null`, or a background job of a non-interactive shell) exits 0 within seconds with no output, so a long-lived consumer keeps a pipe to its stdin open and closes it to stop. Local `events follow` and `recall follow` ignore stdin. It never retries: resume with the last processed cursor. See `docs/remote-recall.md`. `events publish` is the one write: it forwards only the Mac app's reply kinds, with the payload on stdin (at most 2 MiB, read before SSH); other kinds (kinds are matched exactly, so a mixed-case spelling is another kind), inline `--data` and file paths are refused before the remote is contacted. Kind names are lowercase: the local `agent-deck events publish --kind` refuses a kind with any uppercase letter (for example a third-party `macapp.myPlugin`) with exit 2, and so does the owner host. It is negotiated like a read (an older owner answers `unsupported remote command`), and the owner accepts it only for one of its own sessions (`--session`; `macapp.app.focus` may omit it).

### remote drain

```bash
agent-deck remote drain <remote-name> [--into <session-id>] [--json]
```

Pulls the completion and transition records a remote agent-deck instance holds and writes them into **this** machine's inbox, so a conductor that launched workers on another host learns they finished without tmux-scraping or file polling (issue #1948).

Transition notifications are parent-linked, and a `parent_session_id` cannot point across machines — so a remote worker's completion never reaches a conductor on a different host. `remote drain` closes that gap by pulling: the conductor's own command is the delivery event, so there is no delivery handshake, no ack, and nothing to replay.

| Flag | Description |
| --- | --- |
| `--into <session-id>` | Local session whose inbox receives the records (default: the calling session, same resolution as `inbox drain self`) |
| `--json` | Emit `{remote, host, target_session_id, fetched, written, duplicates, unknown, writer, records, cursor_before, cursor_after, legacy_export, woke}` for a conductor heartbeat. `cursor_before`/`cursor_after` are the cursor sent and the one saved (equal when it was pinned); both are absent and `legacy_export` is `true` when the remote only speaks the full export. `woke` is `true` when an ingested record woke the conductor. |

- **What it returns.** Completions (from the completion ledger) *and* transitions — including the waiting/error/idle flips of sessions that have no parent on the remote host, which is the normal state for a worker whose conductor is on another machine. Those are kept in a reserved `_unowned` ledger beside the per-parent inboxes; a quota-stalled remote session shows up in a drain because of it. Sessions that opted out with `--no-transition-notify` are never exported.
- **Read-only on the remote.** It runs the remote's `agent-deck inbox export`, which consumes, truncates and marks nothing. Two conductors draining the same host both receive the records, and the host's own conductor still drains its inbox normally.
- **Safe to repeat.** Records are written through the inbox's existing fingerprint dedup, so a second drain reports `0 new` and adds no duplicate line. Across a consumption boundary the `turn_fingerprint` consumed ledger collapses a re-pulled record instead.
- **Records are stored under `<remote>:<child-id>`.** A child id is only unique on the host that minted it — `run-task --child <ID>` takes any string — so two hosts running the same named task would otherwise produce records that destroy each other in the conductor's inbox (every identity rule downstream keys on the child id). The stored id names its host, in the same `<remote>:<session>` spelling the TUI uses for remote sessions.
- **Honest about failure.** Exit `0` = drained (a reachable remote with nothing pending says so explicitly), `2` = unknown remote / none configured, `3` = the remote could not be reached *or could not read its own records*. Neither an ssh failure nor an unreadable record file on the remote ever reads as "nothing to report".
- **Scoped to the remote's profile.** The inbox, journal and completion-ledger directories on a host are shared by all its profiles, so the export always runs as `inbox export --profile <name>` with the remote's configured `profile` (`default` when unset) and returns only that profile's records; a record without a profile is never exported. The drain filters again before writing anything and reports only the number of records it dropped (`foreign_dropped` in `--json`).
- The remote must run a build that has `inbox export --profile`; an older one fails the drain (it would answer with every profile's records) and is reported as a version error pointing at `agent-deck remote update`.
- **Incremental by cursor.** Each (remote, conductor) pair keeps a cursor in `runtime/remote-cursors/<remote>.<conductor>.json` (`agent-deck inbox cursor`): the newest turn-journal seq received per remote child, the completion-ledger entry received per child, and how far into the remote's `_unowned` ledger it has read. Positions follow write order, not timestamps, so a record stamped earlier than one already received (a completion stamped with the hook's time, a worker in another process, a clock step) still crosses. The drain sends it on stdin as `inbox export --json --profile <name> --after - --with-writer` (a cursor can outgrow a single command-line argument), so the remote answers only what is new, and export and writer status share one SSH round trip. The cursor names only remote children active within the last 14 days (the receiver's consumed-turn horizon, past which a record could not land anyway) whose turn journal still exists; removing a session on the remote removes its journal, so it drops out of the next cursor. The cursor advances only when every record of the batch was inserted or already present; a failed or unconfirmed write pins it, the next drain refetches the batch and the dedup absorbs the overlap. Other parents' inboxes on the remote are not shipped in this mode, and neither is any child whose parent is a session on the remote itself; only children of the conductor on the other machine (and orphans) cross. A remote too old for `--after` (it rejects the flag) gets today's full export; the first such drain saves a position-less `_legacy` cursor so the conductor stays enrolled for `talkback_interval_secs` after it consumes the records. Concurrent drains of one pair (CLI and daemon) serialise the cursor write under a file lock. An urgent record inserted before a later write in the same batch failed still wakes the conductor.
- **Wakes like a local record.** Ingested records keep the tier the remote classified. If any fresh record has a tier in the conductor's `[inbox] wake_on` (default `urgent`), the idle conductor gets one wake per drain naming the newest one, through the same gate and headline as a local record. Info records never wake.
- **Scheduled.** `[remotes.<name>] talkback_interval_secs` makes the notify-daemon run this drain on its own for every enrolled conductor (see config-reference.md).

Narrowing a drain to one conductor's children (`--parent <conductor-id>@<host>`) is deferred; it is sugar over this pull.

### remote attach

```bash
agent-deck remote attach [--shell tmux|window] <remote-name> <session-title-or-id>
```

Attaches interactively to a session running on a remote instance. Accepts either a full session title or an ID prefix. `--shell` opens a shell on the remote before attaching and requires the remote to support `session attach --shell`. In the TUI, opening a queued remote row (Enter, Alt+Enter, Shift+Enter, double-click, open shell here, insert mode) shows `'<title>' on <remote> is queued until group '<group>' has a free slot` and does not attach.

Remote attach passes the remote terminal's clipboard codes (OSC 52) through on purpose, so only attach to remotes you trust.

### remote rename

```bash
agent-deck remote rename <remote-name> <session-title-or-id> <new-title>
```

Renames a session on a remote instance.

### remote exec (management commands forwarded to a named remote)

```bash
agent-deck remote <name> <command> [arguments]
```

`remote <name>` forwards a command to run *on* that remote, using the remote's own accounts, harnesses and worktrees rather than the controller's: `list/status/health`, `show/output/send`, `add/launch`, `session start/stop/restart/fork/archive/unarchive/set`, `session send-keys` (one `--named-key`, `--text` or `--enter` per call; `--stream` is not forwarded), `session command <id|title> "/model <model>"` (`/model` only; `--json`, `--timeout`, `--wait-idle`), `session switch/switch-preview/switch-account`, `worktree list/info/cleanup`, `mcp list/attach`, `skill list/attached/attach/detach`, `group list/reorder`, and the read-only `limits [--json]` (the remote's own accounts and 5h/7d windows; a remote whose agent-deck predates `limits` answers `unsupported remote command "limits" on remote "NAME"; update its agent-deck`, as `{error, remote, remote_version}` under `--json`). Use `remote exec <name> <command>` if `<command>` happens to collide with a top-level `remote` management verb (e.g. `list`).

`session switch`/`switch-preview` forwarded this way runs the remote's own switch engine with the same guards as a local switch (ownership revalidation, managed-source refusal, journaled account/harness moves) — the CLI only forwards a closed set of subcommands, so no local path or credential can reach it. `switch-preview --json` previews losses/warnings before committing; the confirmed switch reports `verified`, `pending`, or `failed` with `recovery_required` when applicable. This requires the remote to already be a target you can reach and administer — it does not let a controller switch accounts *for* a remote it doesn't own.

### remote update

```bash
agent-deck remote update [name | --all] [--force] [--dry-run] [--json]
agent-deck remote update [name | --all] --from-build <dir>
agent-deck remote update --install-timer [name | --all] [--json]
```

Downloads and installs the correct agent-deck binary (detected platform/arch) on a specific remote, or with `--all` (or no name) on every configured remote whose version is older than this controller's.

`--from-build <dir>` installs from a local directory of release-layout archives (darwin/arm64, linux/amd64, linux/arm64) instead of downloading a published release — for deploying a verified local build to remotes before it's released. Each archive is still checksum- and version-verified before the atomic install; a remote running a local build takes precedence over one running an equal-or-older published release for restart-watcher purposes. `--force` allows reinstalling the same version or downgrading (normally refused). `--dry-run` verifies the artifacts and prints destination paths without installing. Remotes run one at a time and each is reported as updated, already current, or failed with the reason; a remote that fails stays on its version (the archive is checksum-verified before deploy and the remote is re-checked afterwards, never a partial binary). Exit status is 1 when any remote failed. Remotes follow the controller's version automatically unless `[updates] auto_update_remotes = false` is set (see the config reference). When the remote user cannot write the install directory (a root-owned `/usr/local/bin`), the deploy runs through `sudo -n` if the remote allows passwordless sudo; otherwise it fails with `install path <path> is not writable by <user>` and the remedy (move the binary to `~/.local/bin` behind a symlink at the old path, or run the update with sudo). `agent-deck update` on the remote itself reports the same error for that case. The deploy first resolves the install path through symlinks on the remote (`readlink` style), so the documented "symlink at the old path to `~/.local/bin/agent-deck`" layout works: the file behind the link is replaced, its owner and mode are kept (then made readable and executable for everyone), sudo is used only when the resolved file's directory is unwritable, and a symlink is never replaced by a regular file. When `command -v agent-deck` on the remote resolves to a different file than `agent_deck_path`, both are updated and the report names both, unless the `$PATH` binary is already at that version or newer, in which case it is left alone and the report says so. A file owned by another user is replaced through sudo so its owner is kept, and a non-root deploy keeps the file's group; if owner or group cannot be restored the deploy aborts with the original in place. If the remote cannot say what it runs (the `command -v`, resolve or version probe fails or answers ambiguously) nothing is written and the remote is reported as skipped with the probe error. After the deploy, `command -v agent-deck` must resolve to the deployed file's inode and report the new version. When `agent_deck_path` is set explicitly and that entry is verified by inode to be the deployed file (reporting the new version) but sits off the remote's non-interactive `$PATH`, the update counts as a success with a warning in the report (sessions started via SSH may need PATH); without an explicit `agent_deck_path` the controller itself relies on `$PATH`, so that case stays a failure. The deploy stages to a temp file unique to that run, takes a lock directory next to the binary (`<path>.lock`, treated as abandoned after 15 minutes) so two controllers cannot interleave writes; a remote whose lock another deploy holds is reported as skipped, not failed. While a sweep from this controller is still running (the TUI's startup sweep, say), `remote update --all` waits for it up to two minutes and then reports the remotes it covers as `sweep already in progress, remote <name> is being updated by <pid>` with exit status 0. The version cache is refreshed after each remote's deploy, so `remote list` shows the new version right away.

<!-- docsgen:ignore: the next line quotes output or keys, not a command -->
After each remote it updated or found current (not with `--dry-run`), `remote update` runs that remote's `update --ensure-timer --json`, so the remote installs (or migrates a hand-made `agentdeck-autoupdate.timer` to) its own update timer and stops depending on this controller's nudge; the outcome is appended to the remote's report line (`update timer: ...`, or `update timer not ensured: <error>` for a remote too old for the flag) and never fails the update. `remote update --install-timer [name | --all] [--json]` does only that, with the explicit `update --install-timer --json` on each remote (over the same SSH runner, retried on a dedicated connection when the shared ControlMaster refuses a session, since the install is idempotent), then reads the remote's timer back and caches it for `remote list`; text output is one line per remote (`<name>: migrated legacy timer agentdeck-autoupdate.timer -> agent-deck-autoupdate.timer; now timer active (systemd)`), `--json` an array of `{name, host, ok, action, migrated, summary, error, timer}`. A remote whose binary predates JSON timer output still runs its own `--install-timer` and is reported as `remote binary predates timer migration: <its first line>; update the remote's agent-deck first (agent-deck remote update) so it can retire a hand-made legacy timer` (an old binary's install leaves a hand-made legacy timer running beside the new one), with its timer read back as `unknown`. Exit status is 1 when any remote failed. The TUI's remote update action does the same `--ensure-timer` after a successful deploy, and the remote preview shows the timer under the version line (`update timer active (systemd) · next Oct 4 02:00`, `update timer none · updates only when this controller nudges it`, `update timer unknown`), refreshed with the hourly version check.

### remote clear-chat-cache

```bash
agent-deck remote clear-chat-cache <name> [session] [--json]
```

Drops the transcript rows this machine cached for Chat mode (the TUI's `alt+c` view) for every chat on the remote `<name>`, or only for `session`, under the profile the TUI keeps its chats in (the effective local profile; an inferred profile that does not exist falls back to the configured default). Drafts and messages not yet sent stay. A chat that is open in a running TUI reads its recent history again from the owner host (the last 200 rows, then whatever comes next) within one sync interval. It makes no SSH call, so it also works for a remote that is unreachable or no longer configured. `--json` prints `{"remote", "session", "cleared"}`, where `cleared` counts the caches dropped (a chat with nothing cached is not counted). A chat that cannot be opened does not stop the others; the command then reports it and exits 1. Exit status 2 means a name that is not a plain remote or session name. The cache size per chat is `[remote] chat_cache_rows` (see the config reference).

### Examples

```bash
agent-deck remote add dev user@dev-box
agent-deck remote add prod user@prod-server --agent-deck-path /usr/local/bin/agent-deck
agent-deck remote list
agent-deck remote sessions dev
agent-deck remote attach dev my-session
agent-deck remote rename dev my-session new-name
agent-deck remote update --all    # update every remote older than this controller
agent-deck remote update dev      # update specific remote
agent-deck remote update --install-timer --all   # give every remote its own update timer
```

SSH uses OpenSSH host-key verification and `BatchMode=yes`; unknown or changed hosts fail instead of prompting. Authenticate with an SSH agent or configured key and establish trust in `known_hosts` before registering a remote. `remote update` verifies the downloaded archive against the release checksums before deployment.

## Health Command

### health - Local runtime health

```bash
agent-deck health [--json] [--since <dur>]
```

Reads local runtime health for the selected profile: no data leaves the host. Reports per-process (TUI, notify-daemon, web) samples — CPU%, RSS, open FDs, goroutines, hook files, status-pass latency, session count, tmux calls, session-list DB latency — against the performance budgets (`status_pass_ms_exclusive`, `open_fds_exclusive`, `tmux_calls_per_session`, `remote_poll_ms_exclusive`). The descriptor budget grows by `open_fds_per_session` for each session the process manages, is capped at four fifths of its open-file limit, and each sample records the budget it was checked against (`open_fds_budget`). `--since <dur>` sets the history window (default `1h`; positive Go duration, e.g. `30m`). `--json` emits the same data machine-readably.

Open FDs are counted natively for the sampling process itself (`/proc/self/fd` on Linux, `proc_pidinfo` on macOS; no `lsof`). Each sample's `open_fds_support` is `sampled` when `open_fds` holds a count, or `unsupported` on a platform with no native count; `open_fds` stays `null` then, and the text report prints the descriptor budget as unsupported (flagged once) instead of a budget it cannot check. The same value appears as `budgets.open_fds_support`.

```bash
agent-deck health --json --since 1h
```

## Inbox Commands

### inbox - Durable completion/transition records

```bash
agent-deck inbox <session-id|title|self>               # legacy form: reads AND clears; resolves the target like drain, unknown target exits 2
agent-deck inbox drain [--json] [--strict] [<id>|self]  # consume pending completion events
agent-deck inbox export [--json] [--profile <name>]     # read-only: this profile's records on this host, nothing consumed
agent-deck inbox export --json --after '<cursor>' [--with-writer]  # read-only: only records newer than the cursor
agent-deck inbox cursor [--json] [<remote>]             # the remote-talkback cursors this machine keeps
agent-deck inbox dead-letter list|show|retry|purge     # inspect, redeliver or purge dead-letter records
agent-deck inbox writer-status [--json]                 # is a notify-daemon actually recording transitions here?
```

`drain` preserves distinct turns per child and dedups re-delivery via `turn_fingerprint`; run it first on every heartbeat — reading clears the inbox. `export` is what `remote drain` runs over SSH to pull one host's records into another without consuming anything locally. `dead-letter list`/`dead-letter show` inspect records that failed to route, with raw bytes preserved for diagnosis; `retry` and `purge` resolve them (see [dead-letter](#dead-letter---inspect-and-resolve-terminal-delivery-failures)). `writer-status` answers "is anything watching?" — without it, an empty `export` can't be told apart from a host where no notify-daemon has ever run.

`export --after '<cursor>'` (requires `--json`) is the incremental form `remote drain` uses; `--after -` reads the cursor from stdin, which is how `remote drain` sends it. The cursor is `{"<child_id>": <seq>, "_ts": "<RFC3339>", "_ledger": {"<child_id>": "<RFC3339>#<hash>"}, "_unowned": {"n": <count>, "last": "<mark>"}}` (`_ts` is the newest stamp received, informational; a `_ledger` value marks the entry's stamp and outcome; unknown `_` keys are ignored); the reply is `{"records": [...], "cursor_next": {...}}` plus `"writer": {...}` with `--with-writer`. It returns turn-journal lines with seq above the cursor for each child (a child the cursor does not know ships its last 64 lines), each child's completion-ledger record when it differs from the one in `_ledger` (unless a journal line carries the same completion), and the `_unowned` records appended after position `n` (all of them when the record at `n` no longer matches `last`, e.g. after a purge), minus the turns the journal itself delivers (same seq, transcript turn and stale flag). So a turn the journal trimmed before the cursor reached it, or never journaled, still crosses from `_unowned`. A journal line that repeats the last committed transcript turn is judged the way the producer's notifier judged it: within its 2 h dedup window (and the same attention class) the notifier dropped it, so it never ships (one daemon pass journals such a repeat for the snapshot edge of a turn it already emitted); past the window it was committed as a stale-signal turn (issue #2184) and ships keyed on its own time. At the journal's trim boundary the last commit is read from the remote's `_unowned` records. A top-level conductor's journal (no parent, or itself as parent, and a `conductor-` title) never ships, because its producer suppresses those turns (`self_conductor`) and the full export never carries them; a child whose parent is in this host's own registry never ships either (journal lines, completion-ledger entry and `_unowned` records alike): it belongs to that local parent, which holds its records in its own inbox. Only children whose parent this host cannot resolve (the conductor on the other machine) cross. Both kinds of skipped journal still enter `cursor_next` by seq, so a session later parented under the cross-host conductor ships only its new turns. A parentless session without a conductor title is an orphan and its turns do ship. The full export (no `--after`) is unchanged and still ships every inbox. Only the profiles named by the records an export considers are opened, so an old `_unowned` record of a deleted profile does not recreate its store. Journals and ledger entries untouched for 14 days, and records older than that, are neither shipped nor named in `cursor_next`. Without `--after` the output stays the bare JSON array. `cursor` lists the saved cursors (`remote`, `parent`, `updated_at`, `cursor`); text mode prints one line per cursor and one per child seq (a `_legacy` cursor prints as a legacy remote).

## Codex Hook Commands

```bash
agent-deck codex-hooks install
agent-deck codex-hooks status
agent-deck codex-hooks uninstall
```

Codex turn-level status uses its notify hook. Install it once per Codex home using
the explicit creation flag or the manual command. CLI `add`
and `launch` with `--install-codex-hooks` install it into the session's resolved Codex home only when `notify`
is absent. For remote hosts, run the flagged command on the owning host. Existing notify
settings are never replaced; SSH-wrapper and sandbox sessions are skipped. Explicit
requests report skipped or already-installed outcomes on stderr.
Installation errors warn on stderr without failing creation. For other creation
paths and existing sessions, install it manually; if `CODEX_HOME` is set, use the
same environment for installation and Codex sessions. Installation is explicit and persists independently of session creation, even if
a later launch step fails. Ordinary creation does not reinstall a removed hook.
Custom commands whose Codex home cannot be determined require manual installation.

## tmux Hook Commands

```bash
agent-deck tmux-hooks status      # absent, agent-deck's, or foreign
agent-deck tmux-hooks install     # install or refresh (every session start does this too)
agent-deck tmux-hooks uninstall   # remove, only if the slot holds agent-deck's hook
```

The window policy hook (`after-new-window[2259]`, see the config reference under `[tmux.options]`) lives on the tmux server named by `[tmux].socket_name` (else the default server) and persists after agent-deck exits. `uninstall` never touches a foreign entry at that index.
## pi Hook Commands

```bash
agent-deck pi-hooks install
agent-deck pi-hooks status
agent-deck pi-hooks uninstall
```

pi turn-level status uses an agent-deck extension installed into pi's global extension directory (`~/.pi/agent/extensions/agent-deck.ts`, or under `PI_CODING_AGENT_DIR` when set). It forwards `session_start`, `turn_start`, `turn_end` and `session_shutdown`, and sends a `tool_heartbeat` every 45 s while one tool call runs so a long call keeps the session running; restart running pi sessions after installing. `status` reports `INSTALLED`, `OUTDATED` (reinstall to upgrade), `FOREIGN` (a file agent-deck did not write is in the way) or `NOT INSTALLED`. Without it, pi status falls back to pane detection.

## Kimi Hook Commands

```bash
agent-deck kimi-hooks install
agent-deck kimi-hooks status
agent-deck kimi-hooks uninstall
```

Kimi Code lifecycle status uses native entries in `config.toml` under the explicit `[kimi].config_dir`, else `KIMI_CODE_HOME`, else `~/.kimi-code`. Installation preserves existing settings and unrelated hooks and is idempotent. The TUI asks once before modifying this file; declining performs no write and is remembered. Uninstall removes only the exact agent-deck-owned commands and durably suppresses the automatic prompt; explicit install is a new opt-in and the repair/upgrade path. Without hooks, Kimi still launches and uses pane-based status.

## DeepSeek Commands

Inspect the DeepSeek Harness (`dsh`) integration. Read-only; every subcommand takes `--json`.

```bash
agent-deck deepseek status              # resolved binary, version, DSH_HOME, profile, resume/fork support
agent-deck deepseek profiles            # profiles under $DSH_HOME/profiles, with their bundle layers
agent-deck deepseek sessions [path]     # dsh sessions recorded for a workspace (default: cwd)
```

The tool is named for the vendor; the binary it launches is `dsh`
(`npm install -g @deepseek-ai/dsh`). Launch a session with
`agent-deck launch -c deepseek`.

`status --json` reports `resume_supported` and `fork_supported` as explicit booleans:
`dsh` has no fork command, and neither shipped profile (`web`, `headless`) accepts a
resume flag, so both are false on a default install. Configure with `[deepseek]`
(`command`, `config_dir` → `DSH_HOME`, `profile`, `patches`, `host`/`port`/
`trusted_hosts`, `resume_flag`, `extra_args`, `env_file`) and give each account its own
harness home with `[profiles.<account>.deepseek].config_dir`.

See [docs/tools/deepseek.md](https://github.com/asheshgoplani/agent-deck/blob/main/docs/tools/deepseek.md) for the full guide.

## Session Resolution

Commands accept:
- **ID:** the full session id
- **Title:** `"My Project"` (the exact title; if none matches, case and a leading emoji marker such as the microphone are ignored)
- **ID prefix:** `abc1` (4+ chars, when only one session has it)
- **Path:** `/path/to/project`
- **Current:** Omit ID in tmux (uses env var)

## Exit Codes

| Code | Meaning |
|------|---------|
| 0 | Success |
| 1 | Error |
| 2 | Not found |

## Stats

`agent-deck stats` is one read-only view of every session in the selected
profile: status and time in it, what it is working on (metadata only, never
prompt text), tokens and estimated cost today and over 7 days, Claude plan
limit % per account, time in each state today, PR links and error kinds,
and an UNSAFE block when a new high host security signal is active. No
network; the status is the live one `agent-deck status` reports (tmux is
only queried, never the stale stored one); unknown usage prints `n/a`,
never `0`. Only `stats
security` probes the host (and writes the signals to `trace.db`).

```bash
agent-deck stats [sessions|costs|status|security|harnesses|errors] [--json|--markdown]
agent-deck stats --tool claude,codex --group work --account acme --status waiting,error --since 24h
agent-deck stats --all --json      # include archived sessions
agent-deck stats collect [--print] # probe, scan links/errors, prune, write <profile>/obs/snapshot.json (0600)
agent-deck stats --fleet [--from DIR] [--json|--markdown]   # every box's snapshot merged; local files only
```

`stats collect` writes a snapshot of numbers and metadata only (never titles,
groups, branches or "working on"), checked against a strict allow-list;
`stats --fleet` merges
this box with `<profile>/obs/fleet/*.json`, marks boxes older than 30 minutes
stale and puts any box's unsafe signal first. Details:
[docs/reference/obs-fleet.md](https://github.com/asheshgoplani/agent-deck/blob/main/docs/reference/obs-fleet.md).

`--json` is the whole `agent-deck.stats/v1` record for every view. Flags and
schema: [docs/reference/stats.md](https://github.com/asheshgoplani/agent-deck/blob/main/docs/reference/stats.md); what each
harness reports: [docs/guide/observability.md](https://github.com/asheshgoplani/agent-deck/blob/main/docs/guide/observability.md).

## Costs

Cost commands use the selected profile (`-p <name>`) and its stored, priced cost events.

```bash
agent-deck costs sync [--days N]
agent-deck costs summary [--json]
agent-deck costs projects [--days N] [--limit N] [--json]
agent-deck costs accounts [--days N] [--limit N] [--json]
agent-deck costs recompute [--dry-run]
agent-deck costs daily --json [--days N]
agent-deck costs sessions --json [--limit N] [--period today|7d|30d|all]
agent-deck costs models --json [--period today|7d|30d|all]
agent-deck costs groups --json [--period today|7d|30d|all]
agent-deck costs budgets --json
```

The five dashboard commands require `--json`. Success exits 0 with JSON on stdout;
invalid flags, unavailable storage, or query errors exit nonzero with a message on stderr.
Each accepts `--help` without opening storage.

| Command | JSON response |
| --- | --- |
| `daily` | `[{"date":"YYYY-MM-DD","cost_usd":1.23}]`; `--days` defaults to 30, range 1 through 365. Matches the web UTC range from N days ago through today. Days with no events are absent. |
| `sessions` | `[{"session_id","title","group","cost_usd","events","input_tokens","output_tokens","cache_read","cache_write","model"}]`; descending cost, stable session ID tie order. Default limit 100, range 1 through 500. Default period `all`; `today`, `week`, and `month` retain the same windows as `summary`. Model is the highest-cost model within the chosen period, ties resolved by model name. |
| `models` | `{"<model>":cost_usd}` for the selected period. |
| `groups` | `[{"group","cost_usd","events","sessions"}]`, sorted by group, empty group displayed as `(ungrouped)`. Mirrors the web's top 1000 sessions. |
| `budgets` | Optional `daily`, `weekly`, `monthly`, `groups.<name>`, `sessions.<id>` objects, each with `used_usd` and `limit_usd`. Only positive configured limits appear; no limits yields `{}`. |

`costs sync` reads the Claude transcripts of every config dir on the machine
(`~/.claude`, `~/.claude-<slot>`, configured account slots; subagent and workflow
agent transcripts included) changed in the last `--days` days (default 30, `0` = all)
and stores input, output, cache read and cache write tokens once per API message,
with its model, session, project (record `cwd`) and account (config dir slot). It
only reads transcripts. `costs projects` and `costs accounts` print tokens per project
or account for the last `--days` days (default 7, `0` = all) and an estimated cost at
API list prices; tokens of models with no known price are counted as `unpriced_tokens`,
never as $0. `--json` rows: `key`, `input_tokens`, `output_tokens`, `cache_read_tokens`,
`cache_write_tokens`, `total_tokens`, `input_output_cache_write_tokens`, `messages`,
`sessions`, `estimated_cost_microdollars`, `unpriced_tokens`, and for accounts `limits`
(5h/7d use, when `agent-deck limits` is on).

Sessions, models and groups accept `--period today|7d|30d|all` (default `all`),
with `week` and `month` also retained for calendar windows. `7d` and `30d`
are rolling windows from the current instant, inclusive at the cutoff, shared
with the web endpoints through their `period` query parameter. Today retains
the existing summary day boundary. Group ranking uses the selected period
before applying the existing top-1000-session cap.

Budgets read `[costs.budgets]`, `[costs.budgets.groups.<name>]` (`daily_limit`),
and `[costs.budgets.sessions.<id>]` (`total_limit`). Global and group budget windows
use `[costs] timezone` (default `Local`), matching BudgetChecker; sessions use lifetime totals.
Group membership uses the current exact group path. Prices come from stored events,
just as on the web; use `costs recompute` explicitly to apply changed pricing overrides.

Budgets are display-only unless `[costs.budgets] enforce = true`. With enforce on, a
limit that applies to the target (its session limit, its group's daily limit, or a daily,
weekly or monthly global limit) gates agent-initiated sends and wakes: `session send` (and so goal nudges, conductor heartbeats, inbox wakes, `--queue`, the
queued send worker and `session queue release`), `launch -m`, `session start -m`, the
"continue" an MCP `--restart` types, and the TUI's own conductor-pane deliveries (the
heartbeat after a clear-on-compact, watcher health alerts). When one is spent the send is refused before anything is queued or typed:
exit 1, `Error: budget exceeded: <limit> ($used of $limit); nothing was sent to '<title>'`,
under `--json` `code: "BUDGET_EXCEEDED"`, `delivery: "budget_exceeded"`, `budget_reason`,
`used_usd`, `limit_usd`, `resets_at` (when a daily, weekly or monthly window starts over;
absent for a session lifetime limit), and a `session.budget_exceeded` frame on the events
bus (`reason`, `used_usd`, `limit_usd`, `via`). A queued send or a `session queue release`
whose target went over budget while it waited fails untyped with reason
`budget exceeded: ...`; `launch -m` creates nothing; an MCP restart still restarts but
does not type "continue". At 80% of a limit the send goes through with a stderr note.

Messages a person starts are never blocked: the chat bridges (Telegram, Slack, Discord,
Mattermost) and the web Command Center send with `--ignore-budget`, which `session send`
(also with `--queue`), `session start -m` and `launch -m` accept. `--draft` only pre-fills
and is not checked. A group limit sums the sessions whose group path equals the key
exactly; a subgroup needs its own `[costs.budgets.groups.<path>]` entry. With cost tracking
off, enforce off or no limit set, sends are unchanged and the cost store is not opened. A
failed budget query warns and sends.

Tracking defaults on. Set `[costs] enabled = false` globally or
`[profiles.<name>.costs] enabled = false` for a profile. Explicit profile values override
the global value. Disabled cost commands exit nonzero with exactly
`cost tracking is off in this profile` on stderr. Existing historical events are retained.

The Dashboard Today tile must keep using `cost_today_microdollars` from
`costs summary --json`; never sum the all-time session table for Today.
