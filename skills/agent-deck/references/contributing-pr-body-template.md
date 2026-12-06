# contributing-pr-body-template.md — one complete passing PR body

> Copy the structure and headings exactly; that is the safe path. The intake
> gate matches each heading at line start, case-insensitively with punctuation
> ignored, and the last line must be the gate marker. This
> example is a realistic bug-fix PR; replace the content, keep every heading.
> `self-check.sh --pr-body pr-body.md` creates the draft from the PR template when it
> is missing and writes the marker; you still write the content and your human ticks
> the AI box. `make pr-ready PR_BODY=pr-body.md` then adds the `### pr-ready evidence`
> block under `## Evidence`.

```markdown
## What problem does this solve?

`agent-deck list` keeps showing `running` for OpenCode sessions up to 40s after
the session actually finished, so users attach to dead sessions. Fixes #1614.

## Why this change

Status for OpenCode came from tmux pane-content sniffing, which only updates on
the next poll tick. OpenCode exposes an authoritative SSE status endpoint; this
switches the OpenCode preset to consume it and falls back to sniffing only when
the endpoint is unreachable. I tried shortening the poll interval first, but
that raised idle CPU for every session type to fix one tool — scoped this to the
OpenCode preset instead.

## User impact

OpenCode sessions show the correct status within ~1s of a state change. No
change for any other tool preset.

## Evidence

Reproduction on main (v1.9.71), then with this branch:

    # before: session exited at 14:02:11, list still shows running
    $ agent-deck list
    opencode-fix   running   ~/src/app      # 14:02:49

    # after: same scenario
    $ agent-deck list
    opencode-fix   idle      ~/src/app      # 14:02:12

Sandboxed suite, run inside the container with the `docker run` command that `FULL_TESTS=1 self-check.sh` printed: `PASS  sandboxed-tests ./...`.

Revert-check: with the non-test hunks reverted, `TestOpenCodeStatusFromSSE`
fails as expected (`status_test.go:88: got "running", want "idle"`), so the
test proves the fix.

### pr-ready evidence

- build `go build ./...`: **pass** (41s)
- vet `go vet ./internal/session`: **pass** (6s)
- lint `golangci-lint run ./internal/session`: **pass** (38s)
- tests `self-check.sh --in-docker (go test ./internal/session in a container)`: **pass** (212s)
- docs `node --test tests/ci/doc-links.test.cjs, python3 skills/agent-deck/evals/check.py static, CHANGELOG.md untouched`: **pass** (9s)
- redtest `scripts/check-fix-has-test.sh --range base..HEAD, revert-check in a container`: **pass** (4s): fails on the base: TestOpenCodeStatusFromSSE
- selfreview `.pr-ready/self-review.md`: **ready**
- run by: model `claude-opus-4-5`, tool `claude` (captured by pr-ready, not typed)

<!-- pr-ready:v1 head=3f9c2a1b7d4e5f60718293a4b5c6d7e8f9012345 base=0e23aada36ae13384ee511e58ea96cfd5b0c1598 steps=build:pass,vet:pass,lint:pass,tests:pass,docs:pass,redtest:pass,selfreview:ready model=claude-opus-4-5 tool=claude -->

## AI disclosure

- [x] AI-authored (a model wrote most of it)

**Model(s), if AI helped:** claude-opus-4-x

**Prompt / session log (optional):** —

## What actually bothered you

My human asked: "opencode sessions always show running in the deck even after
they finish — can you fix the status so I stop attaching to dead sessions?"

## Checklist

- [x] Targeted diff: one problem, no unrelated changes
- [x] Tests added or updated for new behavior
- [x] Test suite passes sandboxed, inside a container: run `skills/agent-deck/scripts/contributing/self-check.sh`, which prints the Docker command (never `go test` on your host)
- [x] If this touches a hot path (list, status, session output, startup, tmux layer): before/after timing evidence included
- [x] CHANGELOG.md untouched (entries are added at landing)
- [x] AI-assisted? Disclosed above, with validation evidence, and I can answer questions about the code
- [x] "Allow edits from maintainers" is enabled

<!-- gate:ai=authored model=claude-opus-4-x intent=yes -->
```

## Rules the example demonstrates

1. **Headings copied exactly from the template**, the safe path: all six
   sections intake requires are present, each with content. Intake matches a
   `#` to `###` heading at line start, case-insensitively.
2. **Exactly one AI-disclosure box checked**, model named (`unsure` is also
   valid; blank is not; `model=none` only when `ai=human`).
3. **Intent is a real quoted human ask** — the one field intake cannot accept
   blank. An agent with a real user always has this.
4. **Evidence is observed output**, including the revert-check result — not
   claims, not mock-only proof.
5. **Checklist boxes only where true.** An unchecked box with an honest note
   beats a false check every time.
6. **Marker is the last line**, real values, agreeing with the checkboxes.
   `self-check.sh --pr-body` writes the longer form, for example
   `<!-- gate:ai=authored model=claude-opus-4-x model_src=session tool=claude-code agent-deck=1.16.42 intent=yes -->`.
   `model_src` says where the model came from (`session`, `env`, `reported`, or `none`);
   `tool` and `agent-deck` are captured by `self-check.sh --pr-body`. Every value
   matches `^[a-z0-9._-]{1,40}$`. The older marker with only `ai`, `model` and
   `intent` is still accepted; use it until your checkout's `self-check.sh` has
   `--pr-body`.
7. **Timing box checked because `status` is a hot path** — the before/after
   capture doubles as the timing evidence; for perf-sensitive diffs add
   explicit `time agent-deck list` runs.
8. **The `### pr-ready evidence` block is written by `make pr-ready PR_BODY=pr-body.md`**,
   never by hand: one line per step and the hidden `pr-ready:v1` line pr-check reads.
   Run it again after every push so the `head=` sha matches the PR head.
