# A channel that stays open during a worker handoff

This standalone example shows how a trusted bridge can keep receiving messages
while a logical session changes workers. It stores one route and a FIFO in a
private SQLite database. The example uses a fake channel. It has no network
listener, provider credentials or access to the session registry. It does
not change the behavior of existing bridges or enable switching managed rows.

Use a separate database per effective profile and full logical session ID.
The bridge supplies both values on every operation. Use full worker IDs
for the active and candidate workers. In a real adapter, authenticate the
sender first and scope the thread key to the provider, bot, room and thread.
Only the trusted supervisor may submit these operations. Never pass incoming
chat text to the example as a request.

## Try a local round trip

From the repository root, run these Bash commands in a scratch environment.
Each invocation reopens the database. All inputs below are synthetic.

```bash
umask 077
scratch=$(mktemp -d)
go build -o "$scratch/relay" ./examples/portable-conductor
channel_request() {
  "$scratch/relay" "$scratch/channel.db" lab logical-session
}
channel_request <<<'{"Op":"init","Worker":"first"}'
channel_request <<<'{"Op":"begin","Epoch":1,"Worker":"second"}'
channel_request <<<'{"Op":"put","Thread":"fake/room","Event":"42","Text":"add two"}'
channel_request <<<'{"Op":"status"}'
# The supervisor has now verified the candidate's handoff acknowledgement.
channel_request <<<'{"Op":"settle","Epoch":2,"Worker":"second"}'
channel_request <<<'{"Op":"claim"}'
# The supervisor delivers the claimed text to the returned worker and waits for its reply.
channel_request <<<'{"Op":"reply","Epoch":2,"Worker":"second","Seq":1,"Text":"five"}'
channel_request <<<'{"Op":"outbox"}'
# Only after the channel confirms receipt:
channel_request <<<'{"Op":"ack","Seq":1}'
```

The example keeps the file for inspection. It contains plaintext message
history. Use synthetic data only. Production needs retention limits and
backpressure.

## Delivery and recovery

- Commit a `put` before acknowledging ingress. Repeating an event on
  the same thread with the same body returns the original sequence.
  Conflicting bodies fail. A different thread has its own event namespace.
