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
