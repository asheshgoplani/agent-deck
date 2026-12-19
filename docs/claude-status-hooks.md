# Claude status hooks

Claude can start a tool turn after a task notification or a blocked Stop without
emitting UserPromptSubmit. Agent Deck subscribes to PreToolUse so those tool turns
report running in session show, list, and Recall live status frames.

## Normal inbox delivery at Stop

When an urgent inbox message is pending at a turn boundary, Agent Deck's
synchronous Stop hook intentionally returns `decision: "block"` with the messages
in its `reason`. This continues the turn so Claude can handle them. For a parent
that reads the session inbox, the reason starts with:

```text
New session messages (normal inbox delivery; continue this turn to handle each):
```

A parent enrolled in the comms ledger gets its Stop block from the ledger path
instead, and that reason starts with `[agent-deck msg] N record(s) arrived while
you were busy (urgent first; ...; act on each):`. Both are normal delivery.

Each record retains its own sender, priority, status, and text; a reply or waiting
update does not mean a child finished. Genuine finished records retain their
completion status and summary.

Some Claude Code versions show a blocked Stop under an outer "Stop hook error"
label even when the hook ran successfully and the block is an intentional
continuation, not a failed hook process, crash, or timeout. The heading explains
the reason, but it does not change Claude's outer label. See
[#3053](https://github.com/asheshgoplani/agent-deck/issues/3053).

Disabling the Stop hook sacrifices this turn-boundary delivery. Making it
asynchronous causes Claude to ignore its decision and reason. Agent Deck keeps
the synchronous blocking contract and the consecutive-block guard: at most three
blocks in a row, then pending records remain queued for another delivery path.
Any Stop with `stop_hook_active=false` resets the budget. A queue holding only
info-tier records never blocks; those records wait for the parent's next turn.

## Only the session's own Claude drains its inbox

A headless `claude -p` run inside a session's pane (from a Bash tool call, a
plugin or a hook) inherits `AGENTDECK_INSTANCE_ID` and fires the same hooks
([#3617](https://github.com/asheshgoplani/agent-deck/issues/3617)). The hook
handler decides once, early, who fired each hook, by one structural rule. It
counts the **agent processes** on the path from the hook up to the pane's root
process. It never uses process names, and never uses the hook payload alone.

What marks a process:

- **The instance's own agent** is what Agent Deck launched for it. At spawn,
  Agent Deck writes an ownership receipt. The receipt names the pane's initial
  process by pid and start time, plus the processes attributed to it while the
  session started. A pid reused by another process never matches. Nothing is
  added to the receipt after the session started: a Claude restarted by hand
  in the pane's shell (or in the shell an exit-to-shell session leaves) is
  not the launched agent, so its hooks are unknown (see below).
- **An agent process** is marked by what Claude itself exposes:
  - Claude sets `CLAUDE_PID` to its own pid in the environment of every command
    it starts. So a process started with `CLAUDE_PID=<pid>` runs inside that
    Claude, and the hook's own `CLAUDE_PID` names the Claude that ran it.
  - An older Claude that sets no `CLAUDE_PID` is marked by its live session
    record (`<config dir>/sessions/<pid>.json`, tied to the process by pid and
    `procStart`). Each process's record is looked up in the config dir its own
    environment names, as well as `~/.claude*` and the profile's dir.
- **A hook command** is started by Claude with both `CLAUDE_PID` and
  `CLAUDE_PROJECT_DIR`. A Bash tool call gets only `CLAUDE_PID`, and an MCP
  server gets only `CLAUDE_PROJECT_DIR`. An older Claude gives a hook command
  `CLAUDE_PROJECT_DIR` and no `CLAUDE_PID`.

The decision:

- **Another agent's hook (dropped whole).** Two or more agent processes are on
  the path: for example a `claude -p` or an interactive Claude started inside
  the session's Claude. A Codex or Cursor payload fired with an agent process
  on its path counts too. The hook writes no status, no comms spool line, no
  inbox or ledger drain and no turn-origin change.
- **The session's own Claude (owner).** All of these hold:
  - exactly one agent process is on the path, and it is the one the hook's
    `CLAUDE_PID` names. For a Claude too old to set `CLAUDE_PID` (none on the
    hook or below that Claude), it is the one agent on the path, marked by
    its own live record;
  - it ran the hook command as a hook;
  - it is the launch receipt's process, verified live by pid and start time,
    with the pane's root process on the path.

  It does not matter how the hook command is launched: any shell, `env -S`, or
  an npx, bun or node shim. Only an owner hook drains the inbox and the comms
  ledger.
- **Unknown.** Any evidence is missing or unreadable. Examples: a Claude that
  sets no `CLAUDE_PID` and has no live record; no live launch receipt (a
  platform without process start times, or a spawn whose receipt could not be
  verified); a receipt whose process is gone; a Claude more than one process
  below the pane's root that was started after the spawn; a record without
  `procStart` on the path; a process environment that cannot be read; no
  `/proc`. An unknown hook still writes its status. It drains nothing, but the
  wait is visible and nothing is lost:
  - the session's records are kept: the 7-day inbox sweep skips a session
    whose last prompt or Stop hook was deferred;
  - a wake line typed into that session's own pane says the records are
    waiting and names `agent-deck inbox drain --json <id>`, instead of saying
    the details are in the turn's context;
  - `agent-deck session show` and `agent-deck status -v --json` report
    `inbox_deferred_<reason>` with the cure: restart this session through
    Agent Deck (a restart does not cure every reason, for example an older
    Claude with no usable session record, or the `CLAUDE_PROJECT_DIR` case
    below);
  - the deferral ends only when the session's own Claude, proven again, has
    delivered everything that waited. One prompt delivers what fits its
    budget, and a Stop hook installed async delivers nothing, so until the
    inbox is empty the state reads `inbox_deferred_owner_draining` and the
    records stay kept;
  - it may set an unattended turn origin (heartbeat or order) only when none
    is set, never overwrites one, and clears only one it set itself, so the
    unattended guards fail safe;
  - it never gets Agent Deck's permission `allow`, so Claude's own prompt
    decides.

  An unknown hook below the Claude last proven to be the session's own, in
  the session's current launch receipt, while that Claude still runs, is a
  child of a healthy session (for example an older `claude -p` from a Bash
  tool). So is one whose process path has left the pane's process tree (a
  child detached and re-parented to init). It drains nothing, as above, but
  it does not mark the session deferred. Any other unknown hook defers
  visibly: once the proven Claude is gone, and also for a Claude started by
  hand in the pane's shell beside it (the proven one suspended or running in
  the background). The proven Claude stays the session's own.

  The first wake line of a session is typed before any hook of it was
  deferred, so it can still say the details are in the turn's context; the
  wake lines after a deferred prompt or Stop name the drain.

