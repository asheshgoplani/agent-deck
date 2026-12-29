# Session-to-Session Communication

How sessions message each other, collect child results, and what each channel guarantees.

**Use when:** a session needs to message another session, a parent needs to collect child
results, anyone asks "how do I notify the conductor", "did my child finish", "how do I read
another session's answer", or a send seems to have vanished. Every command below was
verified against the installed binary (v1.16.11-rc.2). From any non-interactive shell
(cron, systemd, hooks) always pass `-p <profile>` explicitly, or session resolution
silently uses the default profile and the target is "not found".

## The channel map

| Channel | Direction | Command | Guarantee |
|---|---|---|---|
| **send** | any → any live session | `session send <id> "msg"` | Best-effort keystrokes into the pane (or, opt-in, Claude's own messaging socket). `--json` carries a stable 3-way `confirmation` field (`confirmed`/`unknown`/`failed`) — read that, not the finer-grained `delivery` diagnostic. Since 1.16.17 a plain `--json` send (no `--wait`/`--stream`/`--no-wait`/`--draft`/`--defer-if-busy`) returns at once with `send_id`, `verdict:"queued"`, `delivery:"queued"` and `confirmation:"unknown"`; a background worker types it (into a busy Claude immediately, other harnesses when idle) and `session send-status <send_id> --json` reports the verdict `delivered`/`queued`/`unknown` as evidence arrives, plus the record `state` (`queued`/`typing`/`typed`/`uncertain`/`submitted`/`landed`/`failed`/`cancelled`): only `landed` (with `landed_row_id`) proves the text is in the transcript, and `settled: true` marks an outcome that could not be proven. A queued send (plain `--json`, or `--queue`) is a durable record on disk: it is never dropped silently, and a failure reaches a sender session's inbox. The other modes (`--wait`/`--no-wait`/`--draft`/`--defer-if-busy`) are NOT durable: if the send fails or the sender dies, the message is gone. Claude-to-Claude and Claude-to-Codex messages carry `[agent-deck from:<your id>]`; an urgent reply reaches an idle Claude sender through its inbox. Codex tagging requires a verified Claude pane. Replies require a matching local rollout turn and notify payload. Pi-to-Pi and Pi-to-Claude messages carry the same source ID; the receiver reads the sender's `tool` from `agent-deck session show <sender-id> --json` and replies explicitly with `agent-deck session send <sender-id> "answer"`, because source attribution does not promise automatic Pi reply delivery. `--no-tag` / `[send] tag_sends = false` opts out; slash commands, Pi `!`/`!!` commands, drafts and heartbeats stay unchanged. |
| **output** | read a session's last reply | `session output <id> -q` | Read-only transcript snapshot; non-consuming; `--pane` returns the tmux pane capture instead. Default text is ANSI-stripped and capped at `--max-tokens` (default 25000) with the full output kept on disk; `--json`/`-q`/`--copy` carry the full source. |
| **children** | parent reads its child fleet | `session children --json`, `--follow [--until-done]` | Read-only; merges live status with the completion ledger; explicitly does NOT clear the inbox. |
| **wait** | anyone waits on any session's result (parent or not) | `session wait <id>... [--since now\|any\|<rfc3339>] [--timeout 1h] [--json]` | Reads the done line from the completion ledger, never from the pane (works on the alternate screen); exit 0 all ok, 4 a `status=fail`, 5 ended (error/stopped/removed for 10s) first, 6 timeout. `session show --json` has the same `done_status`/`done_summary`/`done_at`. |
| **inbox drain** | child completions → parent | `inbox drain self --json` | THE durable channel (records are tiered `urgent`/`info` and carry the child's new `text`, so act on the record instead of re-reading the child; only `urgent` wakes an idle parent, see `[inbox]` in config-reference): fsync'd append + WAL, at-least-once delivery with exactly-once effects (turn-fingerprint dedup), survives crashes and restarts. Only a running notify-daemon writes these records: with none, `inbox drain` warns `no notify-daemon running` and an empty drain proves nothing (`inbox writer-status` checks). Last-wins PER CHILD: intermediate events are dropped by design. Single-profile only. Draining consumes. |
| **transition events** | daemon → parent's inbox | automatic (requires `parent_session_id`) | Only `running → waiting/error/idle` edges fire, plus an idle child's death (`waiting → error` with its pane gone past a grace period), reported once as urgent; deduped (90s + 2h windows); sessions with no parent link are WARN-logged once and DROPPED. |
| **[DONE] sentinel** | worker asserts completion | worker prints `===AGENTDECK_DONE=== status=ok summary=...` as its own line (a quoted or backticked marker does not count) | Idempotent per distinct completion; the only trustworthy "finished" signal (see [Completion sentinel](sub-agents.md#completion-sentinel-trustworthy-worker-finished-signal-1186)). |
| **heartbeat** | bridge → conductor | bridge-driven `send --wait -q` | Lossy by design: skipped while the conductor is busy, never queued; only fires when waiting>0 or error>0. Counts the sessions that report to the conductor, in any group, plus those in its own group that have no conductor above them (`supervised_by` in `list --json`). |
| **handoff** | Claude → Codex context copy | `session handoff <id> [--json --out file]` | One-shot read-only transcript copy (32k-char tail budget); no ongoing link afterwards. |

## Verified commands

```bash
agent-deck -p <profile> session send <id> "single line message"          # default: waits for readiness, verifies
agent-deck -p <profile> session send <id> "answer now?" --wait -q --timeout 300s   # send + wait + raw reply, one call
agent-deck -p <profile> session send <id> "nudge" --no-wait -q           # fire immediately (heartbeats/nudges)
agent-deck -p <profile> session send <id> "done ping" --defer-if-busy --defer-timeout 30m  # hold until idle; DROPS at timeout
git diff | agent-deck -p <profile> session send <id> --message-file -    # long/multiline payload safely from stdin
agent-deck -p <profile> session send <id> "draft text" --draft           # type without submitting
agent-deck -p <profile> session output <id> -q                           # read last response (raw text)
agent-deck -p <profile> session output <id> --pane                       # pane capture, ANSI stripped + capped (fallback when transcript read refuses)
agent-deck -p <profile> session children --json                          # child fleet snapshot + parent id
agent-deck -p <profile> session children --follow --until-done           # JSONL event stream, exits when all children terminal
agent-deck -p <profile> session wait <id>... --since "$t" --timeout 30m   # block until each session records its done line (no parent needed)
agent-deck -p <profile> inbox drain self --json                          # heartbeat fallback; your UserPromptSubmit hook already drains into [agent-deck inbox] context at every turn start
agent-deck -p <profile> inbox peek self                                  # look without consuming
agent-deck -p <profile> session show <id> --json                         # parent_session_id + substate (list --json has both too)
agent-deck -p <profile> session handoff <id> --json                      # build cross-tool handoff prompt, read-only
agent-deck -p <profile> session search "term" --json --limit 5           # substring search across Claude transcripts
```

## What each channel guarantees, and what it does not

- **`send` result is evidence-graded, not binary.** With `--json --wait` (or `--no-wait`) read the `delivery`
  field: `submitted` / `delivered` / `unverified` / `typed_not_submitted` / `send_failed`.
  A send that typed but could not submit says what it left in the input box: `composer_residue:"left"`
  (still typed there, unsubmitted: a person must submit or clear it) or `"absent"` (the box reads empty: it may
  have been submitted, do not blindly resend); `"none"` means nothing was typed. agent-deck never removes or
  submits leftovers. A `composer_blocked` refusal names what blocks it in `composer_holds`
  (`agent_deck_residue`, `agent_deck_residue_unverified`, `unknown_text`, `other_text`,
  `unreadable`). These are hash matches, not proof of authorship: check the box before clearing it.
  A plain `--json` send is queued and answers `delivery:"queued"`; poll `session send-status <send_id> --json`.
  Exit 0 plus `delivery:"unverified"` is NOT proof the turn started (#1793: a boundary-sized
  Codex send can pass every check and never submit). Confirm with `session show --json`
  (status flips to running) or `output` when the answer matters.
- **A non-zero send exit does NOT prove non-delivery.** The 3-second tmux send-keys
  deadline can kill a send that already landed in the pane. Blind retry on non-zero =
  double-send. Check the pane (`session output <id> --pane`) before resending.
- **Only the inbox and queued sends are durable.** A `--wait`/`--no-wait`/`--draft`/`--defer-if-busy`
  send dies with the sender; a queued one (plain `--json` or `--queue`) stays on disk until
  it lands or fails. Child→parent completions ride the inbox; other synchronous sends
  (parent→child, peer→peer, cross-profile) are fire-and-forget keystrokes. Cross-profile parents are a terminal drop.
- **Inbox is last-wins per child.** A parent draining after three child status changes
  sees only the latest. There is no replayable message history between sessions; use
  files (RESULTS.md, task-log.md) for anything that must not collapse.
- **`--defer-if-busy` drops on timeout** with a non-zero exit; the message is NOT queued
  for later. Treat a defer timeout as undelivered and decide explicitly.
- **Heartbeats are lossy on purpose** (skip while busy, never queued); the durable
  completions arrive via the inbox drain that every heartbeat starts with.

## Pitfalls and workarounds

- **Single-line only for positional messages.** Embedded newlines make `send` exit 1,
  and a backgrounded wrapper swallows the failure (silent loss). For multiline payloads
  use `--message-file <file>` or `--message-file -` (stdin) — that path is safe.
- **After `--no-wait` (#876).** `--no-wait` waits up to 30 s for the composer and presses
  Enter only through the input gate. If it reports `typed_not_submitted`, check the pane
  (`session output <id> --pane`) and send again with plain `session send` (no `--no-wait`).
  If it says that Enter was pressed but the message is not confirmed (`unverified`, exit 1),
  look at the session first: it may have the message already.
  Never finish a send with a raw Enter (`tmux send-keys ... Enter` or `session send-keys --enter`):
  if a dialog is open, the Enter picks its highlighted option.
- **Never spam a busy session.** A `running` target queues your keystrokes into its
  composer mid-turn. Use `--defer-if-busy`, or poll `session show --json` until
  `status` leaves `running`. Bound every repeated signal: 3 identical sends/nudges
  with no state change means stop and change tactic, not send a fourth.
- **Read `substate`, not just `status`.** `error` + substate `auth-401` means dead
  credentials (restarting will NOT fix it; the fleet HOLDs these); substate
  `model-unavailable` means the model is down. Never restart-loop either. `substate`
  is omitempty: absent means none, not healthy-confirmed.
- **Topology reads:** `session show --json <id>` always emits `parent_session_id` (an
  empty string `""` when there is no parent); `list --json` omits the key when there is
  none (omitempty); `session children --json` reports the parent id as `parent`. Verify every `launch` created the
  linkage you expect; children born without a parent link get NO transition events.
- **Addressing:** prefer id prefixes over titles (a Claude session can rename itself and
  break title targeting; `session set-title-lock <id> on` prevents that). Always `-p`
  from non-interactive senders (cron, systemd, hooks): without it they resolve against the
  default profile and the target is "not found".
- **If `session output` refuses with "colliding transcript"** (one claude_session_id
  claimed by two live instances, seen after restart/fork), fall back to
  `session output <id> --pane` — read-only and always available.
- **Slash commands:** run them with `session command <id> "/cmd"` (it waits for the prompt
  and verifies), never `session send`. Only for a skill the agent should invoke itself,
  send it wrapped conversationally ("Please run /cmd ...").
