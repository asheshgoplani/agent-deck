# Harness identity injection

Every session agent-deck launches is told, at runtime and in a form the model
can read, that it runs inside agent-deck, what its own session identity is,
and how to use the `agent-deck` CLI from inside. This works in every harness
(`claude`, `codex`, `pi`, `omp`, `gemini`) and, through an environment
variable, in custom `--cmd` sessions too.

## What the session learns

A short block (well under 40 lines) is generated from the session's database
record on every start and restart:

```
# agent-deck session context
You are running inside agent-deck, a terminal session manager for AI coding agents. ...

## This session (snapshot from the agent-deck database at launch)
- session id: 8c211446-1789219548
- title: after-claude
- tool: claude
- group: after
- profile: default
- account: (none)
- parent session id: (none: this is a root session)
- project path: /path/to/project

## agent-deck CLI (flags go BEFORE positional arguments)
- `agent-deck session current --json` — this session's full, current metadata ...
- `agent-deck session send <id-or-title> "message"` — ...
- `agent-deck session output <id-or-title>` — ...
- `agent-deck launch <path> -t "Title" -c claude --message "prompt"` — ...
- `agent-deck session children --json` — ...
- `agent-deck inbox drain --json <id>` — ...
- `agent-deck list --json` — ...

## Completion sentinel
When a task you were given by a parent is fully done, end your final message with exactly one line:
===AGENTDECK_DONE=== status=<ok|fail> summary=<one line>
...

## Working style
Use a dynamic Workflow (fan-out agents) for every set of independent steps; serial only what must be ordered.

This block is at $AGENTDECK_IDENTITY_FILE and is regenerated on every start/restart.
```

The "Working style" line is the fan-out hint. It is on by default for
Claude-family sessions (claude and custom tools wrapping it) and is also
added to the `primer` block, followed there by the same "This block only
adds context ... take precedence over it." line the full block ends with.
Other tools never get it: "dynamic Workflow" is a Claude Code tool.
`[launch] fanout_hint = false` removes it from both levels and leaves the
rest of the block as it was. The skill's worker prompt conventions carry
the same line, and `launch-subagent.sh` appends it only for a claude child
that gets no identity block.

The block is written to `<data-dir>/agent-deck/runtime/identity/<session-id>/identity.md`
(plus a `GEMINI.md` copy for gemini). Its path is exported to the session as
`AGENTDECK_IDENTITY_FILE`. It is a launch-time snapshot; the existing
`AGENTDECK_*` environment variables and `agent-deck session current --json`
remain the machine-readable source of truth and always reflect the database.

To append host-wide owner rules to every session's identity block (at both
`full` and `primer` levels), set `[launch] identity_append_file = "<path>"`
in `config.toml` (must be an absolute path; leading `~/` is expanded, while
relative paths and environment variables are skipped with a one-time warning).
The file is read only from the local host as plain text (control characters
other than newline and tab are stripped; NUL and invalid UTF-8 rejected),
capped at 8 KiB (truncated at a UTF-8 boundary with a note), and a missing or
unreadable file logs a single warning and is skipped without failing the
launch. On inline-budgeted launches (non-Codex SSH and Docker, and local or SSH Codex
with `codex_identity_append = "inline"`), appended text that would exceed
the 8 KiB inline budget is trimmed or omitted with a clear note and warning
so the base identity block is always preserved. Turning identity injection
off (`inject_identity = false`, `context_level = "none"`, or
`--no-identity`) disables it as well.

### Local Codex: appended text stays off the command line

Codex has no file-based way to add developer instructions:
`model_instructions_file` replaces Codex's built-in prompt, `--profile` takes
only a plain profile name from the user's own Codex home, and a hook passed
with `-c` waits for an interactive review. So the identity block reaches a
Codex session as the value of `-c developer_instructions=...`, a command-line
argument. Any user on the host can read a process's arguments (`ps`,
`/proc/<pid>/cmdline`) unless `/proc` is mounted with `hidepid`.