A `CLAUDE_PID` that the pane's root process itself was started with came from
outside the pane: for example, a tmux server started from a Claude's shell
passes its environment to every pane. It names no agent and is ignored. A
`CLAUDE_PROJECT_DIR` the pane's root process was started with is inherited the
same way and is not evidence either way: only a different value, which Claude
set itself, marks a hook command.

`/clear`, `/resume`, a Claude update or a restart can change the session id.
They do not change who fired the hook, so the session's own Claude drains on its
first prompt after any of them. A restart through Agent Deck writes a new
receipt. A Claude restarted by hand directly in the pane's shell is never
added to the receipt: it stays unknown, deferred and visible
(`inbox_deferred_not_the_launched_agent`), and the cure is to restart this
session through Agent Deck. Earlier revisions of this change adopted such a
Claude once the Claude proven before it was gone. That was removed, because a
child of the proven Claude could meet the same condition: a child started in
the first seconds under a pane root that marks nothing, or an orphan the
kernel re-parents to a pane root that is a child subreaper.

The turn origin (standing orders, heartbeats) decides whether a permission
prompt is denied as unattended. It keeps the session id of the prompt that set
it. The owner sets and clears it at will. Any other Claude hook sets it only
when none is set, with a fresh token it also records as its claim, and clears
it only when the origin carries its own session id and its own claim's token:
it can never take over, then clear, an origin the owner or another hook set.
Every set and clear runs under one lock per session (a bounded wait), so that
check and the delete are one step: an origin the owner sets at the same moment
is never the one removed. If the wait runs out, the owner goes on, and another
hook's clear does nothing. A SessionStart, which runs asynchronously, clears
only an origin left by another session, and only for the owner. It never clears
the origin of the turn it raced. One consequence: when the session's own Claude
cannot be proven either (its hooks are unknown too), its unattended prompt does
not replace an origin a child set first, and that child's Stop then clears it.
The permission `allow` is still withheld for unknown hooks, so only the
`orders add` guard is affected.

