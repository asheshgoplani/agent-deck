#!/usr/bin/env bash
#
# pr-ready.test.sh: behaviour tests for the contributor pre-PR kit,
# skills/agent-deck/scripts/contributing/pr-ready.sh (`make pr-ready`).
#
# Each case builds a throwaway git repo holding copies of pr-ready.sh,
# self-check.sh, pr-check.mjs and the fix gate's checker, makes a change, and
# runs the kit with stub go, docker and golangci-lint first on PATH. The stubs
# log every call, so "go test never ran on the host" is observable. Only the
# checker (scripts/check-fix-has-test) is built with the real go; go test is
# never run. Nothing here touches the real HOME or GitHub.
#
# Proves: an all-green run writes a correct evidence block and machine line
# under ## Evidence (idempotent, gate marker still last); a failing step is
# recorded as fail and the command exits non-zero; lint not installed and no
# docker are visible as skipped; a missing or empty self-review blocks; a fix
# PR without a red test fails; paths, hosts and account ids from the
# environment never reach the block.
#
# Needs: bash, git, node, go (to build the checker). Usage: tests/ci/pr-ready.test.sh
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
REAL_GO=$(command -v go || true)
if [ -z "$REAL_GO" ] || ! command -v node >/dev/null 2>&1; then
  echo "SKIP: needs go (to build the fix checker) and node"
  exit 0
fi
GOCACHE_REAL=$("$REAL_GO" env GOCACHE)
GOMODCACHE_REAL=$("$REAL_GO" env GOMODCACHE)

failures=0
pass() { echo "PASS: $1"; }
fail() { echo "FAIL: $1" >&2; failures=$((failures + 1)); }
check() { if eval "$2"; then pass "$1"; else fail "$1"; fi; }

SANDBOX=$(mktemp -d "${TMPDIR:-/tmp}/pr-ready-test-leakpath.XXXXXX")
cleanup() { rm -rf "$SANDBOX"; }
trap cleanup EXIT

# ---- tools: real basics in one dir, stubs in others, so each case picks
# exactly which of go / docker / golangci-lint exist.
TOOLS="$SANDBOX/tools"; mkdir -p "$TOOLS"
for t in bash sh git node python3 awk sed grep sort xargs dirname basename tr cat head tail mkdir mktemp rm cp mv tar wc comm env perl date id uname printf ls chmod touch; do
  w=$(command -v "$t" 2>/dev/null) && [ "${w#/}" != "$w" ] && ln -sf "$w" "$TOOLS/$t"
done
STUB_GO="$SANDBOX/stub-go"; STUB_DOCKER="$SANDBOX/stub-docker"; STUB_LINT="$SANDBOX/stub-lint"
mkdir -p "$STUB_GO" "$STUB_DOCKER" "$STUB_LINT"
cat >"$STUB_GO/go" <<EOF
#!/bin/bash
echo "go \$*" >>"\$STUB_LOG"
case "\$1" in
  build) case "\$*" in *check-fix-has-test*) exec "$REAL_GO" "\$@" ;; esac
         [ "\${STUB_BUILD_RC:-0}" = 0 ] || { echo "stub: build broke"; exit 1; }; exit 0 ;;
  vet) [ "\${STUB_VET_RC:-0}" = 0 ] || { echo "stub: vet found a problem"; exit 1; }; exit 0 ;;
  test) echo "stub: go test must never run on the host"; exit 99 ;;
  *) exec "$REAL_GO" "\$@" ;;
esac
EOF
cat >"$STUB_DOCKER/docker" <<'EOF'
#!/bin/bash
echo "docker $*" >>"$STUB_LOG"
case "$1" in
  info) exit 0 ;;
  run) if [ -n "${STUB_DOCKER_OUT:-}" ]; then cat "$STUB_DOCKER_OUT"; else echo "PASS  sandboxed-tests ./pkg"; fi
       exit "${STUB_DOCKER_RC:-0}" ;;
esac
exit 1
EOF
cat >"$STUB_LINT/golangci-lint" <<'EOF'
#!/bin/bash
echo "golangci-lint $*" >>"$STUB_LOG"
exit "${STUB_LINT_RC:-0}"
EOF
chmod +x "$STUB_GO/go" "$STUB_DOCKER/docker" "$STUB_LINT/golangci-lint"

