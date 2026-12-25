# Contributing to agent-deck

> Part of the agent-deck skill. Read this when working on the agent-deck repository
> itself: fixing, adding or reviewing something in its code or docs, opening a PR, or
> answering a bot or review verdict on one. It is the one checklist for a contributor's
> agent. [AGENTS.md](https://github.com/asheshgoplani/agent-deck/blob/main/AGENTS.md) at the repo root is the single source of facts
> (commands, CI, conventions, house rules); this page links to it instead of repeating it.

The repo's PR checks, the field contract in [.github/INTAKE.md](https://github.com/asheshgoplani/agent-deck/blob/main/.github/INTAKE.md)
and the maintainer's review (correctness, security, fit, intent) are one spec read from
the receiving side. This checklist is the same spec read from the sending side. Every
check, with the exact fix for each failure, is in
[contributing-gate-spec.md](contributing-gate-spec.md).

## The checklist

Do these in order. Each step has its own section below.

1. Quote the human ask.
2. Search for duplicates and claim the issue.
3. Keep it small, or agree the shape in an issue first.
4. For a fix, write a red test first: it fails on `main` and passes on your branch.
5. Run `self-check.sh` until it is green. It runs tests only in a container.
6. Fill the PR body with `self-check.sh --pr-body`.
7. Read the bot comments and answer them yourself.
8. If the `pr-check` bot returns the PR, fix each item it lists.

**The one step before you open the PR, and before every push to it:
`make pr-ready PR_BODY=pr-body.md`**, until it says `ready`; then paste that body.
It checks the red test of step 4, runs the tests of step 5 in a container, and writes
the evidence `pr-check` requires into the body of step 6
([what it runs](#the-one-step-before-opening-make-pr-ready)).

## Scripts

`self-check.sh` ships in this skill at `scripts/contributing/self-check.sh`. In an
agent-deck checkout run it from the repo root as
`skills/agent-deck/scripts/contributing/self-check.sh`; elsewhere resolve it from the
skill's base directory (`$SKILL_DIR/scripts/contributing/self-check.sh`). It runs on the
current checkout wherever it lives, since it finds the repo root with
`git rev-parse --show-toplevel`. `pr-ready.sh`, next to it, is what `make pr-ready` runs.

## The one step before opening: `make pr-ready`

Run it from the repo root before you open the PR and again before every push:

    make pr-ready PR_BODY=pr-body.md

Commit first: the evidence is about HEAD, so the kit stops on uncommitted changes (the
PR body file may sit in the repo). It runs our local checks, asks you (the contributor's
agent) for a self-review, and writes the evidence into the PR body. It exits 0 and ends `pr-ready: ready` only when
`pr-check` would accept that evidence. Results and logs go to `.pr-ready/` (git-ignored).

| Step | What it runs |
|---|---|
| build | `go build ./...` |
| vet | `go vet` on the Go packages you touched |
| lint | `golangci-lint run` on them; `skipped` (shown) when it is not installed |
| tests | the touched packages' Go tests inside a throwaway container (`self-check.sh --in-docker`, never `go test` on the host); `vitest --maxWorkers=4` when `internal/web/` or `tests/web/` changed. No docker: `skipped`, and `pr-check` returns the PR until they run |
| docs | `tests/ci/doc-links.test.cjs`, the skill evals' static check, `CHANGELOG.md` untouched |
| redtest | fix PRs only (title `fix:`, `fix(scope):`, or `Fixes #N`): the fix gate's has-a-test check, and the self-check revert-check in the container: your changed tests must fail on the merge base |
| selfreview | your answers in `.pr-ready/self-review.md` to `.pr-ready/self-review-prompt.md` |

**Self-review.** The kit never calls an agent. It writes `.pr-ready/self-review-prompt.md`:
our review checklist with the exact diff command. You, the contributor's agent, read it
and write `.pr-ready/self-review.md`: first the line `Reviewed head: <sha>` the prompt
gives (a new commit needs a new review), then the headings `## Correctness`, `## Tests`,
`## Security`, `## Scope`, `## Docs`, `## Generated files`, each answered with evidence,
and a last line `Verdict: ready` or `Verdict: not-ready`. The security heading answers
"could this change open a security hole by any chance? give evidence"; a blank or
one-word answer is not accepted. Found a problem? Fix it, answer again, re-run.

**Evidence.** With `PR_BODY` it writes a `### pr-ready evidence` list under
`## Evidence` (each step's command, result and time, and the verdict) and one hidden
line `pr-ready:v1 head=... base=... steps=... model=... tool=...`, then refreshes the gate
marker. Every value is allowlisted: commit shas, step results, a model id and a tool
name captured as for the gate marker. No paths, hosts or account ids. Do not edit it by
hand. The evidence is a claim, not proof: CI, the fix-PR regression gate and review
still run everything.

**What `pr-check` returns** (with the fix "run `make pr-ready PR_BODY=<file>` and paste
the result"): no pr-ready line, a malformed one, a step that failed, a Go change whose
build, vet or tests did not pass (a change that only deletes Go files needs build only), a fix PR without `redtest:pass`, or a self-review that
is not `ready`. Evidence from an older commit than the PR head is a note while `pr-check`
is advisory and a return once it is enforced.

## 1. Quote the human ask

Before any code, write down verbatim what your human asked for (one sentence is
enough). Working from an issue with no direct instruction, quote the issue author's
problem statement. It becomes `## What actually bothered you`. The bot never accepts
that section blank. It is the one signal nothing else can fake.

## 2. Search for duplicates and claim the issue

- Search open issues and open PRs for the same problem. If a PR already exists, help
  there instead of opening a second one.
- Comment on the issue that you are taking it, and wait a moment for an answer. The rules
  are in [AGENTS.md: Before you start](https://github.com/asheshgoplani/agent-deck/blob/main/AGENTS.md#before-you-start-claim-or-discuss)
  and [Do not touch without asking first](https://github.com/asheshgoplani/agent-deck/blob/main/AGENTS.md#do-not-touch-without-asking-first-in-the-issue-and-wait-for-a-yes-before-the-pr).
- Check scope before spending effort. agent-deck holds a lean-scope line: no net-new
  tool adapters or bolt-on UIs without demonstrated demand. A new integration surface
  needs a Discussion and a yes before you build it.
- Found the problem in your own usage? Run [retro.md](retro.md) locally, reproduce each
  candidate with [repro.md](repro.md), then show your human the exact privacy-reviewed
  draft and let them file it. Never file it on their behalf. Keep the issue number they
  get back for the PR. For an existing issue, start at [repro.md](repro.md).

## 3. Keep it small, or agree the shape first

One problem per PR, no drive-by churn. Branch from `main` as `fix/...`, `feature/...` or
`docs/...` (see [AGENTS.md: Pull request](https://github.com/asheshgoplani/agent-deck/blob/main/AGENTS.md#pull-request)).

The size rule the `pr-check` bot applies:

- A PR with **more than 50 changed files**, or **more than 3,000 added lines** outside
  tests and docs, from an author with **no merged PR here yet**, is returned.
- It passes when the linked issue has the `size-ok` label. The maintainer adds that label
  once the shape is agreed in the issue. So open the issue first and ask.
- Authors with a merged PR get a comment instead of a return. A big diff still needs a
  reason in the body.

Locally, `self-check.sh` fails a diff over 3,000 added lines unless `LINKED_ISSUE=<n>`
is set. The review flags diffs over ~400 changed lines; if yours is bigger, say in the
body what could split out and why it didn't.

## 4. Write a red test first

### Reproduce

For a bug, reproduce before touching production code, following [repro.md](repro.md):
the real affected binary in a container or throwaway environment, with the command,
revision, fixture, output and exit status kept.
Say `reproduced` only when the reported symptom is observed.
A failed build or missing dependency is not a reproduction; report
`blocked` with the attempt (a harness failure, as in [repro.md](repro.md)), fix the
harness and try again.

### Red, then green

Turn the reproduction into a regression test and watch it fail on the unfixed code, then
make the smallest fix (the rule is in [AGENTS.md: Conventions](https://github.com/asheshgoplani/agent-deck/blob/main/AGENTS.md#conventions)).
Say `fixed` only when the same reproduction passes on the fixed build and the test fails
on the affected build and passes on the fixed one. Keep all four receipts and the
`result.json` from [repro-contract.md](repro-contract.md).

While implementing:

- Every changed hunk should be exercised by some test; the correctness lens names
  untested hunks. If a hunk is untestable, say why in the body.
- Read the neighbouring code first and match it.
- Avoid the security tripwires listed in
  [contributing-security-self-scan.md](contributing-security-self-scan.md) and run its
  greps on your own diff.

### The fix-PR regression gate

`.github/workflows/fix-regression-gate.yml` runs on every PR. Its check is named
`Fix PR regression gate`.

- **A PR is a fix PR** when its title starts with `fix`, `bugfix` or `hotfix`
  (any case, with or without a colon or scope: `fix:`, `fix(ui):`, `Fix crash ...`), or
  when it closes an issue labelled `bug` (`Closes #n`, `Fixes #n`, `Resolves #n`, or an
  issue linked in GitHub). The `bug` label can come from the issue bot's keyword guess,
  so a PR that closes such an issue is a fix PR too.
- **Not asked for a test:** a PR that changes only docs (`docs/`, `documentation/`,
  `site/`, top-level `*.md`, `LICENSE`) or only `.github/`. Any other PR passes at once.
- **Step 1, has a test.** A fix PR must add lines to a test file: `*_test.go`, a file
  under `tests/`, `testdata/` or `__tests__/`, or a `*.test.*` or `*.spec.*` file.
  When it changes Go code, it must add or change a Go test function (`func TestXxx`).
- **Step 2, red on base, green on head.** The gate copies your changed test files onto
  the merge base and runs your changed Go tests there. At least one must fail by
  assertion on the base. A build or setup error on the base is not red. Every changed Go
  test must pass on your head. Non-Go tests count for step 1; step 2 checks Go tests only.
- **Trust.** The checker is built from the base branch, never from your PR. The step that
  runs your tests has no token.
- **How to pass.** Write the test through code that exists on the base (the path the user
  hit). A test that calls a function your fix adds does not build on the base, so it can
  never be red there.
- **Advisory.** A `## Siblings` section with `grep: <regexp>` lines lists the other places
  the same pattern lives ([AGENTS.md: Review rules](https://github.com/asheshgoplani/agent-deck/blob/main/AGENTS.md#review-rules-bug-classes-that-keep-coming-back),
  rule 1). The gate warns about files it finds that the section does not name.
- **`base-red-exempt`.** This label skips the gate. It counts only when a maintainer
  (admin or maintain permission) adds it; the log names who. Do not ask for it to get
  past a red gate. The maintainer adds it only with a reason line in a PR comment and a
  linked tracking issue for the missing test, and the PR body must then say how the fix
  was verified.

### Check your diff against the four review rules

Before running anything, reread your diff against
[AGENTS.md: Review rules](https://github.com/asheshgoplani/agent-deck/blob/main/AGENTS.md#review-rules-bug-classes-that-keep-coming-back):
fix the siblings, resolve the profile first, no byte cuts on display text, join what you
start. These bug classes keep coming back and review checks for each one.

## 5. Run the checks until green

Never run `go test` on your host. The container rule and the commands are in
[AGENTS.md: Safety rule](https://github.com/asheshgoplani/agent-deck/blob/main/AGENTS.md#safety-rule-tests-never-touch-a-real-home-or-your-tmux-server)
and [Build and check exactly as CI does](https://github.com/asheshgoplani/agent-deck/blob/main/AGENTS.md#build-and-check-exactly-as-ci-does).
With a PR body draft in a file (step 6), the pre-open loop is:

1. Run `self-check.sh pr-body.md` on the host (add `FULL_TESTS=1` for every package,
   `REPRO_REPORT=<result.json>` for a bug fix). It runs gofmt, vet and build, reports the
   sandboxed tests and the revert-check as WARN, prints the `docker run --rm ...` command
   to rerun it in a container, then the summary ending `Not ready yet: go test has not run`.
2. Run that command from the same checkout. It mounts the source and the body read-only,
   copies them to `/tmp/src`, sets `AGENTDECK_TEST_CONTAINER=1` with a throwaway `HOME`
   and `XDG_*` dirs, installs tmux if the image lacks it, and reruns the check there.
   `SELF_CHECK_IMAGE` overrides the default `golang:<go.mod version>` image.
3. Open only when that run ends with `Ready to open`. Already inside a disposable
   container? Run `self-check.sh` there directly; it detects the container.

Fix every FAIL. Resolve each WARN or explain it in the PR body: a stated imperfection
passes review, a silent one becomes a flag. A `REPRO_REPORT` must carry the `fixed`
verdict; the validator checks the manifest and its local artifacts, and never runs the
commands in it.

agent-deck's other checks, by what you changed:

| You changed | Run | Where |
|---|---|---|
| Go code | `make verify-docker` (gofmt, build, vet, golangci-lint, race tests, as CI) | host; it uses throwaway containers |
| Go code, quick | `make fmt`, `make lint`, `make build` | host (no tests) |
| Web UI (`internal/web/`, `tests/web/`) | `cd tests/web && npm ci && npx vitest run --maxWorkers=4` (what `make test-web-unit` runs, on 4 workers) | host |
| Web UI, end to end | `make test-web-e2e` (builds a fixture server and runs Playwright) | in a container, or leave it to CI |
| Contributor or CI scripts (`tests/ci/`) | `bash tests/ci/<name>.test.sh` or `node --test tests/ci/<name>.test.cjs` | host; they use stubs |

Never run `make test`, `make ci` or the lefthook `pre-push` hook on a host: all three run
`go test`.

## 6. Fill the PR body with `self-check.sh --pr-body`

The required headings, disclosure, intent, checklist and marker rules are in
[AGENTS.md: Pull request](https://github.com/asheshgoplani/agent-deck/blob/main/AGENTS.md#pull-request); a complete passing body is
[contributing-pr-body-template.md](contributing-pr-body-template.md).

`self-check.sh --pr-body pr-body.md` creates the draft from the PR template when it is
missing, writes the gate marker as the last line, then runs the full check. It needs
`node`. It lands with the `pr-check` change; until your checkout has it, copy the
template by hand. What it does and does not fill:

- **The AI box stays your human's claim.** The script proposes a box. Your human ticks
  it. Tool facts cannot show how much AI wrote.
- **Model and tool are captured, not typed.** It reads them from the agent-deck session
  or the environment and records where the model came from (`model_src`). With no
  source it writes `unsure`. Values must match `^[a-z0-9._-]{1,40}$`; anything else is
  dropped. Nothing else from the session is copied: no paths, hosts or account numbers.
- **You still write the words:** the problem, why, user impact, evidence, and the
  quoted ask from step 1.

The marker, as the last line:

    <!-- gate:ai=<human|assisted|authored> model=<value> model_src=<session|env|reported|none> tool=<value> agent-deck=<version> intent=<yes|no> -->

The older three-field marker (`gate:ai=... model=... intent=...`) is still accepted.
Until your checkout's `self-check.sh` has `--pr-body`, use that three-field form.

What trips agents:

- Copy the template headings exactly. The bot matches a `#` to `###` heading at line start,
  case-insensitively with punctuation and emoji ignored, skips headings inside code
  fences, and counts a section with nothing under it as missing. `self-check.sh` is
  stricter (`^## Heading`), so exact `## ` headings pass both.
- `## What actually bothered you`: paste the ask from step 1, quoted.
- `## Evidence`, inline: the repro verdict and receipts for a bug fix, before/after
  behaviour, the in-container test result, and the revert-check result ("reverting the
  fix makes TestX fail: <one line>"). Mock-only proof is not enough for user-visible
  changes.
- No `CRITICAL`/`URGENT`/`SECURITY` wording without a concrete reproduction; with
  scanner-style output and no repro it is a named slop signal. Real vulnerabilities go
  through `SECURITY.md` privately.
- The gate marker is the very last line and agrees with the checked box.

## 7. Read the bot comments and answer them yourself

- **Read every bot comment** (the PR check, CodeRabbit, CI annotations). Fix what is right.
  Where a comment is wrong, reply with the reason. Do not wait for the maintainer to
  relay it.
- **A body problem:** edit the PR description;
  the check reruns on edit and no commit is needed.
- **Review `needs-work`:** it arrives with 1-3 rank-up moves. Do exactly those, nothing
  else, and say so in a comment; the push triggers re-review.
- **Verdicts are SHA-bound:** any push voids the verdict on the old head. Batch fixes into
  one push, and never force-push over a reviewed SHA without saying what changed.
- **Questions about the code:** answer them yourself, substantively. The intent lens scores
  whether the author understands the change.
- **A misfire on a good-faith PR:** say so in a comment with the evidence. The maintainer
  fixes labels by hand and may add `bad-gate`, after which the bot leaves labels and comment
  alone.
- **Silence:** nothing auto-closes. A quiet PR that still needs something from you gets
  one reminder; a `keep-open` label suppresses it.
- **Merge** is always by the human maintainer, after clean reviews and green CI. A green
  gate is necessary, never sufficient. A declined diff with a real, well-evidenced problem
  may be reimplemented with credit to you.
- **Landing** (maintainer, when the CHANGELOG entry is written): cite the issue number
  (#N) in the version's `### Fixes` (or `### Fixed`) bullet, e.g. `- Fork hung (#123, #456)`;
  that is how a reporter learns it is fixed. `agent-deck whats-new` and `feedback mine` read
  that section to show "Your report #N: fixed in vX".
  Every user-visible change adds one plain line under `## [Unreleased]` in CHANGELOG.md at
  landing; the release moves them under its version (`make changelog-release VERSION=X.Y.Z`).

## 8. What the `pr-check` bot returns, and how to fix it

The `pr-check` bot reads the PR body and the file list. It never runs your code. When
something is wrong it **returns** the PR: the `returned` label, one comment that names each
problem with its fix (kept up to date), and a red `pr-check` check. Fix the items and the
check reruns on the next push or body edit. Nothing auto-closes; only a human closes a PR.
For its first week the bot is advisory: it adds the `would-return` label and the comment,
and its check stays green. Fix the items anyway.

| It says | Fix |
|---|---|
| A required section is missing or empty | Copy the template headings exactly and fill each one (step 6). |
| AI disclosure: zero or several boxes ticked | Tick one box, and only that one. |
| Intent is empty | Quote the human ask under `## What actually bothered you` (step 1). |
| Model is missing | Name the model, or write `unsure`. `self-check.sh --pr-body` fills it. |
| Too big for a first PR | Split it, or agree the shape in the issue and ask for `size-ok` (step 3). |
| File count does not match | GitHub lists at most 3,000 files per PR, so the PR is larger than the check can see. Split it. |
| Generated files | Remove build output and junk: binaries, `*.pyc`, `__pycache__/`, `*.log`, `.DS_Store`, coverage files. Add them to `.gitignore` if needed. |
| No pr-ready evidence, or a step did not pass | Run `make pr-ready PR_BODY=pr-body.md`, fix what it lists, and paste the body it writes. |
| The evidence is from an older commit | Re-run `make pr-ready` on the current head (a note while advisory, a return once enforced). |

**Held, not returned.** A PR from a fork that changes `.github/` (workflows, `CODEOWNERS`),
`install.sh`, release files or the `Makefile` gets the `maintainer-review` label. It waits
for the maintainer to read it. Security fixes there are welcome; there is nothing to fix on
your side.

## Never

- Claim AI-free authorship when a model wrote the code, or leave the model unnamed
  (`unsure` is a valid answer).
- Check a checklist box that is not true.
- Run agent-deck tests against a real `$HOME` or on your host.
- Edit `CHANGELOG.md`, or fold `.github/` changes into an unrelated PR.
