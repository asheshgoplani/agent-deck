#!/usr/bin/env bash
# pr-ready.sh: the contributor's pre-PR kit. Run it (or `make pr-ready`) before
# opening a PR and before every push to one.
#
#   make pr-ready                          checks only; results in .pr-ready/
#   make pr-ready PR_BODY=pr-body.md       also writes the evidence into the body
#   pr-ready.sh [--pr-body FILE] [--title "PR title"]
#
# Steps, each recorded with its command, result and duration:
#   build       go build ./...
#   vet         go vet on the touched Go packages
#   lint        golangci-lint run on the touched Go packages (skipped, and shown
#               as skipped, when golangci-lint is not installed)
#   tests       Go: the touched packages' tests INSIDE a throwaway container,
#               through `self-check.sh --in-docker` (never go test on the host).
#               Web: vitest --maxWorkers=4 when internal/web or tests/web changed.
#   docs        tests/ci/doc-links.test.cjs, the skill evals' static check,
#               CHANGELOG.md untouched
#   redtest     fix PRs only (title fix:/fix(scope):, or Fixes #N): the fix
#               gate's has-a-test check (scripts/check-fix-has-test.sh) and the
#               self-check revert-check in the container: the changed tests must
#               fail on the merge base
#   selfreview  your agent answers .pr-ready/self-review-prompt.md in
#               .pr-ready/self-review.md; this script checks the answers and
#               that they name the current head (a new commit needs a new review)
#
# Commit first: the evidence names HEAD, so the kit stops on uncommitted
# changes (the PR body file itself may sit in the repo).
#
# With a PR body it writes a `### pr-ready evidence` list under `## Evidence`
# and one hidden `<!-- pr-ready:v1 ... -->` line (allowlisted values only:
# shas, step results, model and tool ids; never a path, host or account), then
# refreshes the gate marker. pr-check reads that line and returns the PR when it
# is missing or a required step did not pass.
#
# The evidence is a claim, not proof: CI, the fix-PR regression gate and review
# still run everything. It exists so a PR arrives properly made.
#
# Env: BASE_REF (default origin/main; in a fork use upstream/main),
#      PR_TITLE (default: the first commit subject on the branch),
#      GOLANGCI_LINT (default golangci-lint),
#      plus self-check.sh's FULL_TESTS, SELF_CHECK_IMAGE, SKIP_REVERT_CHECK.
# Exit 0 when pr-check would accept the evidence, 1 when not, 2 on bad usage.

set -u

usage() { sed -n '2,8p' "$0" | sed 's/^# \{0,1\}//'; }