Known limits of the rule (residuals):

- **A child that marks nothing, started from the session's hook command.** A
  hook script that runs an agent which sets no `CLAUDE_PID` and writes no live
  record (an older bundled `claude -p`, another agent with a Claude-shaped
  payload, or a child that sets its hook's `CLAUDE_PID` to the parent's pid)
  inherits the pair Claude gave the hook command. Nothing the rule can read
  tells it from the session's own hook through a launcher, so it is taken for
  the session's Claude, as on main: it drains, can clear the turn origin and
  gets the DSP `allow`. Started from a Bash tool call, the same child is
  refused.
- **`CLAUDE_PROJECT_DIR` in the pane's environment equal to the project
  dir.** Then a hook command and a Bash tool call look the same, so the
  session's own Claude is unknown (visible, as above) until the tmux server is
  started without it.
- **The session's own MCP server, at any Claude version.** Claude gives its
  MCP servers `CLAUDE_PROJECT_DIR` and no `CLAUDE_PID`, which is what an older
  Claude gives its hook commands. So a hook handler run under the session's
  MCP server is credited to the session's Claude, as on main: one the server
  runs itself, and one of an agent below it that marks nothing (an older
  `claude -p`: no `CLAUDE_PID`, no live record). It drains, can clear the turn
  origin and gets the DSP `allow`. A child agent below the server that marks
  itself (a modern Claude) is still another agent's hook.
- **Ledger segments.** A deferral keeps inbox records from the 7-day sweep;
  the comms ledger's sealed segments still expire on their own 90-day
  retention.
- **If a future Claude sets `CLAUDE_PROJECT_DIR` for Bash tool calls**, the
  Bash-tool refusal above no longer holds.

Closing the first and third (both: a child that marks nothing inherits the
hook pair) needs evidence a child cannot inherit (a per-spawn token), which is
a separate change; the second needs the tmux server started without the leaked
value.

On macOS the walk reads parents and environments through `sysctl`
(`kern.proc.pid`, `kern.procargs2`; same user only). The start-time checks still run `ps`:
`ps -o lstart=` once for each process on the path that has a session record,
and the receipt prober's `ps` for the launch check.

## Upgrade each host and Claude configuration

1. Upgrade the installed Agent Deck binary on the local or remote host. A local
   upgrade does not refresh a remote host's binary or settings.
2. Run `agent-deck hooks install` using that installed binary and the same
   `CLAUDE_CONFIG_DIR` as the Claude session. Repeat for additional configuration
   directories. Inspect `agent-deck hooks status` to verify the installed command.
3. Ensure Claude reloads the changed settings, restarting the Claude session when
   necessary. A process still using a previously loaded async PreToolUse entry
   does not gain this correction until it loads the new entry.

An upgraded notification daemon heals its existing hook installation at startup.
TUI startup also repairs a drifted existing installation. Development binaries do
not silently pin themselves into installed hook commands; explicit installation
uses the stable installed binary when available. Installation and removal preserve
user hooks, including user PreToolUse matchers.

## Ordering and cost

The installed PreToolUse entry is **synchronous**.
It sets `AGENTDECK_PRETOOL_SYNC=1` and runs only the status publication path before
returning. It makes no permission decision. It does not open profile databases,
scan Claude session metadata, reconcile names/cwd, index Recall, or spawn another
process. PostToolUse remains unsubscribed because the model can continue working
between tools.

Publishing before returning prevents a later PermissionRequest, Stop, or
SessionEnd from overtaking the tool's receiver. The handler also records its
receive time before reading input; under the publication lock it rejects an older
PreToolUse when a newer lifecycle event has already written status. Legacy async
PreToolUse commands lack the marker and are ignored, including commands first
scheduled after a newer permission event. Refreshing the installed settings is
therefore required; a receive timestamp alone cannot repair that schedule.

