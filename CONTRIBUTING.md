# Contributing to agent-deck

> **If you are an agent** opening a PR for a human, follow one checklist:
> [skills/agent-deck/references/contributing.md](skills/agent-deck/references/contributing.md).
> In short: quote the human ask, claim the issue, keep it small, write a red test first,
> run `self-check.sh` until green (tests run only in a container; it prints the
> `docker run` command), fill the body with `self-check.sh --pr-body`, and answer the bot
> comments yourself. The field contract is [.github/INTAKE.md](.github/INTAKE.md).
>
> **Before you open the PR, and before every push: `make pr-ready PR_BODY=pr-body.md`.**
> It runs build, vet, lint, the touched tests (in a container), the docs checks and, for
> a fix, the red test; you answer its self-review prompt; it writes the evidence into the
> body. `pr-check` returns the PR when that evidence is missing or a step did not pass.
> [What each step does](skills/agent-deck/references/contributing.md#the-one-step-before-opening-make-pr-ready).

Thanks for being here. agent-deck ships community fixes in nearly every release, and contributors like Pan Luo, dolbb, maxfi, and jerodvenemafm have already made the tool measurably better. We want your PR to be next.

This page tells you how the project actually works, what makes a PR land fast, and where to start. Contributing with an AI agent? Point it at the checklist in the box above.

## Start here

1. Read this page end to end: how the pipeline works, what makes a PR land fast, and the house rules (stated up front so nobody wastes effort).
2. Comment on an issue before starting work so we can tell you if someone (human or agent) is already on it.
3. Look for issues labeled [`good first issue`](https://github.com/asheshgoplani/agent-deck/issues?q=is%3Aissue+is%3Aopen+label%3A%22good+first+issue%22): curated to be small and self-contained. [docs/ROADMAP.md](docs/ROADMAP.md) has more ideas that are real but not yet scheduled, if you want to bring one of those to an issue.

## How this project works (the honest version)

agent-deck has one human maintainer and a fleet of AI agents that do the heavy lifting on intake. That is not a gimmick, it is the reason your PR does not sit for weeks:

- **Every PR gets validated within about a day.** The fleet applies your diff, builds it, runs the sandboxed test suite, and checks merge-cleanliness against main. You get a structured comment with the result.
- **Merges are always human.** The bar is: two independent AI reviews clean, CI green, and the maintainer lands it. No bot ever merges or closes a good-faith PR on its own.
- **A rejected diff is not a rejected idea.** If your code cannot land as-is but the problem is real, the fleet may reimplement the intent, and you get credit in the commit and changelog. What we value most is a well-evidenced problem.

## What makes a PR land fast

1. **A targeted diff.** One problem per PR. Small diffs validate in one pass. A first PR with more than 50 changed files, or more than 3,000 added lines outside tests and docs, is returned unless its linked issue has the `size-ok` label; agree the shape in the issue first.
2. **Tests.** New behavior needs a test. Run the suite sandboxed and only inside a container. This matters: agent-deck tests start real tmux servers and processes, so never run `go test` on your host. Run the contributor self-check, which refuses to run `go test` outside a container and prints the exact `docker run` command that reruns it, sandboxed tests included, inside a throwaway container:
   ```bash
   FULL_TESTS=1 skills/agent-deck/scripts/contributing/self-check.sh pr-body.md
   ```
3. **Evidence.** For behavior changes, show real output: a terminal capture, logs, or before/after behavior. Mock-only proof is not enough for changes users will feel.
4. **The human need behind the diff.** The single highest-signal thing you can write is one real sentence about what you were doing when you hit this. It is what separates a real fix from a speculative one, and it is the first thing a reviewer reads.
5. **A filled-in PR template.** Problem, why, user impact, evidence, disclosure. It takes five minutes and it is what the validation pipeline reads first.
6. **Perf evidence when you touch hot paths.** If your change affects `list`, `status`, `session output`, startup, or the tmux layer, include simple before/after timing evidence (even `time agent-deck list` runs). Regressions need a stated justification.

## Find issues in your own usage

Run [deck-retro](skills/agent-deck/references/retro.md) with a local time window and the
transcripts or logs you choose. It can inspect local Recall data too. The public
workflow has no configured remote hosts and performs no uploads or GitHub writes.
It keeps source evidence private and builds separate issue drafts in our
[bug report format](.github/ISSUE_TEMPLATE/bug.yml).

Drafts contain a synthetic minimal reproduction and generic environment facts.
They must not contain transcript content, personal file paths, hostnames, or
secrets. Review the exact draft before filing it yourself. Findings that cannot
be reproduced stay in the private report as `seen, not reproduced`.

For your own finding, the complete path is: find with deck-retro, reproduce with
deck-repro, review and file the issue yourself, then use its issue number for the
test-first fix below. Keep that number through verification and link it in the PR
(for example, `Fixes #123`). For an existing issue, start with its reproduction.
Both entry points use the same fix, verification, and contributor-credit flow.

## Reproduce and fix a bug

Use [deck-repro](skills/agent-deck/references/repro.md) with an issue, transcript
excerpt, or description. It is usable by any agent or human contributor and
requires no personal profiles or remote hosts.

1. Run the affected real binary in Docker or an isolated throwaway environment.
   Save the exact revision, commands, fixture, output, and exit status. State
   `reproduced` or `not reproduced`; infrastructure failures do not prove a bug.
2. Write a regression test from the reproduction. Observe its expected failure
   on the affected revision before changing production code.
3. Make the fix, rebuild, and rerun the same reproduction and regression test.
   Report `fixed` only when both pass on the fixed build and the test has a
   recorded behavioral failure on the affected build.
4. Open a PR under your own contributor identity using the existing
   [PR body template](skills/agent-deck/references/contributing-pr-body-template.md).
   Use a capable coding model if helpful, disclose it, and retain contributor
   authorship and credit. Include the evidence with sensitive data removed. If the original
   symptom cannot be exercised, state the remaining gap instead of claiming it
   fixed. The contributor self-check remains an additional gate.

The **fix-PR regression gate** (`.github/workflows/fix-regression-gate.yml`) checks
step 2 on every PR. A PR is a fix PR when its title starts with `fix`, `bugfix` or
`hotfix`, or when it closes an issue labelled `bug`. Such a PR must change a test file,
and at least one of its changed Go tests must fail on the merge base and all must pass on
the branch. Docs-only and `.github/`-only PRs are not asked for a test. The
`base-red-exempt` label skips the gate only when a maintainer adds it, with a reason and
a tracking issue. Details: [step 4 of the checklist](skills/agent-deck/references/contributing.md#4-write-a-red-test-first).

## Your first contribution

Good places to start:

- **Issues labeled [`good first issue`](https://github.com/asheshgoplani/agent-deck/issues?q=is%3Aissue+is%3Aopen+label%3A%22good+first+issue%22).** Curated to be small and self-contained.
- **Tool integrations.** Readiness and preset patterns for your favorite agent CLI (see `internal/session/` presets for examples).
- **Docs fixes.** Always welcome, always fast to land.

Comment on an issue before starting work so the fleet can tell you if someone (human or agent) is already on it.

## AI-assisted PRs

Welcome, with equal standing, on three conditions: say so in the PR description, include your validation evidence, and be able to answer questions about the code. Undisclosed bulk-generated PRs get closed.

Tell us **which model** in the PR's AI-disclosure section (`claude-opus-4-x`, `gpt-5-codex`, ...). It is a quality signal, not a filter: newer models land clean often, and knowing the model helps us weight and speed up your review. `unsure` is a fine answer.

## Routing

- **Bugs**: open a bug report issue (the form asks for version, repro, and redacted logs, because that is what triage needs).
- **Features**: open a Discussion first. Features that arrive as surprise PRs take longer, not shorter.
- **Questions and setup help**: [Discussions](https://github.com/asheshgoplani/agent-deck/discussions) or the [Agent Deck Discord](https://discord.gg/e4xSs6NBN8), not issues. It keeps the tracker actionable.
- **Security issues**: the private advisory route in [SECURITY.md](SECURITY.md), never a public issue or PR.

## House rules, stated up front so nobody wastes effort

- Maximum 5 open PRs per author at a time.
- Do not edit CHANGELOG.md in your PR; entries are added at landing time.
- Off-topic bulk-content PRs (generated content dumps, mass file additions unrelated to the project) get one kind decline and are closed.
- Keep "Allow edits from maintainers" enabled so urgent fixes can be taken over the line for you.

---

## Development setup

### Prerequisites

- Go 1.26.11
- tmux
- Make

### Getting the code

```bash
git clone https://github.com/YOUR_USERNAME/agent-deck.git
cd agent-deck
git remote add upstream https://github.com/asheshgoplani/agent-deck.git
```

### Building

```bash
make build      # Build binary to ./build/agent-deck
make test       # Run tests: only inside a container with a sandboxed HOME (see above), never on your host
make lint       # Run golangci-lint at the pinned version (fetched with go run; no install needed)
make fmt        # Format code
make verify-docker  # Reproduce the CI Go checks in Docker (needs only Docker)
```

### Reproducing CI locally

`make verify-docker` runs `scripts/verify-docker.sh`, which repeats the CI Go checks in throwaway Docker containers: gofmt, `go build`, `go vet`, golangci-lint with the repo's `.golangci.yml`, and the race test suite through gotestsum with the same flags as the `Full test suite (PR gate)` job. The PR gate's shared state ordering proof (`scripts/ci-shared-state-proof.sh`) is not part of it. The Go, golangci-lint and gotestsum versions are read from `go.mod`, the `Makefile` and `.github/workflows/go-test.yml`, so the script pins nothing itself and follows those files when they are bumped. Tests run as a non-root user with a fresh `HOME`, and the source tree is mounted read-only, so your own agent-deck state is never touched. Each stage prints `STAGE <name> OK` or `STAGE <name> FAIL`, and the run ends with `VERIFY_RC=<n>`.

```bash
make verify-docker                                                    # every stage
make verify-docker VERIFY_ARGS="--stages gofmt,build,vet,lint"         # skip the tests
make verify-docker VERIFY_ARGS="--stages test --pkgs ./internal/session/..."
```

Run it before pushing when you touch Go code: lint findings such as gosec or staticcheck reports otherwise only show up in CI.

### Running locally

```bash
make dev        # Run with auto-reload (requires 'air')
# or
make run        # Run directly
```

### Debug mode

```bash
AGENTDECK_DEBUG=1 agent-deck
```

## Docs stay in sync with the code

Some docs come from the code, and CI checks the rest against it (`tools/docsgen`, the
`Docs sync` workflow). One command fixes what can be fixed automatically:

```bash
make docs          # regenerate docs/reference/cli.md and config-keys.md, then report drift
make docs-check    # what CI runs: fail on any drift, change nothing
```

- **Changed a command, subcommand, flag or help text?** Run `make docs` and commit
  `docs/reference/cli.md`. It is every command's `--help`, crawled from a fresh build of the
  binary in a temporary HOME (version string and paths scrubbed).
- **Added a config key?** Document it in `skills/agent-deck/references/config-reference.md`,
  then `make docs` (it rewrites `docs/reference/config-keys.md`). Keys that were undocumented
  when the check began are listed in `tools/docsgen/undocumented-config-keys.txt`; that list
  only shrinks. Never add a line to it.
- **Added a built-in tool?** Give it a row, with its `-c` name, in the table in
  `docs/guide/tools.md`.
- **A doc names a command or flag that does not exist?** The check prints file:line. Fix the
  doc. For text that only looks like a command (quoted output, a proposal, a diagram), put
  `<!-- docsgen:ignore -->` on the line before it, or wrap a block in
  `<!-- docsgen:ignore-start -->` / `<!-- docsgen:ignore-end -->`.

The website at agent-deck.com is built from the same files on every push to main
(`website/README.md`; `make site` builds it locally).

## Local-only files (per-developer)

The root `AGENTS.md` and `CLAUDE.md` are tracked: they are the shared instructions for
contributors' coding agents. Keep personal notes out of them. A few paths are left for
each developer's own copy:

- `CLAUDE.local.md` — your own Claude Code notes (Claude Code reads it next to `CLAUDE.md`)
- `.planning/` — local scratch directory for design docs and drafts

If you use these locally, add them to your own per-clone exclude list:

```bash
cat >> .git/info/exclude <<'EOF'
CLAUDE.local.md
.planning/
EOF
```

`.git/info/exclude` is local to your clone (never committed) and works exactly like `.gitignore`.

## Branch naming and commits

- `feature/description`, `fix/description`, `perf/description`, `docs/description`, `refactor/description`
- Clear conventional messages: `feat: ...`, `fix: ...`, `docs: ...`, `refactor: ...`
- Run `make fmt` and `make lint` (or `make verify-docker` for the full CI set) before pushing; CI enforces gofmt.

## Project structure

```
agent-deck/
├── cmd/agent-deck/     # CLI entry point
├── internal/
│   ├── ui/             # TUI components (Bubble Tea)
│   ├── session/        # Session & group management
│   └── tmux/           # tmux integration, status detection
├── tests/              # e2e, eval harness, capability tests
├── .github/workflows/  # CI/CD
└── Makefile            # Build automation
```

## Approving first-time contributor CI (maintainers)

GitHub holds workflow runs from first-time fork contributors at "Approve and run". `scripts/maintainer/approve-fork-runs.sh` lists every held run on the current head of an open fork PR and marks PRs that touch CI plumbing (`.github/`, any Makefile, lint and release config, `go.mod`/`go.sum` at any depth, package manifests and lockfiles, `.npmrc`, `.nvmrc`, `lefthook.yml`, `install.sh`, CI and release scripts, `tests/ci/`, and every other repo-local file a workflow runs) as SENSITIVE. A PR it cannot classify (its file list cannot be read in full, its head moved while checking, another open or closed PR shares its head commit) is UNCERTAIN. It is a dry run by default. Approvals run maintainer-side, on a schedule, with the maintainer's own gh login: `scripts/maintainer/approve-fork-runs.sh --approve --log <file>` from a default-branch checkout (GitHub API calls only; it never runs fork code locally). `.github/workflows/approve-fork-runs.yml` runs the same script every 30 minutes as a read-only dry-run report in the job summary; it never approves. `--approve` approves the safe PRs only; a SENSITIVE PR is approved only with `--include <pr>` after you have read its diff; an UNCERTAIN PR is never approved by the script, even with `--include` (approve it by hand in the GitHub UI after checking it), and `--pr <n>` limits the run to one PR. Runs on superseded heads are never approved. Approved fork runs still get a read-only token and no repository secrets.

## Cutting a release (maintainers)

Before pushing a `v*` tag, run `make release-ready` (`scripts/release-readiness.sh`) on the exact commit you tag. It refuses a tag within 24 h of the previous one unless the release fixes it (`--fixes <that tag>`), an unbumped `Version`, an update, auto-install or deploy change merged less than 12 h ago (`--owner-ok` only with the owner's agreement), and a candidate whose update and auto-install paths fail end to end (`TestReleaseReadiness_UpdatePath`), and a `Version` without its own `CHANGELOG.md` heading.

- Every user-visible change adds one plain line under `## [Unreleased]` in CHANGELOG.md. Contributors leave the file alone; the maintainer adds the line when the change lands.
- In the release PR, `make changelog-release VERSION=X.Y.Z` moves the Unreleased lines under `## [X.Y.Z] - <date>` and leaves an empty Unreleased on top. Write the release's `### Highlights` above them. A test in `scripts/` fails when CHANGELOG.md has no Unreleased section or the `Version` in `cmd/agent-deck/main.go` has no heading.

## License

By contributing, you agree that your contributions will be licensed under the MIT License.

That is it. Open the PR, fill the template, and the pipeline takes it from there. Thanks for contributing.
