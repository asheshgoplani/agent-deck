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
handler decides once, early, who fired each hook. It uses the process tree, each
process's name and Claude's own session records (`<config dir>/sessions/<pid>.json`),
never the hook payload alone.

- **The firer.** The hook's nearest ancestor that is not a shell or a plain exec
  wrapper (`sh`, `bash`, `env`, `timeout`, ...): the process that ran the hook
  command. It is a Claude when it is named `claude` or holds a live record.
- **Records from every config dir.** Records are read from the hook's
  `CLAUDE_CONFIG_DIR`, `~/.claude`, every `~/.claude-*` directory and the
  profile's configured Claude dir. A child Claude started under another
  account's config dir still finds its parent's record.
- **A record counts only for its live process.** Its `pid` and `procStart` must
  be those of the process that now holds that pid. A record left behind by a
  crashed Claude, whose pid was later reused, is ignored. So a missing or stale
  record never makes the session's own Claude look foreign: at worst its hook is
  left unproven for a turn.

The decision:

- **Another process, proven.** The firer is a headless Claude (its own live
  record names an `sdk…` entrypoint, such as `claude -p`); or it is a Claude
  with a live Claude record above it, below the pane's tmux server (a Claude
  started inside the session's Claude); or the payload is another agent's shape
  (Codex `turn_id`, Cursor `conversation_id`) fired inside a Claude. The hook is
  dropped whole, like a Claude background worker's hook: no status, no comms
  spool line, no inbox or ledger drain, no turn-origin change.
- **The session's own Claude, proven.** The hook's `session_id` is the
  session's stored `claude_session_id`, and the firer is not inside another
  live Claude. Or the firer is a Claude right below the pane's tmux server (the
  one `$TMUX` names), with no live Claude record above it, while the stored
  conversation does not run in another live Claude process. Only such a hook
  drains the inbox and the comms ledger.
- **Not proven either way.** For example: no session id, no process evidence
  and an id other than the stored one; a firer that is not a Claude, inside the
  session's Claude; or a Codex or Cursor payload under a Claude session. The
  hook does everything else as before, but it consumes nothing. The records stay
  queued for the next proven hook.

`/clear`, `/resume`, a Claude update or a restart can change the session id.
With process evidence (Linux `/proc`, the macOS process table), the pane's own
Claude is recognised at once, so its first prompt drains, with or without a
session record. Without process evidence (the pane's tmux server is not
visible, for example inside a sandbox with its own pid namespace, or on another
OS), nothing is consumed until the daemon rebinds the stored id. Records are
delayed, never lost. Such a hook cannot be told apart from a Claude started
inside the session's Claude in the same sandbox, which is the case this rule
exists for.

The turn origin (standing orders, heartbeats) decides whether a permission
prompt is denied as unattended. It keeps the session id of the prompt that set
it. A hook that is not proven the session's own may set it, but may clear only
its own session's origin. A SessionStart, which runs asynchronously, clears only
an origin left by another session. It never clears the origin of the turn it
raced.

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