GOOD_REVIEW='## Correctness
The change returns 2 on every path; pkg/a.go:3.

## Tests
TestA in pkg/a_test.go covers the changed line.

## Security
It reads no input, runs nothing, writes nothing and opens no network connection.

## Scope
One problem: the return value.

## Docs
No user-facing docs mention this value.

## Generated files
None: git status shows only pkg/a.go and pkg/a_test.go.

Verdict: ready'
# good_review: the answers above for the repo's current head (the kit ties a
# self-review to the commit it reviewed).
good_review() { printf 'Reviewed head: %s\n\n%s\n' "$(git -C "$REPO" rev-parse HEAD)" "$GOOD_REVIEW"; }

# new_repo NAME SUBJECT: a repo on branch "change" one commit past "base".
# The change edits pkg/a.go and adds pkg/a_test.go unless NO_TEST=1.
new_repo() {
  REPO="$SANDBOX/$1-leakpath"
  mkdir -p "$REPO"
  g() { git -C "$REPO" -c user.name=t -c user.email=t@example.invalid -c commit.gpgsign=false "$@"; }
  g init -q -b base
  mkdir -p "$REPO/.github/scripts" "$REPO/skills/agent-deck/scripts/contributing" "$REPO/scripts/check-fix-has-test" "$REPO/tests/ci" "$REPO/pkg"
  cp "$ROOT/.github/scripts/pr-check.mjs" "$REPO/.github/scripts/"
  cp "$ROOT/.github/PULL_REQUEST_TEMPLATE.md" "$REPO/.github/"
  cp "$ROOT/skills/agent-deck/scripts/contributing/pr-ready.sh" "$ROOT/skills/agent-deck/scripts/contributing/self-check.sh" "$REPO/skills/agent-deck/scripts/contributing/"
  cp "$ROOT/scripts/check-fix-has-test.sh" "$REPO/scripts/"
  for f in "$ROOT"/scripts/check-fix-has-test/*.go; do case "$f" in *_test.go) ;; *) cp "$f" "$REPO/scripts/check-fix-has-test/" ;; esac; done
  cp "$ROOT/.gitignore" "$REPO/.gitignore"
  cat >"$REPO/tests/ci/doc-links.test.cjs" <<'EOF'
const test = require('node:test');
test('doc links (fixture)', () => { if (process.env.DOCLINKS_FAIL === '1') throw new Error('broken link'); });
EOF
  printf 'module example.invalid/kit\n\ngo 1.22\n' >"$REPO/go.mod"
  printf 'package pkg\n\nfunc A() int { return 1 }\n' >"$REPO/pkg/a.go"
  printf 'x\n' >"$REPO/README.md"
  g add -A && g commit -qm base
  g checkout -qb change
  if [ "${DELETE_ONLY:-0}" = 1 ]; then
    g rm -q pkg/a.go
  else
  printf 'package pkg\n\nfunc A() int { return 2 }\n' >"$REPO/pkg/a.go"
  fi
  if [ "${NO_TEST:-0}" != 1 ] && [ "${DELETE_ONLY:-0}" != 1 ]; then
    printf 'package pkg\n\nimport "testing"\n\nfunc TestA(t *testing.T) {\n\tif A() != 2 {\n\t\tt.Fatal("A")\n\t}\n}\n' >"$REPO/pkg/a_test.go"
  fi
  g add -A && g commit -qm "$2"
  mkdir -p "$REPO/.pr-ready"
  good_review >"$REPO/.pr-ready/self-review.md"
  BODY="$SANDBOX/$1-body.md"
  cat >"$BODY" <<'EOF'
## What problem does this solve?

A returns the wrong value.

## Why this change

It should be 2.

## User impact

None, internal only.

## Evidence

Unit test output.

## AI disclosure

- [ ] Human-written
- [ ] AI-assisted (I directed and reviewed it)
- [x] AI-authored (a model wrote most of it)

**Model(s), if AI helped:** unsure

## What actually bothered you

My human asked: "make A return 2".

## Checklist

- [x] Targeted diff: one problem, no unrelated changes
EOF
}

# run_kit PATHDIRS [args...]: runs pr-ready.sh in $REPO; sets OUT and RC.
run_kit() {
  local paths=$1; shift
  : >"$SANDBOX/stub.log"
  OUT=$(cd "$REPO" && env -i PATH="$paths:$TOOLS" HOME="$SANDBOX/home-leakuser" TMPDIR="$SANDBOX" \
    GOCACHE="$GOCACHE_REAL" GOMODCACHE="$GOMODCACHE_REAL" GOTOOLCHAIN=local \
    BASE_REF=base STUB_LOG="$SANDBOX/stub.log" ${EXTRA_ENV:-} \
    bash "$REPO/skills/agent-deck/scripts/contributing/pr-ready.sh" "$@" 2>&1)
  RC=$?
}
has() { printf '%s\n' "$OUT" | grep -qE -- "$1"; }
machine() { grep -o '<!-- pr-ready:v1 [^>]*-->' "$1" | tail -1; }
ALL="$STUB_GO:$STUB_DOCKER:$STUB_LINT"
# Container outputs the docker stub replays (STUB_DOCKER_OUT=<file>).
D="$SANDBOX/docker-out"; mkdir -p "$D"
printf 'FAIL  sandboxed-tests          --- FAIL: TestA\n' >"$D/tests-fail"
printf 'PASS  sandboxed-tests ./pkg\n' >"$D/no-revert"
printf 'PASS  sandboxed-tests ./pkg\nPASS  revert-check             tests fail without the change, as they should: TestA\n' >"$D/red"
printf 'PASS  sandboxed-tests ./pkg\nFAIL  revert-check             your tests still PASS without your change\n' >"$D/green-on-base"
printf 'PASS  sandboxed-tests ./pkg\nPASS  revert-check   tests fail without the change, as they should: /home/leakuser/src TestA\n' >"$D/leaky"

# ---- 1. all green: a correct block under ## Evidence, exit 0
new_repo green "feat: make A return 2"
run_kit "$ALL" --pr-body "$BODY"
check "all green: exit 0" '[ "$RC" = 0 ]'
check "all green: says ready" 'has "^pr-ready: ready"'
HEAD_SHA=$(git -C "$REPO" rev-parse HEAD); BASE_SHA=$(git -C "$REPO" rev-parse base)
WANT="<!-- pr-ready:v1 head=$HEAD_SHA base=$BASE_SHA steps=build:pass,vet:pass,lint:pass,tests:pass,docs:pass,redtest:na,selfreview:ready model=unsure tool=unsure -->"
check "all green: exact machine line" '[ "$(machine "$BODY")" = "$WANT" ]'
check "all green: block sits under ## Evidence, before ## AI disclosure" \
  'awk "/^## Evidence/{e=NR} /^### pr-ready evidence/{b=NR} /^## AI disclosure/{a=NR} END{exit !(e && b>e && a>b)}" "$BODY"'
check "all green: visible lines name command and result" 'grep -q "^- vet \`go vet ./pkg\`: \*\*pass\*\*" "$BODY" && grep -q "^- tests \`self-check.sh --in-docker (go test ./pkg in a container)\`: \*\*pass\*\*" "$BODY" && grep -q "^- selfreview .*\*\*ready\*\*" "$BODY"'
check "all green: gate marker is the last line" '[ "$(grep -v "^[[:space:]]*$" "$BODY" | tail -1 | cut -c1-12)" = "<!-- gate:ai" ]'
check "all green: pr-check check-body accepts the body" 'node "$REPO/.github/scripts/pr-check.mjs" check-body "$BODY" >/dev/null'
check "all green: tests ran through docker, go test never on the host" 'grep -q "^docker run" "$SANDBOX/stub.log" && ! grep -q "^go test" "$SANDBOX/stub.log"'
check "all green: .pr-ready/ is git-ignored" '[ -z "$(git -C "$REPO" status --porcelain)" ]'
check "all green: the self-review prompt asks the security question" 'grep -q "Could this change open a security hole by any chance? Give evidence" "$REPO/.pr-ready/self-review-prompt.md"'
run_kit "$ALL" --pr-body "$BODY"
check "rerun: still exit 0" '[ "$RC" = 0 ]'
check "rerun: exactly one block and one machine line" '[ "$(grep -c "^### pr-ready evidence" "$BODY")" = 1 ] && [ "$(grep -c "pr-ready:v1" "$BODY")" = 1 ] && [ "$(grep -c "<!-- gate:" "$BODY")" = 1 ]'

# ---- 2. a failing step is recorded as fail; exit non-zero
EXTRA_ENV="STUB_VET_RC=1" run_kit "$ALL" --pr-body "$BODY"
check "vet fails: exit non-zero" '[ "$RC" != 0 ]'
check "vet fails: machine line says vet:fail" 'machine "$BODY" | grep -q "steps=build:pass,vet:fail,"'
check "vet fails: visible FAIL" 'grep -q "^- vet \`go vet ./pkg\`: \*\*FAIL\*\*" "$BODY"'
check "vet fails: pr-check would return it" 'has "^pr-check would return: .*these steps failed: vet"'

# ---- 3. golangci-lint not installed: skipped, visible, still ready
run_kit "$STUB_GO:$STUB_DOCKER" --pr-body "$BODY"
check "no lint: exit 0" '[ "$RC" = 0 ]'
check "no lint: lint:skipped" 'machine "$BODY" | grep -q ",lint:skipped,"'
check "no lint: says not installed" 'grep -q "^- lint .*\*\*skipped\*\*: not installed" "$BODY"'

# ---- 4. no docker: tests skipped, the PR would be returned
run_kit "$STUB_GO:$STUB_LINT" --pr-body "$BODY"
check "no docker: exit non-zero" '[ "$RC" != 0 ]'
check "no docker: tests:skipped" 'machine "$BODY" | grep -q ",tests:skipped,"'
check "no docker: says pr-check returns it until the tests run" 'has "pr-check returns the PR until they do"'
check "no docker: go test still not run on the host" '! grep -q "^go test" "$SANDBOX/stub.log"'

# ---- 5. tests fail in the container
EXTRA_ENV="STUB_DOCKER_OUT=$D/tests-fail" run_kit "$ALL" --pr-body "$BODY"
check "container tests fail: tests:fail, exit non-zero" '[ "$RC" != 0 ] && machine "$BODY" | grep -q ",tests:fail,"'

# ---- 6. self-review: missing, empty security, one-word security, not-ready verdict
printf '' >"$REPO/.pr-ready/self-review.md"
run_kit "$ALL" --pr-body "$BODY"
check "no self-review: exit non-zero, selfreview:missing" '[ "$RC" != 0 ] && machine "$BODY" | grep -q "selfreview:missing"'
check "no self-review: tells the agent how to write it" 'has "have your agent read .pr-ready/self-review-prompt.md"'
for h in "## Correctness" "## Tests" "## Security" "## Scope" "## Docs" "## Generated files"; do
  check "prompt has heading $h" 'grep -qx "$h" "$REPO/.pr-ready/self-review-prompt.md"'
done
good_review | awk '/^## Security/{print; skip=1; next} /^## /{skip=0} !skip' >"$REPO/.pr-ready/self-review.md"
run_kit "$ALL" --pr-body "$BODY"
check "blank security answer: not-ready, exit non-zero" '[ "$RC" != 0 ] && machine "$BODY" | grep -q "selfreview:not-ready" && has "Security is empty"'
good_review | sed 's/^It reads no input.*/No./' >"$REPO/.pr-ready/self-review.md"
run_kit "$ALL" --pr-body "$BODY"
check "one-word security answer: not-ready" '[ "$RC" != 0 ] && machine "$BODY" | grep -q "selfreview:not-ready"'
good_review | sed 's/^Verdict: ready/Verdict: not-ready/' >"$REPO/.pr-ready/self-review.md"
run_kit "$ALL" --pr-body "$BODY"
check "verdict not-ready: not-ready, exit non-zero" '[ "$RC" != 0 ] && machine "$BODY" | grep -q "selfreview:not-ready"'
good_review | grep -v '^## Scope' >"$REPO/.pr-ready/self-review.md"
run_kit "$ALL" --pr-body "$BODY"
check "missing heading: not-ready" '[ "$RC" != 0 ] && has "missing heading ## Scope"'

# ---- 7. fix PRs: no test fails; a red test passes; a test green on base fails
NO_TEST=1 new_repo fixnotest "fix: make A return 2"
run_kit "$ALL" --pr-body "$BODY"
check "fix without a test: redtest:fail, exit non-zero" '[ "$RC" != 0 ] && machine "$BODY" | grep -q ",redtest:fail,"'
new_repo fixred "fix: make A return 2"
EXTRA_ENV="STUB_DOCKER_OUT=$D/no-revert" run_kit "$ALL" --pr-body "$BODY"
check "fix, container run without a revert-check: redtest:fail" '[ "$RC" != 0 ] && machine "$BODY" | grep -q ",redtest:fail,"'
EXTRA_ENV="STUB_DOCKER_OUT=$D/red" run_kit "$ALL" --pr-body "$BODY"
check "fix with a red test: redtest:pass, exit 0" '[ "$RC" = 0 ] && machine "$BODY" | grep -q ",redtest:pass,"'
check "fix with a red test: names the test" 'grep -q "^- redtest .*\*\*pass\*\*.*fails on the base: TestA" "$BODY"'
EXTRA_ENV="STUB_DOCKER_OUT=$D/green-on-base" run_kit "$ALL" --pr-body "$BODY"
check "fix whose test passes on the base: redtest:fail" '[ "$RC" != 0 ] && machine "$BODY" | grep -q ",redtest:fail,"'
new_repo fixesref "feat: make A return 2"
printf '\nFixes #12\n' >>"$BODY"
run_kit "$ALL" --pr-body "$BODY"
check "Fixes #N in the body makes it a fix PR (redtest required)" '[ "$RC" != 0 ] && has "fix PR: yes"'

# ---- 8. docs: a broken doc link or an edited CHANGELOG fails docs
new_repo docs "feat: make A return 2"
EXTRA_ENV="DOCLINKS_FAIL=1" run_kit "$ALL" --pr-body "$BODY"
check "doc links fail: docs:fail" '[ "$RC" != 0 ] && machine "$BODY" | grep -q ",docs:fail,"'
printf 'changed\n' >"$REPO/CHANGELOG.md"; git -C "$REPO" add -A; git -C "$REPO" -c user.name=t -c user.email=t@example.invalid commit -qm "touch changelog"
good_review >"$REPO/.pr-ready/self-review.md"
run_kit "$ALL" --pr-body "$BODY"
check "CHANGELOG edited: docs:fail" '[ "$RC" != 0 ] && machine "$BODY" | grep -q ",docs:fail," && grep -q "CHANGELOG.md is edited" "$BODY"'

# ---- 9. without --pr-body: nothing written outside .pr-ready, same verdict
new_repo nobody "feat: make A return 2"
cp "$BODY" "$SANDBOX/before.md"
run_kit "$ALL"
check "no --pr-body: exit 0, evidence only in .pr-ready/evidence.md" '[ "$RC" = 0 ] && cmp -s "$BODY" "$SANDBOX/before.md" && grep -q "pr-ready:v1" "$REPO/.pr-ready/evidence.md"'

# ---- 10. leaks: paths, hosts, account ids in the environment never reach the block
new_repo leak "feat: make A return 2"
EXTRA_ENV="STUB_DOCKER_OUT=$D/leaky HOSTNAME=leakhost.example.com USER=leakuser CLAUDE_CONFIG_DIR=/srv/leakuser/.claude CLAUDE_SESSION_ID=../../leakuser ANTHROPIC_MODEL=arn:aws:bedrock:us-east-1:123456789012:inference-profile/leakhost.internal AGENTDECK_TOOL=leakhost.example.com" \
  run_kit "$ALL" --pr-body "$BODY" --title "fix: leakuser at /home/leakuser"
BLOCK=$(sed -n '/^### pr-ready evidence/,/pr-ready:v1/p' "$BODY")
check "leak: the block was written" '[ -n "$BLOCK" ]'
for s in leakuser leakhost 123456789012 leakpath "$SANDBOX" /srv /home; do
  check "leak: '$s' is not in the evidence block" '! printf "%s" "$BLOCK" | grep -qF -- "$s"'
done
check "leak: model and tool fall back to unsure" 'machine "$BODY" | grep -q "model=unsure tool=unsure"'
check "leak: every machine-line value passes the allowlist" '! machine "$BODY" | sed -E "s/^<!-- pr-ready:v1 //; s/ -->$//" | tr " " "\n" | cut -d= -f2 | grep -qvE "^[a-z0-9._:,-]{1,200}$"'

# ---- 11. the self-review is tied to the head it reviewed
new_repo stale "feat: make A return 2"
printf 'y\n' >"$REPO/README.md"; git -C "$REPO" -c user.name=t -c user.email=t@example.invalid commit -qam "later commit"
run_kit "$ALL" --pr-body "$BODY"
check "review of an older commit: selfreview:not-ready, exit non-zero" '[ "$RC" != 0 ] && machine "$BODY" | grep -q "selfreview:not-ready" && has "reviewed an older commit"'
good_review | grep -v '^Reviewed head:' >"$REPO/.pr-ready/self-review.md"
run_kit "$ALL" --pr-body "$BODY"
check "review without a Reviewed head line: not-ready" '[ "$RC" != 0 ] && machine "$BODY" | grep -q "selfreview:not-ready"'
check "the prompt names the head to review" 'grep -qx "Reviewed head: $(git -C "$REPO" rev-parse HEAD)" "$REPO/.pr-ready/self-review-prompt.md"'
good_review >"$REPO/.pr-ready/self-review.md"
run_kit "$ALL" --pr-body "$BODY"
check "review of the current head: ready again" '[ "$RC" = 0 ] && machine "$BODY" | grep -q "selfreview:ready"'

# ---- 12. uncommitted changes: the evidence names HEAD, so the tree must be clean
new_repo dirty "feat: make A return 2"
cp "$BODY" "$SANDBOX/dirty-before.md"
printf '// local edit\n' >>"$REPO/pkg/a.go"
run_kit "$ALL" --pr-body "$BODY"
check "modified tracked file: exit non-zero, says uncommitted, body untouched" '[ "$RC" != 0 ] && has "uncommitted changes" && cmp -s "$BODY" "$SANDBOX/dirty-before.md"'
check "modified tracked file: nothing ran" '! grep -q "^go build\|^docker run" "$SANDBOX/stub.log"'
git -C "$REPO" checkout -q -- pkg/a.go
printf 'package pkg\n' >"$REPO/pkg/new.go"
run_kit "$ALL" --pr-body "$BODY"
check "untracked file: exit non-zero" '[ "$RC" != 0 ] && has "uncommitted changes"'
mv "$REPO/pkg/new.go" "$SANDBOX/new.go.away"
cp "$BODY" "$REPO/pr-body.md"
run_kit "$ALL" --pr-body pr-body.md
check "an untracked PR body inside the repo does not count as dirty" '[ "$RC" = 0 ] && machine "$REPO/pr-body.md" | grep -q "selfreview:ready"'

# ---- 13. a change that only deletes Go files can pass
DELETE_ONLY=1 new_repo delonly "refactor: drop pkg/a.go"
run_kit "$ALL" --pr-body "$BODY"
check "delete-only Go change: exit 0, build:pass, vet and tests na" '[ "$RC" = 0 ] && machine "$BODY" | grep -q "steps=build:pass,vet:na,lint:na,tests:na,"'
check "delete-only Go change: pr-check accepts it" 'has "^pr-ready: ready"'

# ---- 14. SELF_CHECK_IMAGE is one docker argument, never shell code
new_repo image "feat: make A return 2"
EXTRA_ENV="SELF_CHECK_IMAGE=img\$(touch\${IFS}$SANDBOX/pwned)" run_kit "$ALL" --pr-body "$BODY"
check "hostile SELF_CHECK_IMAGE: nothing executed" '[ ! -e "$SANDBOX/pwned" ]'
check "hostile SELF_CHECK_IMAGE: passed to docker as given" 'grep -qF "img\$(touch\${IFS}$SANDBOX/pwned) bash -c" "$SANDBOX/stub.log"'

if [ "$failures" -gt 0 ]; then
  echo "$failures failure(s)" >&2
  printf '%s\n' "--- last pr-ready output ---" "$OUT" >&2
  exit 1
fi
echo "all checks passed"