There is one handler process and a small synchronous file write per tool. Lock
contention is limited to 100 ms. If that budget expires, the handler leaves the
existing status intact and exits successfully so the tool can proceed. Filesystem
and process-start latency remain operating-system dependent. Event history stays
bounded to 200 entries. This is not a zero-latency or hard real-time guarantee.

A self-started thinking phase before its first tool has no PreToolUse event and
retains the prior lifecycle status until other evidence is available. Permission
requests still report waiting; Stop reports waiting and SessionEnd reports dead.
A SessionEnd whose reason says the user quit (`prompt_input_exit` for `/exit`,
`logout`) reports exited instead, so the closed pane ends stopped, not error.
`clear` and `resume` report waiting, since the process keeps running at its
prompt. That holds only while the pane is alive: a pane gone after a `/clear` or
`/resume` is judged as after dead (error). Any other reason (`other`, none)
stays dead.
The existing two-minute hook fast path and completed-turn hook-lag correction are
unchanged. On a skipped publication, the existing pane fallback still applies
when the hook ages out. Codex event mappings are unchanged. Gemini and Kimi
SessionEnd payloads go through the same reason mapping (see below).

## Hook status values

`session show --json` reports the last hook status as `hook_status`, with
`hook_status_fresh`. Next to `running` and `waiting` it can be:

- `dead`: the session ended. A closed pane after it reads error.
- `exited`: the user quit (`/exit`, `logout`). The closed pane reads stopped.
  Only an exit from the current launch counts: an exit left over from an
  earlier run does not turn a later crash into stopped. Each Claude launch
  gets a random token, passed to it as `AGENTDECK_LAUNCH_TOKEN` and stored in
  `hooks/<id>.launch` once tmux has started or replaced its pane; the hook
  handler copies it into the record as `launch_token`. An exit whose token is
  not the current one, that has none while the launch has one, or that was
  written before the newest start began, is not a clean exit. A
  session launched by an agent-deck that predates the token reads error after
  `/exit`, as before this change, until its next start.
- A known exit code decides first and is final: a pane kept by
  `remain-on-exit` (sandbox sessions) that exited nonzero reads error, also
  after a `/clear` or `/resume`, whatever the hook says, `/exit` included. A
  nonzero code is kept for the launch in `hooks/<id>.exitcode` (by the status
  pass and by web GET), so it still counts after tmux drops the pane and in
  other processes (web, CLI, fleet). Exit 0 is not kept: it counts only while
  tmux still reports it, and a clean exit is otherwise the launch's own
  `exited` record. A code read from a pane before a restart replaced it
  belongs to the previous launch and never counts for the new one.

Claude runs SessionEnd in the background, so its record can land after the
pane is gone. The record still counts when it lands later (the TUI, the
transition daemon, the CLI and web GET read the hook file), the attach return
never removes it (the keep-or-remove decision is made under the hook
handler's lock), and `fleet recover` waits up to 5 seconds in all for a Claude
session whose end has no record yet before restarting it. A crash with a
record is restarted at once.

The hook file (`hooks/<id>.json` in the agent-deck data directory) keeps a
status that older agent-deck versions already read, plus an optional
`exit_disposition`:

| Meaning | `status` | `exit_disposition` |
|---|---|---|
| user quit (exited) | `waiting` | `exited` |
| `/clear` or `/resume` (waiting while the pane is alive) | `dead` | `conversation_switch` |

An older agent-deck ignores the field and reads the record as before: a closed
pane after a quit reads stopped, and a `/clear` or `/resume` reads dead.

Gemini CLI documents the SessionEnd reasons `exit`, `clear`, `logout`,
`prompt_input_exit` and `other`. Its `/clear` sends SessionEnd `clear` and then
SessionStart `clear` in the same process, so it reads waiting, as for Claude.
Gemini sends `exit` from its exit cleanup, which runs on `/quit` but also after a
fatal error or a signal, so `exit` stays dead on purpose: a Gemini pane closed
with `/quit` still reads error. Kimi Code CLI documents no SessionEnd reason
(its matcher values are `exit` and `archive`), so a Kimi SessionEnd stays dead.
