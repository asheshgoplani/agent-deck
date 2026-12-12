# Observability: harness capture coverage

[Back to the README](../../README.md) . [Tools, costs and quotas](../guide/tools.md)

How agent-deck captures each observability signal for each harness. The table is the
registry in `internal/obs/coverage` (`coverage.go`), copied here; a test
(`TestDocTableMatchesRegistry`) fails when the two differ, and the failure prints the
table to paste between the markers.

## Signals

| signal | meaning |
|---|---|
| status | the session's current status (running, waiting, idle, error) |
| transitions | status changes over time, with the time spent in each |
| tokens | input, output and cache tokens, with the model |
| cost | priced estimate from those tokens |
| working_on | what the session is doing, from metadata only: title, description, status, substate, current tool name, branch, last activity. Never prompt text |
| links | PR and review URLs the session produced |
| errors | the kind and count of errors (API error, stop failure), never their text |

## Capture modes

| mode | source |
|---|---|
| exact | lifecycle hooks the harness runs (`agent-deck hook-handler`), the authoritative signal |
| sse | the OpenCode server's event stream |
| transcript | the harness's own transcript files, read-only |
| pane | the session's tmux pane content |
| none | not captured: shown as `n/a`, never as `0` or `$0` |

## Coverage

<!-- coverage-table:start -->
| harness | status | transitions | tokens | cost | working_on | links | errors |
|---|---|---|---|---|---|---|---|
| `claude` | exact | exact | transcript | transcript | exact | transcript | transcript |
| `codex` | exact | exact | transcript | transcript | exact | transcript | transcript |
| `gemini` | exact | exact | transcript | transcript | exact | transcript | transcript |
| `hermes` | exact | exact | transcript | transcript | exact | none | none |
| `pi` | exact | exact | transcript | transcript | exact | transcript | transcript |
| `opencode` | sse | sse | transcript | transcript | sse | transcript | transcript |
| `antigravity` | exact | exact | none | none | exact | none | none |
| `kimi` | exact | exact | transcript | transcript | exact | none | none |
| `cursor` | exact | exact | none | none | exact | none | none |
| `copilot` | pane | pane | none | none | pane | none | none |
| `devin` | pane | pane | none | none | pane | none | none |
| `omp` | pane | pane | none | none | pane | none | none |
| `crush` | pane | pane | none | none | pane | none | none |
| `muse` | pane | pane | none | none | pane | none | none |
| `deepseek` | pane | pane | none | none | pane | none | none |
| `aider` | pane | pane | none | none | pane | none | none |
| `shell` | pane | pane | none | none | pane | none | none |
| `custom` | pane | pane | none | none | pane | none | none |
<!-- coverage-table:end -->

`custom` covers every user-defined `[tools.<name>]` tool and any tool name not listed.
A wrapper declared with `compatible_with = "claude"` (or `"codex"`) gets that harness's
status hooks; look it up by the built-in name it is compatible with.

Notes:

- Hermes and Pi cost depends on the provider: it is priced when the model is in the
  price table; otherwise the session shows tokens only and cost `n/a`.
- Kimi tokens come from Kimi Code CLI's own usage records: every model request appends a
  `usage.record` entry (`model`, and `usage` with `inputOther`, `output`,
  `inputCacheRead`, `inputCacheCreation`) to the agent's journal at
  `sessions/<workspace>/<session>/agents/<agent>/wire.jsonl` under the Kimi Code data dir
  (`[kimi] config_dir`, else `$KIMI_CODE_HOME`, else `~/.kimi-code`). agent-deck reads the
  journals of the Kimi session bound to each deck session, sub-agents included, read-only
  and from where the last read stopped, in the background sync of the TUI or web server
  and in `agent-deck costs sync`. Only the counts, the model and the record time are kept.
  Cost is priced when the record's model is in the price table; otherwise the session
  shows tokens with cost `n/a`. Records with a negative or implausible count are skipped
  and counted as rejected. Only the Kimi session currently bound to the deck session is
  read, a relative Kimi Code data dir is refused, and sandboxed or remote Kimi sessions,
  whose data dir is not on this machine, are not read.
- Antigravity and Cursor have no usage reader, so tokens and cost are `n/a`. The
  Antigravity CLI keeps usage only in undocumented protobuf blobs inside its
  per-conversation SQLite files. Cursor reports token usage only in the `result` event of
  a headless `--print` run; its hook payloads and agent transcripts carry none, and
  agent-deck runs Cursor's interactive agent. Copilot, Devin and the other pane-only
  built-ins have no usage reader either.
- Links and error kinds come from the transcript scan (`internal/obs/links`), which
  `agent-deck stats collect` runs on every live local session of Claude, Codex, Gemini, Pi
  and OpenCode. It finds each session's record from the identity agent-deck stored for it
  (Gemini: the chat whose `sessionId` matches; Pi: the session's own document; OpenCode:
  `storage/session/<project>/<id>.json` and that session's message and part files) and
  reads it only inside that harness's own directory. A session without a stored identity,
  a remote one, (except Pi) a containerised one, or a custom tool wrapping one of these
  harnesses is not scanned. No hook agent-deck installs carries an error kind, and the
  pane shows an error status at most, never a kind or count, so every other harness shows
  errors as `n/a`.
- Hermes keeps every session in one SQLite store, which the scan does not read (opening a
  SQLite store read-only can still write its `-shm` index and take locks); its links and
  errors are `n/a`. OpenCode errors are failed tool calls and an assistant message's error
  (provider auth, API error by status, unknown); an abort is not counted. The OpenCode
  scan reads the per-session JSON tree; OpenCode's event stream carries status only.
- `TestLinksModeMatchesScanner` fails when the links or errors column disagrees with the
  tools the scanner reads, and `TestNoPaneErrors` when a row claims errors from the pane.

## Adding a harness

Adding a name to `internal/harness/table.go` or a built-in tool to
`internal/session/builtins.go` without a coverage row fails `TestObservabilityCoverage`.
The failure prints the row to add (pane status only by default); raise a signal's mode only when
agent-deck really captures it that way. Then update the table above.

## Privacy

The registry holds capture modes only. Every observability signal is numbers and
metadata: never prompt text, tool input or output, transcript lines, file contents, env
values or key material.