The identity block itself is safe to show there: it is the session record.
The text of `identity_append_file` and of per-session instruction files
(`--instructions-file`) is not. That is why the identity files are written
owner-only (0600) when either is set. `[launch] codex_identity_append` sets
what a local Codex session gets:

- `"pointer"` (the default): the `-c` value holds the identity block, then an
  "Operator instructions" section with one line that tells the model to read
  the identity file (`<data-dir>/agent-deck/runtime/identity/<session-id>/identity.md`,
  absolute path, 0600) before it starts work. That file holds the block,
  the appended text and every readable instruction file, so the 8 KiB inline
  budget does not apply, and `session show`/`session primer` report those
  files as delivered (`ok`). The limits of the files themselves still hold:
  `identity_append_file` is cut at 8 KiB, and an instruction file over 32 KiB
  is only named and reported as `not_delivered`. The cost: the model has to read the file with its
  own tool, which is a weaker guarantee than text in its developer message.
  If the identity file holds nothing beyond the block (the append file is
  unreadable and there are no instruction files), no pointer is added.
- `"inline"`: the appended text and the instruction files ride in the `-c`
  value as before, fitted into the 8 KiB inline budget (see below), and are
  visible in the process list for as long as the session runs. What does not
  fit is left out: `inline` does not guarantee that an instruction file
  arrives, and the report then says `not_delivered`.

This default changes existing setups: from its next start or restart, a local
Codex session with either file reads the text from the identity file itself.
Set `codex_identity_append = "inline"` to go back. An older agent-deck does not
know the setting, so going back to one puts the text on the command line again.

Any other value reads as `"pointer"`. SSH uses a private file by default and sandboxed Codex always uses one.
Setting `codex_identity_append = "inline"` allows an interactive SSH login but makes the text visible in the other computer’s process list. Before
launch, a separate `ssh -T -o BatchMode=yes` or `docker exec -i` invocation streams the
block over standard input. The destination writes a private temporary file,
checks its byte count and atomically replaces the file (0600 in a 0700 directory).
SSH uses `~/.local/share/agent-deck/identity/<session-id>/identity.md`.
Docker uses `/tmp/agent-deck-identity-<session-id>/identity.md` on its tmpfs. The interactive launch keeps its own terminal. The
developer message points to `$AGENTDECK_IDENTITY_FILE`. The model must
read it. A failed transfer stops launch, including a sandbox fork. The
destination needs Bash. Private SSH transfer requires non-interactive authentication and a writable remote home.
Without `identity_append_file` and instruction files, the setting changes
nothing.

Keep secrets (tokens, passwords, keys) out of this file. Non-Codex SSH and sandboxed
launches carry the appended text in their launch command, and so does a local or SSH
Codex session with `codex_identity_append = "inline"`. The text is then
visible to other local users in `ps` and `/proc/<pid>/cmdline` for as long as
the session runs, on a multi-user host whose `/proc` is not mounted with
`hidepid`. The owner-only (0600) mode of the identity files does not cover
that copy. The same applies to per-session instruction files (below), and to
a `developer_instructions` value in your own Codex config: Agent Deck places
it in front of the identity block in every local or sandboxed `-c` value.

Nothing is ever written into the project directory: no `AGENTS.md`,
`CLAUDE.md` or `GEMINI.md` is created or edited there.

## Mechanism per harness