PR_BODY=""
TITLE="${PR_TITLE:-}"
while [ $# -gt 0 ]; do
  case "$1" in
    --pr-body) [ $# -ge 2 ] || { usage; exit 2; }; PR_BODY=$2; shift 2 ;;
    --title) [ $# -ge 2 ] || { usage; exit 2; }; TITLE=$2; shift 2 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1"; usage; exit 2 ;;
  esac
done

if [ -n "$PR_BODY" ]; then
  case "$PR_BODY" in /*) ;; *) PR_BODY="$PWD/$PR_BODY" ;; esac
fi

ROOT=$(git rev-parse --show-toplevel 2>/dev/null) || { echo "pr-ready: not inside a git repo"; exit 2; }
cd "$ROOT" || exit 2
command -v node >/dev/null 2>&1 || { echo "pr-ready: needs node (it runs .github/scripts/pr-check.mjs)"; exit 2; }

PC="$ROOT/.github/scripts/pr-check.mjs"
SELF_CHECK="$ROOT/skills/agent-deck/scripts/contributing/self-check.sh"
BASE_REF="${BASE_REF:-origin/main}"
GOLANGCI_LINT="${GOLANGCI_LINT:-golangci-lint}"
OUT="$ROOT/.pr-ready"
LOGS="$OUT/logs"
mkdir -p "$LOGS" || exit 2
RESULTS="$OUT/results.tsv"
: >"$RESULTS"

# The evidence names HEAD, and build and the container run use the working
# tree: with uncommitted changes the claim would not be about HEAD. The PR body
# file itself may live (untracked or edited) in the repo.
BODY_REL=""
[ -n "$PR_BODY" ] && case "$PR_BODY" in "$ROOT"/*) BODY_REL=${PR_BODY#"$ROOT"/} ;; esac
DIRTY=$(git status --porcelain --untracked-files=all | awk -v b="$BODY_REL" 'substr($0, 4) != b')
if [ -n "$DIRTY" ]; then
  echo "pr-ready: uncommitted changes. The evidence is about HEAD, so commit or stash these first:"
  printf '%s\n' "$DIRTY" | head -20 | sed 's/^/  /'
  exit 1
fi

MB=$(git merge-base HEAD "$BASE_REF" 2>/dev/null) || { echo "pr-ready: no merge-base with $BASE_REF (run: git fetch origin main, or set BASE_REF)"; exit 2; }
HEAD_SHA=$(git rev-parse HEAD)
git diff --name-only "$MB" HEAD >"$OUT/files.txt"
git diff --name-only --diff-filter=D "$MB" HEAD >"$OUT/removed.txt"
[ -s "$OUT/files.txt" ] || { echo "pr-ready: no changes vs $BASE_REF"; exit 2; }
[ -n "$TITLE" ] || TITLE=$(git log --reverse --format=%s "$MB..HEAD" | head -1)

CLASS=$(node "$PC" classify --title "$TITLE" ${PR_BODY:+--body-file "$PR_BODY"} --files-from "$OUT/files.txt" --removed-from "$OUT/removed.txt") || exit 2
cls() { printf '%s\n' "$CLASS" | awk -v k="$1" '$1 == k { print $2 }'; }
IS_FIX=$(cls fix); WEB_CHANGED=$(cls web); REDTEST_NEED=$(cls redtest)

GO_FILES=$(git diff --name-only --diff-filter=d "$MB" HEAD -- '*.go')
GO_PROD=$(printf '%s\n' "$GO_FILES" | grep -v '_test\.go$' | grep . || true)
GO_TESTS=$(printf '%s\n' "$GO_FILES" | grep '_test\.go$' || true)
PKGS=""
[ -n "$GO_FILES" ] && PKGS=$(printf '%s\n' "$GO_FILES" | xargs -n1 dirname | sort -u | sed 's|^|./|' | tr '\n' ' ' | sed 's/ $//')

echo "== pr-ready: $(git rev-parse --short HEAD) vs $BASE_REF ($(git rev-parse --short "$MB")) =="
echo "   title: $TITLE   fix PR: $IS_FIX"
echo

FAILED=0
# record NAME STATUS SECS COMMAND REASON
record() {
  printf '%s\t%s\t%s\t%s\t%s\n' "$1" "$2" "$3" "$4" "$5" >>"$RESULTS"
  printf '%-10s %-9s %-6s %s%s\n' "$1" "$2" "${3:+${3}s}" "$4" "${5:+  ($5)}"
  case "$2" in fail|not-ready|missing) FAILED=1 ;; esac
}
# timed LOGNAME CMD...: runs CMD, output to .pr-ready/logs/LOGNAME.log; sets RC and SECS.
timed() {
  local log="$LOGS/$1.log" t0=$SECONDS
  shift
  "$@" >"$log" 2>&1
  RC=$?
  SECS=$((SECONDS - t0))
}

# ------------------------------------------------------------------ build
if ! command -v go >/dev/null 2>&1; then
  record build skipped "" "go build ./..." "go not installed"
else
  timed build go build ./...
  if [ "$RC" = 0 ]; then record build pass "$SECS" "go build ./..." ""
  else record build fail "$SECS" "go build ./..." "exit $RC, see .pr-ready/logs/build.log"; fi
fi

# ------------------------------------------------------------------ vet
if [ -z "$PKGS" ]; then
  record vet na "" "" "no Go packages changed"
elif ! command -v go >/dev/null 2>&1; then
  record vet skipped "" "go vet $PKGS" "go not installed"
else
  # shellcheck disable=SC2086 # PKGS is a list of ./dir words
  timed vet go vet $PKGS
  if [ "$RC" = 0 ]; then record vet pass "$SECS" "go vet $PKGS" ""
  else record vet fail "$SECS" "go vet $PKGS" "exit $RC, see .pr-ready/logs/vet.log"; fi
fi

# ------------------------------------------------------------------ lint
if [ -z "$PKGS" ]; then
  record lint na "" "" "no Go packages changed"
elif ! command -v "$GOLANGCI_LINT" >/dev/null 2>&1; then
  record lint skipped "" "golangci-lint run $PKGS" "not installed (make lint, or install golangci-lint v2.14.0)"
else
  # shellcheck disable=SC2086
  timed lint "$GOLANGCI_LINT" run --timeout=5m $PKGS
  if [ "$RC" = 0 ]; then record lint pass "$SECS" "golangci-lint run $PKGS" ""
  else record lint fail "$SECS" "golangci-lint run $PKGS" "exit $RC, see .pr-ready/logs/lint.log"; fi
fi

# ------------------------------------------------------------------ tests
# Go tests run only inside a container: self-check.sh --in-docker reruns the
# whole self-check there (touched packages, plus its revert-check) and we read
# its sandboxed-tests and revert-check lines.
GO_T=""; GO_T_WHY=""; WEB_T=""; WEB_T_WHY=""; TESTS_SECS=0; NO_DOCKER=0
REVERT_LINE=""
if [ -n "$PKGS" ]; then
  if ! command -v docker >/dev/null 2>&1 || ! docker info >/dev/null 2>&1; then
    GO_T=skipped; GO_T_WHY="no docker: Go tests run only in a container"; NO_DOCKER=1
  else
    body_arg=()
    [ -n "$PR_BODY" ] && [ -f "$PR_BODY" ] && body_arg=("$PR_BODY")
    timed tests-go bash "$SELF_CHECK" --in-docker "${body_arg[@]}"
    TESTS_SECS=$((TESTS_SECS + SECS))
    if grep -q '^PASS  sandboxed-tests' "$LOGS/tests-go.log"; then GO_T=pass
    elif grep -q '^FAIL  sandboxed-tests' "$LOGS/tests-go.log"; then GO_T=fail; GO_T_WHY="Go tests failed in the container, see .pr-ready/logs/tests-go.log"
    else GO_T=fail; GO_T_WHY="the container run reported no test result (exit $RC), see .pr-ready/logs/tests-go.log"; fi
    REVERT_LINE=$(grep -E '^(PASS|FAIL|WARN|skip)  revert-check' "$LOGS/tests-go.log" | tail -1)
  fi
fi
if [ "$WEB_CHANGED" = yes ]; then
  if [ ! -d "$ROOT/tests/web/node_modules" ]; then
    WEB_T=skipped; WEB_T_WHY="web tests not installed: run make test-web-install"
  else
    timed tests-web bash -c 'cd tests/web && npx vitest run --maxWorkers=4'
    TESTS_SECS=$((TESTS_SECS + SECS))
    if [ "$RC" = 0 ]; then WEB_T=pass; else WEB_T=fail; WEB_T_WHY="vitest failed, see .pr-ready/logs/tests-web.log"; fi
  fi
fi
TESTS_CMD=""
[ -n "$GO_T" ] && TESTS_CMD="self-check.sh --in-docker (go test $PKGS in a container)"
[ -n "$WEB_T" ] && TESTS_CMD="${TESTS_CMD:+$TESTS_CMD, }npx vitest run --maxWorkers=4"
if [ -z "$GO_T$WEB_T" ]; then
  record tests na "" "" "no Go or web changes"
elif [ "$GO_T" = fail ] || [ "$WEB_T" = fail ]; then
  record tests fail "$TESTS_SECS" "$TESTS_CMD" "$GO_T_WHY${GO_T_WHY:+${WEB_T_WHY:+; }}$WEB_T_WHY"
elif [ "$GO_T" = skipped ] || [ "$WEB_T" = skipped ]; then
  record tests skipped "$TESTS_SECS" "$TESTS_CMD" "$GO_T_WHY${GO_T_WHY:+${WEB_T_WHY:+; }}$WEB_T_WHY"
else
  record tests pass "$TESTS_SECS" "$TESTS_CMD" ""
fi

# ------------------------------------------------------------------ docs
# The doc-sync checks this repo has: contributor doc links, the skill evals'
# static check (anchors, grounding, CLI and config drift), CHANGELOG untouched.
DOCS_FAIL=""; DOCS_CMD=""; DOCS_SECS=0
if [ -f tests/ci/doc-links.test.cjs ]; then
  timed docs-links node --test tests/ci/doc-links.test.cjs
  DOCS_SECS=$((DOCS_SECS + SECS)); DOCS_CMD="node --test tests/ci/doc-links.test.cjs"
  [ "$RC" = 0 ] || DOCS_FAIL="doc links, see .pr-ready/logs/docs-links.log"
fi
if [ -f skills/agent-deck/evals/check.py ] && command -v python3 >/dev/null 2>&1; then
  timed docs-evals python3 -I skills/agent-deck/evals/check.py static
  DOCS_SECS=$((DOCS_SECS + SECS)); DOCS_CMD="${DOCS_CMD:+$DOCS_CMD, }python3 skills/agent-deck/evals/check.py static"
  [ "$RC" = 0 ] || DOCS_FAIL="${DOCS_FAIL:+$DOCS_FAIL; }skill evals, see .pr-ready/logs/docs-evals.log"
fi
DOCS_CMD="${DOCS_CMD:+$DOCS_CMD, }CHANGELOG.md untouched"
grep -qx 'CHANGELOG.md' "$OUT/files.txt" && DOCS_FAIL="${DOCS_FAIL:+$DOCS_FAIL; }CHANGELOG.md is edited (entries are added at landing)"
if [ -n "$DOCS_FAIL" ]; then record docs fail "$DOCS_SECS" "$DOCS_CMD" "$DOCS_FAIL"
else record docs pass "$DOCS_SECS" "$DOCS_CMD" ""; fi

# ------------------------------------------------------------------ redtest
# Fix PRs: the fix gate's has-a-test check, then the red-on-base proof from the
# container run (self-check's revert-check: your changed tests on the merge base).
if [ "$IS_FIX" != yes ]; then
  record redtest na "" "" "not a fix PR"
elif [ "$REDTEST_NEED" != required ]; then
  record redtest na "" "" "a docs or CI only fix: the fix gate asks no test"
else
  # The fix question is already answered (same classifier as pr-check), so the
  # checker only gets a fix title: it then asks only whether a test was added
  # and never calls GitHub.
  timed redtest-has-test bash scripts/check-fix-has-test.sh --range "$MB..HEAD" --title "fix"
  HT="scripts/check-fix-has-test.sh --range base..HEAD"
  if [ "$RC" != 0 ]; then
    record redtest fail "$SECS" "$HT" "no regression test added, see .pr-ready/logs/redtest-has-test.log"
  elif [ -n "$GO_PROD" ] && [ -z "$GO_TESTS" ]; then
    record redtest fail "$SECS" "$HT" "the fix changes Go code but no Go test"
  elif [ -z "$GO_PROD" ]; then
    record redtest pass "$SECS" "$HT" "test file added; no Go code changed, so no red-on-base run (as in the fix gate)"
  elif [ "$NO_DOCKER" = 1 ]; then
    record redtest skipped "$SECS" "$HT, revert-check in a container" "no docker: red-on-base not run"
  else
    case "$REVERT_LINE" in
      PASS*) RED_NAMES=$(printf '%s' "$REVERT_LINE" | sed -nE 's/.*as they should: (.*)$/\1/p')
             record redtest pass "$SECS" "$HT, revert-check in a container" "fails on the base${RED_NAMES:+: $RED_NAMES}" ;;
      FAIL*) record redtest fail "$SECS" "$HT, revert-check in a container" "the changed tests pass on the base, so they prove nothing" ;;
      WARN*) record redtest fail "$SECS" "$HT, revert-check in a container" "the changed tests do not build on the base; the fix gate needs an assertion failure there" ;;
      *) record redtest fail "$SECS" "$HT, revert-check in a container" "no revert-check result (SKIP_REVERT_CHECK set?), see .pr-ready/logs/tests-go.log" ;;
    esac
  fi
fi

# ------------------------------------------------------------------ selfreview
PROMPT="$OUT/self-review-prompt.md"
ANSWERS="$OUT/self-review.md"
HEADINGS="Correctness|Tests|Security|Scope|Docs|Generated files"
cat >"$PROMPT" <<EOF
# pr-ready self-review

You are reviewing your own change before it becomes a PR to agent-deck. Be the
strict reviewer you would want. Read the diff first:

    git diff $MB..$HEAD_SHA

Then write your answers to \`.pr-ready/self-review.md\`. Its first line is
exactly the line below (the commit you reviewed; a new commit needs a new
review):

Reviewed head: $HEAD_SHA

Then exactly these headings, in this order, each followed by plain sentences that point at
evidence (file:line, a command and its output, a test name). Do not leave a
heading empty. If something is wrong, fix it in the code first, then run
\`make pr-ready\` again.

## Correctness
Does the change do what the human asked, on every path the user can hit?
Check the four review rules in AGENTS.md: fix the siblings, resolve the
profile first, no byte cuts on display text, join what you start.

## Tests
Which tests cover each changed hunk? For a fix: name the test that fails on
the base and passes here (red first). Mock-only proof is not enough for a
change users will feel.

## Security
Could this change open a security hole by any chance? Give evidence: what
input it reads, what it runs or writes, what it sends over the network, which
permissions or secrets it touches. "No" alone is not an answer.

## Scope
Is this one problem? List anything unrelated in the diff and take it out.

## Docs
Which docs, help text or skill references change with this? Are they updated
(README, llms.txt, site, docs/, skills/agent-deck/references/)? CHANGELOG.md
stays untouched.

## Generated files
Is anything generated or local in the diff (binaries, coverage, logs,
node_modules, .pr-ready/)? It must not be.

The last line of the file is exactly one of:

    Verdict: ready
    Verdict: not-ready
EOF

SR_WHY=""
if [ ! -s "$ANSWERS" ]; then
  record selfreview missing "" ".pr-ready/self-review.md" "your agent has not answered .pr-ready/self-review-prompt.md yet"
else
  # Each heading present with real text under it (HTML comments and blank
  # lines do not count); the security answer at least a sentence; the last
  # non-blank line a verdict.
  SR_WHY=$(awk -v want="$HEADINGS" '
    BEGIN { n = split(want, h, "|"); for (i = 1; i <= n; i++) need[h[i]] = 1 }
    { sub(/\r$/, "") }
    /<!--/ { incomment = 1 }
    incomment { if ($0 ~ /-->/) incomment = 0; next }
    /^## / { cur = substr($0, 4); sub(/[[:space:]]+$/, "", cur); seen[cur] = 1; next }
    /^Verdict:/ { next }
    { t = $0; gsub(/[[:space:]]/, "", t); if (cur != "" && t != "") { body[cur] = body[cur] t } }
    END {
      for (i = 1; i <= n; i++) {
        k = h[i]
        if (!seen[k]) { printf "missing heading ## %s; ", k; continue }
        if (body[k] == "") { printf "## %s is empty; ", k; continue }
        if (k == "Security" && length(body[k]) < 20) printf "## Security needs evidence, not a one-word answer; "
      }
    }' "$ANSWERS")
  VERDICT=$(grep -v '^[[:space:]]*$' "$ANSWERS" | tail -1 | tr -d '\r' | sed -nE 's/^Verdict:[[:space:]]*(ready|not-ready)[[:space:]]*$/\1/p')
  [ -n "$VERDICT" ] || SR_WHY="${SR_WHY}the last line is not 'Verdict: ready' or 'Verdict: not-ready'; "
  # The answers belong to one commit: a review of an older head is stale.
  REVIEWED=$(tr -d '\r' <"$ANSWERS" | sed -nE 's/^Reviewed head:[[:space:]]*([0-9a-f]{40})[[:space:]]*$/\1/p' | head -1)
  if [ -z "$REVIEWED" ]; then SR_WHY="${SR_WHY}no 'Reviewed head: <sha>' line (copy it from the prompt); "
  elif [ "$REVIEWED" != "$HEAD_SHA" ]; then SR_WHY="${SR_WHY}it reviewed an older commit ($(printf '%s' "$REVIEWED" | cut -c1-12)), not HEAD: review the current diff again; "; fi
  SR_WHY=${SR_WHY%; }
  if [ -n "$SR_WHY" ]; then record selfreview not-ready "" ".pr-ready/self-review.md" "$SR_WHY"
  elif [ "$VERDICT" = ready ]; then record selfreview ready "" ".pr-ready/self-review.md" ""
  else record selfreview not-ready "" ".pr-ready/self-review.md" "your agent's verdict is not-ready: fix what it found, then re-run"; fi
fi

# ------------------------------------------------------------------ evidence
EVIDENCE="$OUT/evidence.md"
: >"$EVIDENCE"
node "$PC" write-evidence "$EVIDENCE" "$RESULTS" --head "$HEAD_SHA" --base "$MB" >/dev/null || exit 2
TARGET="$EVIDENCE"
if [ -n "$PR_BODY" ]; then
  if [ ! -f "$PR_BODY" ]; then
    bash "$SELF_CHECK" --pr-body --marker-only "$PR_BODY" >/dev/null || { echo "pr-ready: cannot create $PR_BODY"; exit 2; }
  fi
  node "$PC" write-evidence "$PR_BODY" "$RESULTS" --head "$HEAD_SHA" --base "$MB" >/dev/null || exit 2
  # Refresh the gate marker (stays the last line).
  bash "$SELF_CHECK" --pr-body --marker-only "$PR_BODY" >/dev/null || { echo "pr-ready: marker refresh failed"; exit 2; }
  TARGET="$PR_BODY"
fi

echo
CHECK=$(node "$PC" check-evidence "$TARGET" --head "$HEAD_SHA" --title "$TITLE" --files-from "$OUT/files.txt" --removed-from "$OUT/removed.txt"); CHECK_RC=$?
if [ -n "$PR_BODY" ]; then
  echo "evidence written to $(basename "$PR_BODY") under ## Evidence:"
else
  echo "evidence (run with PR_BODY=<file> to write it into your PR body):"
fi
sed -n '/^### pr-ready evidence/,/^<!-- pr-ready:/p' "$TARGET" | sed 's/^/  /'
echo
BODY_RC=0
if [ -n "$PR_BODY" ]; then
  BODY_OUT=$(node "$PC" check-body "$PR_BODY"); BODY_RC=$?
  if [ "$BODY_RC" != 0 ]; then
    echo "The PR body itself still has problems pr-check would return:"
    printf '%s\n' "$BODY_OUT" | sed -n 's/^return /  - /p'
    echo
  fi
fi

if grep -q '^selfreview	missing' "$RESULTS" || grep -q '^selfreview	not-ready' "$RESULTS"; then
  echo "Self-review: have your agent read .pr-ready/self-review-prompt.md and write its"
  echo "answers to .pr-ready/self-review.md (first line 'Reviewed head: $HEAD_SHA';"
  echo "headings: ${HEADINGS//|/, }; last line"
  echo "'Verdict: ready' or 'Verdict: not-ready'). Then run make pr-ready again."
  [ -n "$SR_WHY" ] && echo "  now: $SR_WHY"
  echo
fi
if [ "$NO_DOCKER" = 1 ]; then
  echo "Go tests did not run: they run only in a container and docker is not available."
  echo "pr-check returns the PR until they do. Install docker and run make pr-ready again."
  echo
fi

if [ "$CHECK_RC" = 0 ] && [ "$FAILED" = 0 ] && [ "$BODY_RC" = 0 ]; then
  printf '%s\n' "$CHECK" | sed -n 's/^note [^ ]* /note: /p'
  echo "pr-ready: ready. pr-check would accept this evidence.${PR_BODY:+ Paste $(basename "$PR_BODY") as the PR description.}"
  exit 0
fi
printf '%s\n' "$CHECK" | sed -n 's/^return [^ ]* /pr-check would return: /p'
echo "pr-ready: not ready. Fix the items above and run make pr-ready again."
exit 1
