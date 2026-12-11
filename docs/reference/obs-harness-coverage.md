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
| `opencode` | sse | sse | transcript | transcript | sse | none | none |
| `antigravity` | exact | exact | none | none | exact | none | none |
| `kimi` | exact | exact | none | none | exact | none | none |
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
- Antigravity, Kimi, Cursor, Copilot, Devin and the other built-ins have no usage reader yet, so
  tokens and cost are `n/a`.
- Links and error kinds come from the transcript scan (`internal/obs/links`), which reads
  Claude, Codex, Gemini and Pi transcripts. No hook agent-deck installs carries an error
  kind, and the pane shows an error status at most, never a kind or count, so every other
  harness shows errors as `n/a`. Hermes keeps its messages in its own SQLite store and
  OpenCode in a per-session JSON tree; neither is scanned yet, and OpenCode's event stream
  carries status only.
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