| Tool | How the block reaches the model | Restart / resume | Not covered |
|------|-------------------------------|------------------|-------------|
| `claude` | `--append-system-prompt-file <file>` (Claude's own prompt is kept) | yes, incl. `--resume` and forks | custom `[claude].command` wrappers, `claude <subcommand>` passthrough: env var only |
| `codex` | `-c developer_instructions="<block>"`, the block inlined as a TOML basic string (lossless for any title/path); a `developer_instructions` you configured in that launch's `CODEX_HOME/config.toml` is placed first so it is never replaced. `model_instructions_file` would replace the base prompt and is not used. With `identity_append_file` or instruction files, a local session's value points at the 0600 identity file instead of carrying their text (`[launch] codex_identity_append`, above) | yes, incl. `resume`. The first launch of a `fork` gets the block only when the session has instruction files; otherwise (also with only `identity_append_file` set) from its next restart | custom codex commands (`-c "codex --flag"`): env var only |
| `pi` | `--append-system-prompt <file>` | yes, incl. `session fork` | |
| `omp` | `--append-system-prompt <file>` (Oh My Pi, same shape as `pi`; see `docs/cli-reference.md` in the [oh-my-pi repo](https://github.com/can1357/oh-my-pi)) | yes, incl. `session fork` | |
| `gemini` | `--include-directories <dir>` with `GEMINI.md` inside, loaded as project memory next to the project's own | yes, incl. `--resume` | see folder trust below |
| `opencode` | `OPENCODE_CONFIG_CONTENT={"instructions":["<file>"]}`: opencode merges this config layer into yours and unions every layer's `instructions`, so your own `opencode.json` instructions stay | yes | an `OPENCODE_CONFIG_CONTENT` you already export is left alone (it holds one JSON value) and the session gets the env var only; with an opencode 2 shared service that was started elsewhere, that service's config applies |
| `copilot` | `COPILOT_CUSTOM_INSTRUCTIONS_DIRS` gains `<session dir>/copilot`, which holds the block as `AGENTS.md`; appended with a comma to any value you set | yes | |
| custom `--cmd`, cursor, crush, hermes, deepseek | `AGENTDECK_IDENTITY_FILE` in the environment | yes | no prompt injection; the command decides whether to read the file. hermes' only knob (`HERMES_EPHEMERAL_SYSTEM_PROMPT`) replaces your `agent.system_prompt`, cursor-agent only takes a local plugin dir (`--plugin-dir`) that team policy can block, and crush has no additive option, so none is used |
| plain shell session (`shell`, no command) | `AGENTDECK_IDENTITY_FILE` exported into the pane shell by one line typed at start, together with `AGENTDECK_INSTANCE_ID`, `AGENTDECK_PROFILE`, `AGENTDECK_TOOL` and `AGENTDECK_TITLE` (the pane shell was already running when tmux's session environment was set, so an export is the only way to reach it) | yes | the line is visible in the pane; it is space-prefixed so a history that ignores such lines skips it |

For local Codex sessions, Agent Deck merges the effective
`developer_instructions` (including a trusted project's `.codex/config.toml`)
with the identity block. Agent Deck budgets 13 KiB for the quoted launch
command, wrappers, working directory, tmux session name (doubled when
`remain-on-exit` is on) and `-e` launch environment, leaving room for fixed
tmux options. When the command exceeds that budget, it writes the override to
a private 0600 file under `runtime/launch-env`. After environment setup, the
pane switches off shell tracing, reads the file as data and passes the full
value to Codex as one `-c` argument. With fish, csh or tcsh as the launch
shell, the login shell runs its startup files first and then hands off to
Bash to run environment setup (`[shell].env_files` and `[shell].init_script`
are bash syntax, as when `launch_shell` is off), the read and Codex together.
A failed write, a failed read or an empty file stops the launch with a
diagnostic. The file is reusable for restarts. Superseded files are pruned
after a grace period, and session deletion removes them immediately.

SSH (`--ssh`) and Docker-sandboxed sessions get the block too. Their
harness runs where the controller's file is not visible, so the launch
command carries the block itself except for Codex with operator files,
which uses the private transfer above.

- claude, pi and omp get it as inline text, `--append-system-prompt "<block>"`
  (decoded by the remote/container shell from a single-line, shell-quoted
  `printf '%b'` argument, so quotes, backticks, `$()`, newlines and unicode
  in titles stay literal);
- codex gets the same inline `-c developer_instructions=...` override as a
  local session. Over SSH, the remote's own codex config is not readable from
  the controller, so a `developer_instructions` set in the remote's
  `config.toml` is not merged and is overridden for that spawn (use
  `--no-identity` for such a session). A sandbox mounts this host's codex
  home, so it merges as a local spawn does;
- for inline launches, the same command writes the file where the
  harness runs, atomically (temp file + `mv`), to
  `$XDG_RUNTIME_DIR/agent-deck/identity/<session-id>/identity.md` (falling
  back to `~/.local/share/agent-deck/identity/<session-id>/`, directory mode 0700, never the project
  dir) and exports `AGENTDECK_IDENTITY_FILE` to it, so env-only tools get a
  path that exists there. If that write fails the variable is left unset and
  the launch goes on; the inline flags do not depend on it;
- the whole SSH payload runs under `bash -c` on the remote (it already did
  when an account or wrapper was set), so a fish or csh login shell there
  works; the remote needs `bash`. Known limit: a remote with only `sh`
  (Alpine, busybox images) cannot start SSH sessions this way; install bash
  there;
- the identity payload of an SSH/sandboxed launch is capped at 8 KB so the
  pane command stays under tmux's ~16 KB limit: above it codex drops its
  `-c` override first (the file and `AGENTDECK_IDENTITY_FILE` stay), and a
  block too big to carry at all (dozens of attached skills, say) is not
  injected on that spawn; agent-deck logs `identity_remote_block_too_large` /
  `identity_codex_override_too_large`;
- gemini stays env-only over SSH and in a sandbox: its folder-trust state
  there cannot be checked from the controller, and an untrusted
  `--include-directories` dialog would swallow the first message.

A session created on a remote through `remote <name> add` or the TUI dialog
is spawned by that remote's own agent-deck, so it gets the block like a local
session there: the file is written on the remote, and `$AGENTDECK_IDENTITY_FILE`
in the session is a path on that host.

A session switched to another harness (`session switch-harness`, #2237) is a
new instance in the new harness; its launch command carries the new
session's own identity block through that harness's flag, while the journaled
launch plan stays unchanged.

The block ends with a deference clause: instructions from the operator, from
project or conductor files (`CLAUDE.md`, `AGENTS.md`, `GEMINI.md`) and from
the task prompt take precedence. Nothing existing is replaced: claude gets an
appended prompt (never `--system-prompt`), codex keeps its built-in
instructions and any configured `developer_instructions`, pi appends, and
gemini loads the block next to the project's own context files. Record
fields are rendered on one line each (control characters collapsed), so the
block stays under 40 lines whatever a title contains.

### Gemini and folder trust

Gemini CLI's folder trust (on by default) asks "Do you trust the following
folders being added to this workspace?" for any `--include-directories` path
that no rule in `~/.gemini/trustedFolders.json` covers. That dialog swallows
the initial message `agent-deck launch -m` types, so agent-deck only passes
the flag when it can establish that no dialog will appear:

- folder trust is disabled (`security.folderTrust.enabled = false` in gemini's
  `settings.json`), or
- a `TRUST_FOLDER` (or covering `TRUST_PARENT`) rule exists for the identity
  root, `<data-dir>/agent-deck/runtime/identity`.

Otherwise the gemini session starts without the flag, gets only
`AGENTDECK_IDENTITY_FILE`, and the pane prints a one-line hint naming the rule
to add. To enable it once for all gemini sessions, add the identity root to
`~/.gemini/trustedFolders.json` (`GEMINI_CLI_HOME` and
`GEMINI_CLI_TRUSTED_FOLDERS_PATH` are honoured the way gemini honours them):

```json
{
  "/Users/you/.local/share/agent-deck/runtime/identity": "TRUST_FOLDER"
}
```

The directory only ever contains the identity block for that one session.

## Turning it off

```toml
# config.toml (global)
[launch]
inject_identity = false
```

```bash
# per session, persisted so restarts honour it
agent-deck add --no-identity -t "Plain" -c codex .
agent-deck launch --no-identity . -c claude -m "..."
```

The TUI New Session dialog has no row for this in this release; use the CLI
flag or the config key.

## Context levels (issue #2260)

`inject_identity = false` is an all-or-nothing switch. Context levels give
three sizes of the same block instead of just on/off:

| Level | What is written |
|-------|------------------|
| `none` | nothing — no file, no harness flag (same as `inject_identity = false` / `--no-identity`) |
| `primer` | a short block: session id, title, tool and parent only, no CLI reference or skills list |
| `full` | the block shown above (session record + CLI reference + skills + completion sentinel) — the only behaviour that existed before this issue, and the default |

Precedence is **global < group < session**: the nearest, most specific
setting wins.

```toml
# config.toml — global default
[launch]
context_level = "primer"   # none | primer | full

# per group, walks ancestor groups like other [groups."<path>"] overrides
[groups."conductor/workers"]
context_level = "full"
```

```bash
# per session, persisted; restart required (baked into the spawn command)
agent-deck session set <id> context-level primer
agent-deck session set <id> context-level ""       # clear: inherit group/global
```

The legacy `--no-identity` per-session opt-out keeps meaning `none` and
keeps winning over a positive `context_level` at any layer (backward
compatibility for an operator who set it before this issue existed). The
legacy *global* `inject_identity = false`, however, is just the global
layer's value: a group or session `context_level` overrides it, the same as
any other global < group < session precedence.

### Inspecting what a session actually gets

`agent-deck session primer [id]` resolves the level for a session (or the
current one, auto-detected, if `id` is omitted) and prints exactly the text
that session's harness receives — or would receive on its next
start/restart — plus which layer decided the level:

```
$ agent-deck session primer my-project
Session:       my-project (8c211446-1789219548)
Context level: primer
Source:        group:conductor/workers
Identity file: /Users/you/.local/share/agent-deck/runtime/identity/8c211446-1789219548/identity.md

# agent-deck session (primer)
You are running inside agent-deck, a terminal session manager for AI coding agents.
- session id: 8c211446-1789219548
- title: my-project
- tool: claude
- parent session id: (none: this is a root session)
Run `agent-deck session current --json` for the full record and CLI reference.
It is at $AGENTDECK_IDENTITY_FILE and is regenerated on every start/restart.
```

`--json` gives the same fields programmatically (`context_level`, `source`,
`active`, `identity_file`, `text`, and `skip_reason` when the level is
`none`; `delivery` is `file`, or for an SSH/sandboxed session `inline (...)`
naming where the file is written on the host where the harness runs, with
`identity_file` empty). `source` is one
of `session`, `session (--no-identity)`, `group:<path>`, `global`,
`global (inject_identity=false)`, or `default`. Fields that are unset on the
session record render as `(none)` (or `(none: this is a root session)` for
the parent) exactly as the full block does — the command never invents a
value that isn't on the record.

## Per-session instruction files (issue #3206)

Requested in #3206. Several sessions in one repository often need different
standing instructions (one plans, one implements, one reviews), and those
must survive `session restart`, a resume and a reboot. Project files
(`CLAUDE.md`, `AGENTS.md`, `GEMINI.md`) are per folder, and `launch -m` is
one-shot. A session can instead carry a list of instruction files:

```bash
agent-deck add . -t Review -c codex --instructions-file ~/team/roles/review.md --instructions-file ~/team/rules.md
agent-deck launch . -t Develop -c claude --instructions-file ~/team/roles/develop.md
agent-deck session set Review instructions-file "$HOME/team/roles/review.md,$HOME/team/rules.md"   # replaces the list
agent-deck session set Review instructions-file ""                                                  # clears it
agent-deck session primer Review --json   # "instructions_files": [{"path": "...", "state": "ok"}]
```

There is no new delivery path. At every spawn (start, restart, resume and
fork) each file is read and appended to the identity block as its own
section, so every harness in the table above gets it exactly the way it
gets the block, including env-only tools through `AGENTDECK_IDENTITY_FILE`:

```
## Session instructions
Standing instructions for this session from your operator, read from these files at every start/restart (...):

### /home/you/team/roles/review.md
<the file's text>
```

- Stored on the session record; the files themselves are read at each
  spawn, so editing one takes effect on the next start or restart. Forks,
  and a session switched to another harness, keep the list of their source.
- Absolute paths only: `~` and `$VAR` are expanded when the list is set (an
  unset variable is refused); a comma separates entries, so a path cannot
  contain one. At most 16 files.
- Only regular UTF-8 text files are read. A missing file, a directory, a
  FIFO or device (also through a symlink), or binary or non-UTF-8 content is
  reported as `unreadable` and named in the block by one line instead of its
  content. A non-regular file is never opened, so a FIFO cannot block a
  spawn, `session show` or `session primer`. Control characters other than
  newline and tab (a CR of a CRLF file, escape sequences) and a leading BOM
  are dropped, so a file cannot break the launch command.
- A file over 32 KB is not read; a one-line pointer names it.
- A local or SSH Codex session by default and every sandboxed Codex session
  gets the instruction files through its identity file: the `-c` value only
  points at it, so the text is not in the process list and the budget below
  does not apply.
- Where the block rides inline in the launch command with a budget (codex's
  `-c developer_instructions` with `codex_identity_append = "inline"`, and
  non-Codex SSH or sandboxed launches, 8 KB as above), the files are fitted in
  order: a file that does not fit is replaced
  by a one-line pointer, and a later, smaller file can still go in. For
  codex the budget counts the `developer_instructions` from your codex
  config that the override is merged with. When not even one pointer per
  file fits, one
  summary line names every file instead. When the block and your configured
  `developer_instructions` already fill the budget, the override stays
  exactly as without instruction files (so a session that started before
  still starts), and `session show`/`session primer` report each file as
  `not_delivered` with the reason. A local codex session's identity file
  keeps every file up to the 32 KB limit in full. With instruction files
  the identity files are written owner-only (0600), so a private instruction
  file's text is never more readable in its copy. That does not cover the launch command: the
  text inlined for a local or SSH codex session (and for a non-Codex SSH or sandboxed
  launch) is visible to other local users in `ps` and `/proc/<pid>/cmdline`
  on a multi-user host without `hidepid`, so keep secrets out of instruction
  files. For other tools over SSH and in a
  sandbox the controller's path does not exist where the harness runs, so
  the content travels inline within that budget and the pointer says the
  file is on the agent-deck host.
- Context level `none`, `--no-identity` and `inject_identity = false`
  suppress the section with the rest of the block. `primer` and `full` both
  carry it.
- `session show --json` and `session primer` list each file with its state:
  `ok`, `unreadable`, or `not_delivered` (over the cap or the budget, or
  context level `none`), with a `reason`. `add|launch -capabilities --json`
  marks `instructions-file` as `"repeatable": true`, so a script can detect a
  build that has it.
- Without instruction files nothing changes: the block, the codex override
  and the SSH/sandbox launch are byte-identical to a build without this
  feature (pinned by `internal/session/identity_golden_test.go`).

Instruction files are set per session only; a group or global default may
follow later.

## Verifying

Inside any session: `echo $AGENTDECK_IDENTITY_FILE`, `cat` it, or run
`agent-deck session current --json`. From outside, the flag is visible on the
pane's start command (`tmux display-message -p '#{pane_start_command}'`), or
run `agent-deck session primer <id>` to see the resolved level and text
without attaching.
