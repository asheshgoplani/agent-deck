# contributing-gate-spec.md — every check your PR will face, and the exact fix

> Machine-readable companion to [`.github/INTAKE.md`](https://github.com/asheshgoplani/agent-deck/blob/main/.github/INTAKE.md). Copy
> field names and heading strings exactly; that is the safe path. The intake
> Action matches each required heading as a `#`, `##` or `###` heading at the
> start of a line, case-insensitively with punctuation and emoji ignored, and
> skips headings inside code fences.
> Layers run in order: **intake gate** (instant, on open/edit) → **review
> machine** (four lenses, within ~a day) → **security gates** (merge time) →
> **human merge** (always). A green earlier layer is necessary, never sufficient.

## Layer 1 — intake gate (`.github/workflows/pr-intake.yml`, instant)

Observe-only today: labels + one kind comment, its check reports green either
way, and it never closes anything. Editing the PR description re-runs it
automatically. It has no size or urgency checks (those live in the Layer 2
pre-gate and in `self-check.sh`). While a maintainer's `bad-gate` label is on
the PR it leaves labels and comment as they are. Maintainer (owner, member,
collaborator) and bot PRs are evaluated too, but get a workflow notice instead
of `needs-info` and the comment.

| Check | Condition that fails it | Label | Exact fix |
|---|---|---|---|
| Required headings | any of `## What problem does this solve?`, `## Why this change`, `## User impact`, `## AI disclosure`, `## What actually bothered you`, `## Checklist` absent or empty | `needs-info` | Use `.github/PULL_REQUEST_TEMPLATE.md` verbatim and copy its headings exactly (safe path). Intake matches a `#` to `###` heading at line start, case-insensitively with punctuation and emoji ignored, outside code fences |
| AI-disclosure box | zero or 2+ checked `- [x]` boxes inside the `## AI disclosure` section | `needs-info` | Check exactly one of Human-written / AI-assisted / AI-authored |
| Human intent | `## What actually bothered you` empty after stripping HTML comments and checkbox lines | `needs-info` | One real sentence. Agent-opened PR: quote the human's ask verbatim. This is the one field intake cannot accept blank |
| Gate marker (informational) | trailing `<!-- gate:ai=... model=... intent=... -->` missing or placeholder | none (slows routing) | Last line of the body, real values, agreeing with the visible checkboxes. `self-check.sh --pr-body` writes it |
| Clean | none of the above | `intake:clean` | — fast-lane into validation |

Marker grammar: `<!-- gate:ai=<human|assisted|authored> model=<name-or-unsure> model_src=<session|env|reported|none> tool=<name> agent-deck=<version> intent=<yes|no> -->`
(`model=none` when `ai=human`; visible sections are authoritative on any disagreement).
`model_src` says where the model value came from; `tool` is the coding tool and
`agent-deck` its version. These three values must match `^[a-z0-9._-]{1,40}$`, like
`model`. The older three-field marker (`gate:ai=... model=... intent=...`) is still
accepted. The three new fields are read once the `pr-check` change lands; before that,
use the three-field form.

### `pr-check` (replaces intake once it is on)

One check that reads the body and the file list and never runs PR code. It **returns**
a PR (label `returned`, one comment kept up to date, red `pr-check` check) for: a missing
or empty required section, zero or several AI boxes, empty intent, a missing model; a
first PR over the size rule (more than 50 files, or more than 3,000 added non-test,
non-doc lines, from an author with no merged PR here, unless the linked issue has
`size-ok`); a PR whose file count is larger than the file list GitHub returns; generated
files. It **holds** a fork PR that changes `.github/`, `CODEOWNERS`, `install.sh`, release
files or the `Makefile` (label `maintainer-review`) for the maintainer. Nothing
auto-closes; a human closes. Each item and its fix: [contributing.md step 8](contributing.md#8-what-the-pr-check-bot-returns-and-how-to-fix-it).

### Fix-PR regression gate (`.github/workflows/fix-regression-gate.yml`)

| Check | Condition that fails it | Exact fix |
|---|---|---|
| Fix PR has a test | title starts with `fix`/`bugfix`/`hotfix`, or the PR closes a `bug` issue, and no test file gained lines (docs-only and `.github/`-only PRs exempt) | add a regression test (`*_test.go`, `tests/`, `testdata/`, `__tests__/`, `*.test.*`, `*.spec.*`) |
| Go fix has a Go test | Go code changed but no `func TestXxx` added or changed | add a Go test that reproduces the bug |
| Red on base | no changed Go test fails by assertion on the merge base (a build error is not red) | test through code that exists on the base, the path the user hit |
| Green on head | a changed Go test fails on the head | fix the code or the test |

`base-red-exempt` skips the gate only when a maintainer adds it, with a reason line and a
tracking issue. Details: [contributing.md step 4](contributing.md#4-write-a-red-test-first).

## Layer 2 — review machine (four lenses, ~a day)

Each lens scores 0–10 with confidence-tiered flags; the verdict is `good`
(validate-and-merge lane), `needs-work` (arrives with 1–3 rank-up moves — do
exactly those, re-review triggers on your push), or `slop` (kind decline; only
genuine no-human-behind-it submissions).

### Cheap mechanical pre-gate (before any lens spends compute)

| Check | Condition | Fix |
|---|---|---|
| Template gutted | no problem statement, no intent, no evidence content at all | fill the template; see Layer 1 |
| Giant undiscussed diff | additions > 3000 AND no linked issue/Discussion (server size rule: > 50 files or > 3,000 added non-test, non-doc lines from a first-time author, unless the linked issue has `size-ok`) | open an issue, agree the shape, ask for `size-ok`, link it — the check clears |
| Urgency-scanner slop | `CRITICAL`/`URGENT`/`SECURITY` language + scanner-style output + zero repro | add a concrete reproduction, drop the urgency language; real vulns → `SECURITY.md` privately |

### Correctness lens

| Criterion | What it does | How you pre-pass it |
|---|---|---|
| Build + test | applies your diff, builds, runs touched packages sandboxed | `self-check.sh` runs `go test` with the same sandbox (throwaway `HOME`, cleared `XDG_*` dirs) on the touched packages, or `./...` with `FULL_TESTS=1`, inside a container only; on a host it refuses and prints the `docker run` command instead |
| **Revert-check (centerpiece)** | reverts your non-test hunks and re-runs your tests; a test that still passes proves nothing | write the test first, watch it fail, then fix; `self-check.sh` automates this and put the result in `## Evidence` |
| Diff-coverage spot-check | which changed hunks are exercised by ANY test; untested hunks become named flags | every changed hunk behind at least one test, or say in the body why a hunk is untestable |

For bug fixes, use [the repro workflow](repro.md) before implementation.
Its evidence complements the revert-check: record the original reproduction on
the affected real binary, a test-first behavioral failure, then the unchanged
reproduction and regression test passing on the fixed build. `not reproduced`
is an honest result, not permission to label an unverified change `fixed`.
An infrastructure failure, compile failure, or unrelated red test does not prove
the reported symptom. Keep the environment isolated and redact public receipts.
Set `REPRO_REPORT` when running `self-check.sh` to validate the repro
manifest, require its `fixed` verdict, and check its local artifacts. An omitted manifest is reported as skipped;
it does not establish reproduction or fixed status.

### Security lens (diff-scoped security gates)

| Criterion | Trips on | Fix |
|---|---|---|
| Dependency vet (Gate 1) | go.mod/go.sum touched by a community PR; any `replace` directive or GOPROXY override (automatic stop) | avoid new deps when stdlib suffices; if truly needed: canonical upstream, pinned version, justify in body, expect a human gate |
| `.github/` human gate (Gate 2) | any change under `.github/` | never auto-merges — keep out of unrelated PRs and expect the maintainer personally |
| Hidden-logic sweep (Gate 3) | network calls, constructed exec, non-ASCII/homoglyph/invisible chars, env exfil, broad file perms, time-bombs, weak crypto in added lines | run [contributing-security-self-scan.md](contributing-security-self-scan.md) on your own diff before opening |

### Fit lens

| Criterion | Trips on | Fix |
|---|---|---|
| Lean-scope line | net-new tool adapters / bolt-on UIs without demonstrated demand | Discussion first; get a yes before building |
| Overlap | duplicates existing code or a recent merge | check `git log --oneline -30` on main and existing helpers before writing |
| Oversized PR | over ~400 changed lines | split what can split; otherwise name in the body what could split out and why it didn't |
| Style match | code that ignores the surrounding package's conventions | read neighbors first; table-driven tests, existing helpers |
| CHANGELOG edit | any change to CHANGELOG.md | drop it; entries are added at landing |

### Intent lens (slop-vs-genuine)

| Criterion | Question asked | How you pre-pass it |
|---|---|---|
| Disclosure honesty | AI help declared? model named? | one checked box + model name (`unsure` is valid); undisclosed bulk-generation gets closed, disclosed AI gets equal standing |
| Author understanding | does the body show you understand your own change and could defend it? | write `## Why this change` yourself; answer review questions substantively |
| Behavior evidence | real observed behavior (repro, logs, before/after), not just claims? | reproduction capture + before/after output in `## Evidence`; mock-only proof is insufficient for user-visible changes |
| Human need | is there a real human ask behind this? | the quoted ask in `## What actually bothered you` |

## Layer 3 — house rules (enforced across layers)

| Rule | Number | Source |
|---|---|---|
| Open-PR cap | max 5 per author | CONTRIBUTING / INTAKE house rules |
| Big-diff discussion | > 3000 added lines needs linked issue/Discussion; first PR over 50 files or 3,000 added non-test, non-doc lines needs `size-ok` | review pre-gate (Layer 2), `self-check.sh` diff-size FAIL and `pr-check`; `pr-intake.yml` does not check size |
| One problem per PR | 1 | fit lens |
| CHANGELOG untouched | always | house rules |
| Hot-path timing | before/after timing when touching list, status, session output, startup, tmux layer | PR template checklist |
| gofmt + go vet | before every push | lint CI fails on formatting |

## Layer 4 — verdict protocol (how the loop behaves)

- **SHA-bound:** every verdict binds to one exact head SHA; any push voids it and
  triggers re-review. Batch fixes into one push.
- **Rank-up:** `needs-work` always names 1–3 concrete upgrading actions. Doing
  exactly those and saying so is the fastest path to `good`.
- **No auto-close:** nothing closes a PR automatically. After 10 days with no
  activity (body edit, push, or author comment) on a `needs-info` PR,
  `.github/workflows/needs-info-nudge.yml` posts one reminder comment; it never
  changes labels or closes anything, and a `keep-open` label suppresses it.
- **Misfire path:** if the gate wrongs a good-faith PR, say so with evidence in
  a comment. The maintainer fixes labels by hand and may add `bad-gate`, which
  makes intake leave labels and comment untouched; the heuristic gets tuned.
- **Merge:** two independent AI reviews clean AND CI green AND the human
  maintainer lands it. No bot merges. Ever.