- `begin` checks the current epoch, advances it and blocks claims. A claimed
  message must finish first. Preserve the old worker until the new one
  acknowledges the checkpoint. For an eligible worker, see the
  [Antigravity handoff](../../docs/guide/sessions.md#prepare-an-antigravity-handoff).
  Inspect the exported context before sending it. The bridge owns worker
  launch, permission checks, handoff delivery and readiness verification.
- `settle` and `abort` require the pending worker and new epoch. Abort retains
  the current worker and queue. A late acknowledgement from a previous
  attempt cannot commit a newer switch.
- `claim` reserves one message. If the bridge crashes, `status` returns the
  outstanding claim or pending candidate. Reconcile against worker receipts
  before continuing. A terminal write alone cannot confirm delivery.
- A matching `reply` stores the response against the original destination.
  A single outbound consumer reads `outbox` until provider confirmation,
  then calls `ack`. Use the sequence scoped to the route as a provider
  idempotency key where possible. If a provider accepted a reply and lost
  its acknowledgement, resending can duplicate it.
- A nonzero exit means no successful result was returned. Empty queues and
  conflicting duplicate events both produce a no-rows error in this small
  example. Check state before retrying an ambiguous operation.

## Supervised Discord and inbox pilot

The bridge script also has an opt-in pilot for **one** bot, one allowlisted
sender and one DM. Its normal startup path is unchanged. The pilot has no
automatic launcher, timer integration or permission to replace managed rows.
A trusted supervisor must authorize every worker, verify a checkpoint response,
enforce unattended restrictions and provide a turn-bound reply. Keep the
queue and plugin state outside worker access. Never put bot credentials or
claim tickets in a prompt, shell argument or log.

- `--discord-pilot shadow` records IDs and blocks HTTP writes.
- `--discord-pilot lab` accepts only messages starting with the word `#lab`.
  Coordinate with the existing receiver so it leaves the test messages alone.
- `--discord-pilot owner` accepts all text in the bound owner DM only under
  an exclusive grant. This is a supervised migration experiment. It requires a
  plugin that re-reads access.json per message, exactly one approved sender,
  no groups or pending pairings and an operator-verified recovery plan.
  Static plugin policies are incompatible. Attachments, durable gateway
  resume, history reconciliation and unattended operation remain unsupported.

The script takes `--db` (absolute file in a private directory), `--profile`
(effective profile), `--owner`, `--worker` (full IDs), `--user`, `--room`
and `--seconds` (default 600). Only the gateway needs DISCORD_STATE_DIR.
It reads the plugin's private .env in place. Use a fresh database for
each route identity. Each connection to DiscordInbox belongs to one thread.

1. With one local supervisor, use `switch("begin", candidate, epoch)`,
   verify the candidate while dispatch is paused, then call `settle` or
   `abort` with that worker and the returned epoch. An abort retains the
   higher generation. Refresh the recovery plan after every transition.
2. For a DM, `claim()` returns the event, body, worker, generation and
   single-use ticket. Verify the response, then pass the ticket and absolute
   database path to the reply subprocess alone as AGENT_DECK_CHANNEL_TICKET
   and AGENT_DECK_CHANNEL_DB. Pipe the response to
   `agent-deck -p PROFILE channel reply --event EVENT --message-file -`.
   A queued reply still needs a provider receipt. Reconcile any uncertain
   delivery against provider history before proceeding.
3. For an order, heartbeat, checker or inbox record, call
   `begin_turn(source, event, worker, epoch)` with a stable event ID. A false
   result means the response was already acknowledged. A busy or stale route
   raises an error. On a verified reply call `finish_turn` with the same
   arguments before committing the producer's cursor. A missing receipt
   leaves a fence for manual reconciliation. Never automatically resend it.
4. Appoint a single inbox consumer. At activation and turn boundaries use
   `agent-deck -p PROFILE inbox peek --pending --json OWNER`. This includes
   interrupted drains and filters consumed turns. Use each turn_fingerprint
   as the event ID. After acknowledgement use
   `agent-deck -p PROFILE inbox drain --strict --json --ack FINGERPRINT OWNER`.
   Require the same fingerprint. An empty array on retry is expected.
   Preserve the ledger and inspect writer health and dead letters separately.

### Rollback exercise

A Linux supervisor can use [rollback.py](rollback.py) to return from a
different active worker to a parked Claude worker. Verify the plugin's
dynamic access behavior offline. The supervisor must serialize policy
changes and pause all other writers, dispatch and service restarts.
Keep a private plan directory containing the exact original access.json
bytes as `access.before`, `owner.db`, the gateway PID in `owner.pid` and
`plan.json`. The latter contains identity (profile, owner, user and room
as strings), bot (integer), plugin (absolute state directory), claude
(parked session ID), pane (parked pane ID), active (current worker ID),
epoch (integer) and summary (reviewed, bounded checkpoint text).

The bridge module's `change_dm_owner(directory, identity, original, "bridge")`
requires the operator to have approved the migration. It parks the plugin
with an empty allowlist and an exact bridgeOwner grant. The gateway must
be launched with Python and the absolute bridge script path followed by
`--discord-pilot owner --db ABSOLUTE_DB` and the remaining flags above.
Keep the original Claude pane selected in its own session for rollback.
Run `python3 examples/portable-conductor/rollback.py PRIVATE_PLAN_DIRECTORY`
using the same profile environment and tmux socket. The command checks
the idle route, verifies a fresh Claude reply, stops only the matching
receiver, checks for late arrivals and restores the original policy.
Verify both directions and reconcile the reconnect interval. An interrupted
rollback can leave a pending candidate. Keep producers fenced until the
queue, plugin policy and active worker have been reconciled.
