# Harness switch safety limits

Cross-harness switching creates a distinct fresh row and transfers only the bounded
portable context: a prioritized selection of readable conversation turns and
rendered tool activity (commands, file changes, tool calls) with omitted items
referenced by ID. Command/tool output is omitted by default; `--include-tool-output`
opts into a bounded tail with common secret shapes redacted (best-effort, not a
guarantee). Reasoning traces, attachments, raw tool state, credentials,
conductor roles, watcher routing, and service ownership are not copied. Sources
are Claude, Codex, Pi, Antigravity, Gemini, and OpenCode legacy JSON storage (SQLite-backed
OpenCode sessions are refused); fresh targets are Claude, Codex, Pi, and Antigravity.
Antigravity sources contribute only user requests and completed answers.

A cross-harness request requires authoritative ownership validation and is refused
when its source is a managed conductor, a known watcher bridge target, or has
dependent children. The registry graph is re-read before payload staging and again
before final commit; the SQLite supersession transaction independently rejects a
current conductor source or newly-added dependent child. Ordinary child workers may
switch: their existing parent link is retained. Same-harness native switching is
unchanged.

Watcher routing is external configuration, not part of the SQLite transaction. Its
read is repeated at both validation points and unreadable routing fails closed, but
a watcher route written after the final read can still race the DB commit. This
unclosed external-config race is reported here rather than represented as an atomic
ownership proof; closing it requires coordinated watcher ownership/storage work.

Remote sessions are unsupported locally because their transcripts and lifecycle are
owned by the remote host. Configure and test a remote switch directly on that host
with an updated Agent Deck binary; the macOS remote TUI does not provide this flow.
