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
  session started. A pid reused by another process never matches.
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
  server gets only `CLAUDE_PROJECT_DIR`.

The decision:

- **Another agent's hook (dropped whole).** Two or more agent processes are on
  the path: for example a `claude -p` or an interactive Claude started inside
  the session's Claude. A Codex or Cursor payload fired with an agent process
  on its path counts too. The hook writes no status, no comms spool line, no
  inbox or ledger drain and no turn-origin change.
- **The session's own Claude (owner).** All of these hold:
  - exactly one agent process is on the path, and it is the one the hook's
    `CLAUDE_PID` names;
  - it ran the hook command as a hook;
  - it is the launch receipt's process, verified live by pid and start time,
    with the pane's root process on the path.

  It does not matter how the hook command is launched: any shell, `env -S`, or
  an npx, bun or node shim. Only an owner hook drains the inbox and the comms
  ledger, or changes the turn origin.
- **Unknown.** Any evidence is missing or unreadable. Examples: a Claude too old
  to set `CLAUDE_PID`; no live launch receipt (a platform without process start
  times, or a spawn whose receipt could not be verified); a receipt whose
  process is gone;
  a record without `procStart` on the path; a process environment that cannot
  be read; no `/proc`. An unknown hook still writes its status, but it:
  - drains nothing; the records stay queued for the owner's next proven hook;
  - never changes the turn origin;
  - never gets Agent Deck's permission `allow`, so Claude's own prompt decides.

A `CLAUDE_PID` that the pane's root process itself was started with came from
outside the pane: for example, a tmux server started from a Claude's shell
passes its environment to every pane. It names no agent and is ignored.

`/clear`, `/resume`, a Claude update or a restart can change the session id.
They do not change who fired the hook, so the session's own Claude drains on its
first prompt after any of them. A restart through Agent Deck writes a new
receipt.

The turn origin (standing orders, heartbeats) decides whether a permission
prompt is denied as unattended. Only the owner sets or clears it. It keeps the
session id of the prompt that set it. A SessionStart, which runs
asynchronously, clears only an origin left by another session. It never clears
the origin of the turn it raced.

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
The existing two-minute hook fast path and completed-turn hook-lag correction are
unchanged. On a skipped publication, the existing pane fallback still applies
when the hook ages out. Codex and Gemini event mappings are unchanged.
