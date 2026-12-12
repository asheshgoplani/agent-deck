# GitHub Actions workflows

This directory holds the CI/CD gates and automation for agent-deck. After the
v1.7.42 audit (#682), every workflow here is either (a) green on main, (b)
green when its trigger path fires, or (c) explicitly alert-only off the PR
path. No PR should merge with a red check unless the failure is a real,
actionable regression.

## Active PR gates (block merge)

The `main-protection` ruleset requires exactly these four status check
contexts on the current tip of every PR. The context name is the **job id**
(or the job's `name:` when one is set), so renaming a job here silently drops
it from the gate; keep the ruleset and this table in lockstep.

| Context | Workflow (job) | What it gates |
|---|---|---|
| `intake` | `pr-intake.yml` (`intake`) | PR description format against the contract in `.github/INTAKE.md`: required headings, one AI-disclosure box, a real "What actually bothered you" section. Labels `intake:clean` or `needs-info` and posts one comment; it never closes or requests changes. The job itself exits green in both outcomes, so what the ruleset enforces today is that `intake` has reported on the current tip; a `needs-info` body is surfaced by label and comment for the human merger. `edited` events sent by a bot (CodeRabbit rewriting its summary in the body) are skipped in their own concurrency group, so they never cancel a real run; the comment it updates must be its own `github-actions[bot]` comment, never another bot's. |
| `Full test suite (PR gate)` | `go-test.yml` (`full-test-suite`) | The full race suite (`gotestsum`, `-race ./...`, in parallel shards) on every PR; `release.yml` calls the same workflow, no path filter, short-circuiting when the diff touches nothing Go-related. A version-only release PR (only `CHANGELOG.md` and the `var Version` line of `cmd/agent-deck/main.go`, parsed from the patch) whose base sha has a green push run with every shard green skips the shards; the `version-only` job (build, vet, binary version, changelog heading, version, release and update-path tests) gates it instead (`.github/scripts/version-only-diff.sh`, run from the base sha so a PR cannot edit its own verdict, ASK-161). The gate fails when the `changes` job did not succeed. |
| `golangci` | `golangci-lint.yml` (`golangci`) | `golangci-lint` over the whole module. |
| `analyze` | `codeql.yml` (`analyze`) | CodeQL security analysis of the Go code. |

Any other red on a PR is either a pre-release workflow (see below) or a bug:
file an issue and fix it, don't merge through it.

## Runs on PRs but does not block

These run on pull requests and are worth reading when red, but the ruleset does
not require them. A path-filtered workflow cannot be a required check: when the
PR touches none of its paths it never reports at all, and a required context
that never reports blocks the merge forever (see the header comment in
`go-test.yml`).

| Workflow (job) | Trigger | Why it does not block |
|---|---|---|
| `session-persistence.yml` | PR touching tmux/session lifecycle paths, or `workflow_dispatch` | Path filter. Runs the eight `TestPersistence_*` tests (race-detector on) plus `scripts/verify-session-persistence.sh` end-to-end. Covers the class of bug where a single SSH logout destroys every managed tmux session on Linux+systemd. See the "Session persistence: mandatory test coverage" section in the root `CLAUDE.md`. The same tests also run inside `Full test suite (PR gate)`, which is required. |
| `pr-check.yml` (`pr-check`) | Every non-draft PR (`pull_request_target`: opened, edited, reopened, synchronize, ready_for_review, labeled, unlabeled) | Not a ruleset context yet: it starts advisory. Rules live in `.github/scripts/pr-check.mjs`, the same file `self-check.sh --pr-body` runs locally. It returns an incomplete outside PR (template headings, one AI box, intent, model line; size over 50 files or 3,000 added non-test, non-doc lines from an author with no merged PR and no linked `size-ok` issue in this repo; a file list GitHub truncated; generated or binary junk; a missing, malformed or failing `make pr-ready` evidence line, which is a contributor claim and never trusted over CI) with one kind comment. Evidence from an older commit than the PR head is a note while advisory and a return in enforce mode. Fork PRs touching `.github/`, CODEOWNERS, `install.sh`, release scripts or a Makefile (`Makefile`, `makefile`, `GNUmakefile`) get the `maintainer-review` label (a hold). Owners, members, collaborators, bots and `bad-gate` are only logged. Repo variable `PR_CHECK_MODE` unset (or anything but `enforce`): label `would-return`, a neutral `pr-check (advisory)` check run, the job stays green. `PR_CHECK_MODE=enforce`: label `returned` and the job fails. It never closes a PR or converts it to draft. Metadata only: it checks out the base branch's `.github/scripts` (sparse, no persisted credentials), never PR code. Tests: `tests/ci/pr-check.test.mjs` and the pr-ready kit's `tests/ci/pr-ready.test.sh`, run by `pr-check-tests.yml`. |
| `lighthouse-ci.yml` | PR touching `internal/web/**`, `.lighthouserc.json`, `tests/lighthouse/**`, or the workflow itself; also re-runs on `labeled` / `unlabeled` so the override below is reactive | Path filter. Two-layer Lighthouse gate against `agent-deck web --no-tui`: (1) absolute thresholds in `.lighthouserc.json` (`total-byte-weight`, `resource-summary:script:size`, `cumulative-layout-shift` as hard error; FCP/LCP/TBT/Speed Index as soft warn); (2) bundle-delta gate (`tests/lighthouse/compare-deltas.mjs`) that fails if a single PR grows `total-byte-weight` or `script:size` by more than 5% vs the base ref. Reinstated in v1.7.70 after the `--no-tui` flag fixed the bubbletea/headless-CI start failure that disabled the gate in v1.7.42. **Maintainer override on the delta gate**: apply the `lighthouse-regression-acknowledged` label (auto-created by the workflow) to acknowledge an intentional regression; the workflow re-runs on the `labeled` event and the check turns green. The absolute thresholds in layer (1) do not participate in the override. |
| `go-test.yml` (`native-ssh`, `native-ssh-macos`) | Every PR, but skipped unless the `changes` job reports Go-relevant files (same answer the shards use) | Not a ruleset context. Runs `scripts/ci-native-ssh.sh` against a real sshd on Linux and macOS and uploads the evidence artifact. Despite the "Required" in the job display name, only `Full test suite (PR gate)` from this workflow is in the ruleset. |
| `contributor-docs.yml` | PR touching `.coderabbit.yaml`, `CONTRIBUTING.md`, `AGENTS.md`, `.github/INTAKE.md`, this README, `skills/agent-deck/references/contributing*.md` or its two tests | Path filter. Checks that every relative link and `#anchor` in the contributor docs resolves (`tests/ci/doc-links.test.cjs`), and that every `.coderabbit.yaml` key is in CodeRabbit's schema, with bots and the maintainer's own PRs skipped and no PR body edits (`tests/ci/coderabbit-config.test.sh`). CodeRabbit ignores an unknown key silently; that is how the old `reviews.ignore_users` list never applied. |
| `workflow-lint.yml` (`lint`) | PR or push to `main` touching `.github/workflows/**` or `.github/actions/**`; `workflow_dispatch` | Not a ruleset context (path filter). Installs actionlint 1.7.7 and zizmor 1.33.1 from their release tarballs, checked against hard-coded sha256 sums. actionlint over every workflow must pass. On a PR, zizmor (`--min-severity low`) runs over the workflow files the PR changes and fails on any finding. On push and dispatch it reports over every workflow as an advisory summary. The only accepted ignore is an inline `# zizmor: ignore[...]` with a reason, used for the intended `pull_request_target` triggers. |
| `go-test.yml` (`comms-matrix`, calling `comms-matrix.yml`) | PRs touching inbox/comms/notify/hook production paths (`internal/comms/**`, `internal/session/{comms_,inbox,idle_exit_notify,notify_,unowned_inbox,recall_notify,transition_daemon,transition_notifier}*`, `cmd/agent-deck/{inbox_,notify_,conductor_notify_,remote_drain_,msg_,hook_handler}*`, `internal/core/session_stop_drain*`) or the rig (`tests/comms_matrix/**`, `comms-matrix.yml`, `docs/comms-test-matrix.md`, `sandbox/Dockerfile`); every Go push to main; nightly via `comms-matrix.yml`'s own schedule | Enforcing (`advisory: false`): feeds `Full test suite (PR gate)` whenever `changes.outputs.comms == 'true'` and `shards_only != 'true'`. Unrelated PRs skip it. |
| `flake-gate.yml` (`gate`) | Every PR (`pull_request`: opened, synchronize, reopened, ready_for_review, labeled, unlabeled) | Mode 1 defect-prevention gate. Builds `scripts/check-flake-gate` from the base branch tip (`trusted`), checks maintainer-only `flake-gate-exempt` with a read-only token, then runs every added or modified Go test function in the PR under `go test -race -count=3` with zero retries in a tokenless step with an isolated `HOME`. PRs that change no Go tests pass at once, so this can be a required check. |
| `approve-fork-runs-tests.yml` | PR touching any workflow, `approve-fork-runs.sh` or its tests, the Makefile or a `package.json`; nightly; `workflow_dispatch` | Path filter. Tests the fork-run approval script against a stub `gh`, that the report workflow can never pass `--approve` and has no write permission, and that every repo-local file a workflow `run:` step invokes (npm steps included: their package manifest, lockfile and npm scripts) or names under `with:` is in the script's `SENSITIVE_RE`, so a new CI script cannot become auto-approvable unnoticed. |

### Advisory suites kept off the PR critical path

Shared GitHub-hosted runners are the bottleneck on a PR, so suites that are
not ruleset contexts and whose path filter used to match most Go changes now
run on a PR only when their own files change. The code they cover is checked
after merge (push to main) and nightly:

| Workflow | On a PR | After merge |
|---|---|---|
| `structure-advisory.yml` | the workflow itself | push to main (measures the pushed commit against the previous one) |
| `functional-check.yml` | `tools/funccheck/**`, the workflow | push to main on the old paths, nightly |
| `bench-fleet.yml` | `tools/bench/**`, `bench/**`, the workflow | push to main on the old paths, nightly |
| `release-snapshot.yml` | `.goreleaser.yml`, `release.yml`, the workflow | push to main on the old paths, nightly |
| `govulncheck.yml` | `go.mod`, `go.sum`, the workflow | every push to main, nightly |

The narrowly path-filtered suites (`eval-smoke`, `session-persistence`,
`perf-smoke`, `tmux-systemd-user-acceptance`, `runtime-health-acceptance`,
`web-tests`) keep their PR filters and gain a nightly run as a backstop.

## Release automation (tag-triggered)

| Workflow | Trigger | What it does |
|---|---|---|
| `release.yml` | push tag `v*` | Validates the tag matches `cmd/agent-deck/main.go`'s `Version`, gates on a green race suite for the tag commit (the `reuse` job reuses a green `Go tests` run on that commit, or on the release PR head with the same tree and parent, including a version-only release PR run on a fully green base (rule R); otherwise the `tests` job runs the `go-test.yml` shards on the tag), runs the blocking eval harness beside it (integration tests run beside it too, informational), runs `goreleaser --clean` to build Darwin/Linux × amd64/arm64 tarballs into a **draft** release, asserts the four tarballs + `checksums.txt` landed, verifies every tarball against its published SHA-256, signs SLSA build provenance — and only then publishes the release. Finally it pushes the Homebrew formula, best-effort. Replaces the pre-#332 manual `make release-local` step. |
| `homebrew-verify.yml` | `workflow_run` after `release.yml` completes successfully, or `release: published` when a release is published by hand (plus weekly cron, `workflow_dispatch`, and PRs touching install docs) | Probes the live tap: formula exists, its version matches `/releases/latest`, and every URL in it resolves. Moved off the tag-push trigger in #1759 because it used to race the release it was verifying. |

### The release tests the tag commit once, in the PR-gate shards (#2929)

`release.yml` does not keep its own copy of the suite. Its build waits on one
of two verified answers for the commit the tag points at (`ref-check` resolves
it and the build step refuses any other checkout):

- **Reuse.** `scripts/ci/release-test-reuse.sh` (the `reuse` job) looks for a
  `Go tests` run that already passed on the same code: the `push` run on main
  for the tag commit itself, or the `pull_request` run for the same-repository
  PR that was squash-merged as the tag commit, when that PR head has the tag
  commit's tree *and* its parent (so GitHub's test merge added nothing). The run
  must be a success whose `Full test suite (PR gate)` job and every
  `Test shard (...)` job concluded success on the latest attempt. A candidate
  still running is waited for up to 20 minutes. The reused run's URL is in the
  job summary. Rule R (ASK-164): that same-tree PR run also counts when it was
  a version-only release PR run (shards skipped, `Version-only release check`
  and the gate green) and, checked again by the release, the tag commit's
  parent has a push run on main with the gate and every shard green and the
  parent's own `.github/scripts/version-only-diff.sh` says parent..tag changes
  only the `Version` line and `CHANGELOG.md`. A merge commit, any other change,
  a base without the detector or without a fully green push run takes the
  shards. Tested by `tests/ci/release-test-reuse-version-only.test.sh`.
- **Run.** Anything else (no candidate, a red one, an API error, the deadline)
  runs `go-test.yml` itself as the `tests` job with `shards_only: true`: the
  same shards, invocation and package list as a PR, without the comms matrix
  and native SSH jobs, which are not ruleset checks.

`reuse` can only skip a duplicate run; it never fails or passes the release by
itself. The eval harness (`eval_full` tier, which no PR workflow runs) stays
blocking in its own job; the integration tests stay informational. A manual
dispatch must use the tag as its ref (`gh workflow run release.yml --ref vX -f
tag=vX`), because the shards check out the run's ref.

### The release is published last, and only once (#1759)

Assets are attached to a **draft** (`release.draft: true` in `.goreleaser.yml`) and
`release.yml`'s `Publish release` step is the only thing that ever makes a
release visible — after asset presence and checksum verification pass. If any
step fails, the draft is never published, so `agent-deck update`, `brew`, and
`agent-deck remote update` keep resolving the previous good release instead of
an empty one. A leftover draft is adopted by the next run of the workflow for
that tag (`release.use_existing_draft: true`), and assets the failed run already
uploaded are replaced rather than failing the re-run with `422 already_exists`
(`release.replace_existing_artifacts: true`).

**Cutting a release therefore means pushing the tag — nothing else.** Never
create the GitHub release yourself, and never with `gh release create` without
`--draft`: GoReleaser copies the draft flag of a release that already exists, so
a pre-published release stays public and asset-less for the whole ~11-minute
build (exactly what broke v1.10.10 and v1.10.11). `release.yml` now forces such
a release back to draft before building, but that safety net exists to catch
mistakes, not to be relied on.

### Provenance is signed before publishing; the tap is pushed after (#1760, #1763)

The tail of `release.yml` is ordered deliberately:

1. **Attest build provenance** — signs the verified artifacts. It runs *before*
   publishing so provenance is a precondition of a release being visible. If
   signing fails, the draft is never published and nobody is handed an
   artifact that `gh attestation verify` cannot check (SECURITY.md advertises
   exactly that command).
2. **Publish release** — the one place a release becomes visible.
3. **Update Homebrew tap formula** — `continue-on-error: true`. Best effort, and
   after publishing because the formula's download URLs only resolve once the
   release is public.

GoReleaser used to push the tap itself, in the middle of `goreleaser release`.
That put a third-party package manager in the release's critical path: when
`HOMEBREW_TAP_GITHUB_TOKEN` started returning `401 Bad credentials`, the
GoReleaser step failed and **every step after it was skipped**, so v1.10.9,
v1.10.10 and v1.10.11 shipped with no SLSA provenance at all (#1760). Now
`brews.skip_upload: true` in `.goreleaser.yml` makes GoReleaser stop at
generating `dist/homebrew/Formula/agent-deck.rb`, and the workflow owns the push.

The tap step cannot fail a release, but it is not silent either: it emits a
`::warning::` annotation plus a job summary with recovery commands, and it
refuses to push unless the generated formula's version matches the tag and all
four of its `sha256` values match the release's verified `checksums.txt` — a
formula with a stale checksum breaks `brew install` for everyone. A red-but-
ignored tap step on a green release means the tap needs attention (usually the
token), not that the release is bad.

| `pages.yml` | every push to `main` (a release lands on main, so releases redeploy), or `workflow_dispatch` on main | Builds agent-deck.com from the repo (`tools/docsgen -site` + Hugo pinned and sha256-checked in `scripts/install-hugo.sh`) and deploys it to GitHub Pages. Both jobs refuse any ref but `main`; actions pinned by commit; the build job has `contents: read` only, the deploy job only `pages: write` and `id-token: write`. |
| `docs-sync.yml` (`Docs in sync with code`, `Website builds`) | every PR, push to `main`, merge queue | Fails when generated docs are stale or hand-written docs name commands, flags, config keys or tools the code does not have (`go run ./tools/docsgen -check`; fix with `make docs`), and checks the site builds. No path filter, read-only token, so it can be added to the ruleset. |

## Notification-only (no gate, no build)

| Workflow | Trigger | What it does |
|---|---|---|
| `issue-intake.yml` | issue opened | Adds `triage` plus one advisory type label (`bug`, `feature`, `documentation`, `question`) from a keyword heuristic, only when the issue has no labels at all. Never removes labels, never comments. Needs no secret. (#2128) |
| `ci-stalled-notify.yml` | `workflow_run` for `Go tests`, `golangci-lint`, `CodeQL` from PR runs only: `requested` events already concluded `action_required` (a held fork run emits only `requested`) and `completed` events; plus a `selftest` job on PRs touching it | When a gating run for an open PR's current head is `action_required` (fork PR waiting for "Approve and run"), adds the `ci:awaiting-approval` label (created on first use) and posts `CI needs approval: #<n>` to the same ntfy topic; removes the label only when no gating run for that head is still waiting. Stale events for an older head are ignored. Never comments on the PR. (#2130) |

`ci-stalled-notify.yml` expects `secrets.NTFY_TOPIC` to be set on the repo. None of these block
anything; they can fail silently without affecting merges.

`pr-notify.yml` and `issue-notify.yml` were deleted. They had been disabled on
GitHub for months, and `pr-notify.yml` ran on `pull_request_target` with the
`NTFY_TOPIC` secret, a trigger any fork PR can fire.
`tests/ci/notify-workflows.test.sh` keeps them gone and fails if any
`pull_request_target` workflow references a repository secret.

## Merge automation (no gate, no build)

| Workflow | Trigger | What it does |
|---|---|---|
| `dependabot-automerge.yml` | `pull_request_target` opened or synchronized, for a PR that `dependabot[bot]` opened from a branch of this repo (gated on the PR author and head repo, never on the spoofable `github.actor`) | Enables GitHub auto-merge (squash) on Dependabot PRs whose `dependabot/fetch-metadata` update-type is `semver-patch` or `semver-minor` and that touch nothing under `.github/`. The file list comes from the paginated `pulls/N/files` API and must match the PR's `changed_files` count; an API error, a mismatch or an empty list leaves the PR on the normal review path. If a later push makes the PR stop qualifying, it turns auto-merge off again. It never approves the PR and never bypasses the ruleset: the merge still waits for the required human review and the four required checks (`intake`, `Full test suite (PR gate)`, `golangci`, `analyze`). Major bumps and `.github/` changes are skipped and keep the normal review path (#2131). |

## Schedule-only (alert-only, not a PR gate)

| Workflow | Trigger | What it does |
|---|---|---|
| `weekly-regression.yml` | Sunday 00:00 UTC cron, or `workflow_dispatch` | Runs the Playwright visual-regression suite (`tests/e2e/pw-visual-regression.config.ts`) and Lighthouse CI (`.lighthouserc.json`) against a freshly built `agent-deck web` server. On failure, opens or appends to a single `Weekly regression check: … [date]` issue labelled `regression,automated` (idempotent — no duplicate issues on back-to-back failures). **Alert-only** — does not block any PR. |
| `needs-info-nudge.yml` | Daily 06:00 UTC cron, or `workflow_dispatch` | Day-10 step of the intake silence ladder (#2132). For each open PR labelled `needs-info` (and not `keep-open`) whose last activity (PR update, last commit, last author comment) is older than 10 days, posts one gentle reminder comment linking `.github/INTAKE.md`. Idempotent via the `<!-- needs-info-nudge -->` marker. **Comment-only**: no label changes, no closing. |
| `approve-fork-runs.yml` | Every 30 minutes (`7,37 * * * *`), or `workflow_dispatch` (no inputs) | **Report only, never approves.** Runs `scripts/maintainer/approve-fork-runs.sh` from the default branch as a dry run (no arguments, so never `--approve`) and writes the table of fork PRs whose CI runs wait at GitHub's "Approve and run" hold to the job summary, one class per PR and why: safe, SENSITIVE (touches a CI-sensitive path; approved maintainer-side only with `--include <pr>`) or UNCERTAIN (cannot be classified; never approved, `--include` or not). Approvals run maintainer-side, on a schedule, with the maintainer's own gh login: `scripts/maintainer/approve-fork-runs.sh --approve --log <file>` from a default-branch checkout (GitHub API calls only, never checks out or runs fork code); this workflow is the visible report of that run. The script approves a run only when its event is `pull_request`, it is on the current head of an open fork PR, it comes from that PR's own head repository and branch, and the PR touches nothing in the script's `SENSITIVE_RE` (`.github/`, any Makefile, lint and release config, `go.mod`/`go.sum`/`go.work` at any depth, `lefthook.yml`, `install.sh`, `CHANGELOG.md`, CI and release scripts, `tests/ci/`, package manifests, lockfiles, `.npmrc` and `.nvmrc` at any depth, every repo-local file a workflow runs, and files a workflow hands to an action under `with:`). The files are checked twice: the PR's own list and the compare of the exact head commit, so a force-push in between cannot swap the list. A PR whose file lists cannot be read in full, whose head commit is also the head of another open PR from the same fork, or of a closed PR from the same fork branch, is UNCERTAIN and held; held PRs wait for the owner. The built-in `SENSITIVE_RE` always applies: the `SENSITIVE_EXTRA_RE` environment variable (or `SENSITIVE_RE`, its old name) can only add patterns, and an invalid one stops the script before any API call. A manual dispatch from any ref other than the default branch (full `refs/heads/` ref compared) is skipped. Trust model: the job runs only base-branch code and GitHub API reads with a read-only token (`actions: read`, `pull-requests: read`, `contents: read`, no secrets) and never checks out fork code. Its tests run in `approve-fork-runs-tests.yml` on any PR touching a workflow, and nightly. |

> **Note on the v1.7.70 fix:** the bubbletea cancel-reader failure that broke
> `agent-deck web` on headless CI (`error creating cancelreader: bubbletea:
> error creating cancel reader: add reader to epoll interest list`) is fixed
> by the `--no-tui` flag added in v1.7.70. Both `lighthouse-ci.yml` (PR-time)
> and `weekly-regression.yml` now invoke the binary with `--no-tui`, which
> skips the TUI init while keeping the HTTP server. The Playwright
> visual-regression step in `weekly-regression.yml` benefits from the same
> flag — the test server now binds reliably on every Sunday run.

## Deliberately removed in v1.7.42 (#682), partially reinstated in v1.7.70

In v1.7.42 these PR gates were deleted because they were red on every run and
were teaching the team to ignore red checks. The shared root cause — the
bubbletea cancel-reader failing on headless CI — was fixed in v1.7.70 by the
`--no-tui` flag on `agent-deck web`. The Lighthouse gate has been reinstated;
visual-regression is still pending its own re-baseline of screenshot
fixtures.

| Workflow | Status |
|---|---|
| `lighthouse-ci.yml` | **Reinstated in v1.7.70.** Listed under "Runs on PRs but does not block" above. Thresholds re-baselined against the current webui bundle (`./tests/lighthouse/calibrate.sh` output) and the `--no-tui` flag is wired through `.lighthouserc.json`, `tests/lighthouse/*.sh`, and `weekly-regression.yml`. |
| `visual-regression.yml` | **Still removed.** The server-start issue is fixed by `--no-tui`, but the screenshot baselines under `tests/e2e/visual/__screenshots__/` were never re-baselined and the suite still flakes on shared runners. The same matrix continues to run weekly via `weekly-regression.yml` (now reliably, since `--no-tui` lets the server bind). |

Reach the repo at commits before v1.7.42 (`a4b7079^`) if you need the
original `visual-regression.yml` file. To reinstate it: re-baseline the
screenshots with `cd tests/e2e && npx playwright test --config=pw-visual-regression.config.ts --update-snapshots`,
then bring the workflow file back in the same PR.

## Adding a new workflow

1. The gate must be green on the first merged run. If you can't guarantee
   that, make it `workflow_dispatch`-only or `continue-on-error: true` until
   it is.
2. Add a row in this README.
3. Reference the CLAUDE.md section in the project root if the gate is
   mandatory (see `session-persistence.yml` for the pattern).
