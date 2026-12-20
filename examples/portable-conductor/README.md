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
