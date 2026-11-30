#!/usr/bin/env bash
# approve-fork-runs.test.sh: tests for scripts/maintainer/approve-fork-runs.sh.
#
# A stub `gh` is put first on PATH. It answers each call from raw API JSON
# fixtures filtered by the script's own --jq expression, and appends every
# POST to a log, so the test can count exactly which runs the script approved.
# Nothing here talks to GitHub.
#
# Fixture world (runs: id head_sha workflow head_repo event):
#   PR 101  safe fork PR alice/agent-deck, head aaa1, runs 11 12 on aaa1,
#           stale run 13 (old head), run 14 on aaa1 from ANOTHER head repo
#           (mallory), run 15 on aaa1 whose event is pull_request_target
#   PR 102  touches .github/workflows, head bbb1, run 21 (SENSITIVE)
#   PR 103  safe, head ccc1, run 31; its head moves to ccc2 before approval
#   run 41  head ddd1 belongs to no open PR (closed or superseded): stale
#   PR 105  changed_files says 350 but the files API lists 300: SENSITIVE
#   PR 106  the changed_files lookup fails: SENSITIVE
#   PR 107  only renames a workflow out of .github/ (previous name sensitive)
#   PR 108  touches tests/known-flaky.txt (a file the test gate reads)
#   PR 109  safe, but closed by the time of the re-read
#   PR 110  the files API call fails: SENSITIVE
#
# Exit 0 on pass, 1 on any failure. Needs bash, coreutils, jq and node.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SCRIPT="$ROOT/scripts/maintainer/approve-fork-runs.sh"
ERRORS=0
TMP="$(mktemp -d)"
cleanup() {
  if command -v trash >/dev/null 2>&1; then trash "$TMP"; else rm -rf "$TMP"; fi
}
trap cleanup EXIT

[ -f "$SCRIPT" ] || { echo "FAIL $SCRIPT not found"; exit 1; }

command -v jq >/dev/null 2>&1 || { echo "FAIL jq is required (the stub gh applies each --jq filter with it)"; exit 1; }
mkdir -p "$TMP/bin" "$TMP/fx"
TAB=$'\t'
# Fixtures are raw API JSON; the stub gh applies the script's own --jq filter
# to them with jq, so the field selection (event, head repo, previous_filename)
# is exercised too. tsv_to_json <jq program> turns readable TSV rows into JSON.
tsv_to_json() { jq -R -s "split(\"\n\") | map(select(length > 0) | split(\"\t\")) | $1"; }

# Runs: id, head_sha, workflow name, head repo, event. Run 12's name holds a
# quote and a backslash to prove the JSON log escapes them.
{
  echo "11${TAB}aaa1${TAB}CI${TAB}alice/agent-deck${TAB}pull_request"
  echo "12${TAB}aaa1${TAB}Lint \"fast\" \\ x${TAB}alice/agent-deck${TAB}pull_request"
  echo "13${TAB}aaa0${TAB}CI${TAB}alice/agent-deck${TAB}pull_request"
  echo "14${TAB}aaa1${TAB}CI${TAB}mallory/agent-deck${TAB}pull_request"
  echo "15${TAB}aaa1${TAB}Intake${TAB}alice/agent-deck${TAB}pull_request_target"
  echo "21${TAB}bbb1${TAB}CI${TAB}bob/agent-deck${TAB}pull_request"
  echo "31${TAB}ccc1${TAB}CI${TAB}carol/agent-deck${TAB}pull_request"
  echo "41${TAB}ddd1${TAB}CI${TAB}dave/agent-deck${TAB}pull_request"
  echo "51${TAB}eee1${TAB}CI${TAB}erin/agent-deck${TAB}pull_request"
  echo "61${TAB}fff1${TAB}CI${TAB}frank/agent-deck${TAB}pull_request"
  echo "71${TAB}ggg1${TAB}CI${TAB}grace/agent-deck${TAB}pull_request"
  echo "81${TAB}hhh1${TAB}CI${TAB}heidi/agent-deck${TAB}pull_request"
  echo "91${TAB}iii1${TAB}CI${TAB}ivan/agent-deck${TAB}pull_request"
  echo "92${TAB}jjj1${TAB}CI${TAB}judy/agent-deck${TAB}pull_request"
} | tsv_to_json '{total_count: length, workflow_runs: map({id: (.[0] | tonumber), head_sha: .[1], name: .[2], head_repository: {full_name: .[3]}, event: .[4], status: "completed", conclusion: "action_required"})}' > "$TMP/fx/runs.json"
# Open PRs: number, head sha, head repo, author, title, fork. PR 120 is a
# same-repo branch (not a fork) and is never listed.
{
  echo "101${TAB}aaa1${TAB}alice/agent-deck${TAB}alice${TAB}fix(ui): safe change${TAB}true"
  echo "102${TAB}bbb1${TAB}bob/agent-deck${TAB}bob${TAB}ci: touch a workflow${TAB}true"
  echo "103${TAB}ccc1${TAB}carol/agent-deck${TAB}carol${TAB}fix(session): another safe change${TAB}true"
  echo "105${TAB}eee1${TAB}erin/agent-deck${TAB}erin${TAB}refactor: huge PR${TAB}true"
  echo "106${TAB}fff1${TAB}frank/agent-deck${TAB}frank${TAB}fix: count lookup fails${TAB}true"
  echo "107${TAB}ggg1${TAB}grace/agent-deck${TAB}grace${TAB}docs: move a workflow${TAB}true"
  echo "108${TAB}hhh1${TAB}heidi/agent-deck${TAB}heidi${TAB}test: mark my test flaky${TAB}true"
  echo "109${TAB}iii1${TAB}ivan/agent-deck${TAB}ivan${TAB}fix: closed meanwhile${TAB}true"
  echo "110${TAB}jjj1${TAB}judy/agent-deck${TAB}judy${TAB}fix: files call fails${TAB}true"
  echo "120${TAB}aaa1${TAB}example/agent-deck${TAB}owner${TAB}same-repo branch${TAB}false"
} | tsv_to_json 'map({number: (.[0] | tonumber), state: "open", head: {sha: .[1], repo: {full_name: .[2], fork: (.[5] == "true")}}, user: {login: .[3]}, title: .[4]})' > "$TMP/fx/prs.json"
# Files API pages: filename, previous_filename (renames only).
files_json() { tsv_to_json 'map({filename: .[0], status: (if (.[1] // "") != "" then "renamed" else "modified" end)} + (if (.[1] // "") != "" then {previous_filename: .[1]} else {} end))'; }
printf 'internal/ui/home.go\n' | files_json > "$TMP/fx/files-101"
printf '.github/workflows/go-test.yml\ninternal/ui/home.go\n' | files_json > "$TMP/fx/files-102"
printf 'internal/session/instance.go\n' | files_json > "$TMP/fx/files-103"
for i in $(seq 1 300); do printf 'internal/f%03d.go\n' "$i"; done | files_json > "$TMP/fx/files-105"
printf 'internal/ui/home.go\n' | files_json > "$TMP/fx/files-106"
printf 'docs/old-ci.yml\t.github/workflows/old-ci.yml\n' | files_json > "$TMP/fx/files-107"
printf 'tests/known-flaky.txt\n' | files_json > "$TMP/fx/files-108"
printf 'internal/ui/home.go\n' | files_json > "$TMP/fx/files-109"
# Single PR objects as GET pulls/N returns them now: number, state, live head
# sha, head repo, changed_files. 103 moved after listing, 109 closed, 105
# claims more files than the files API lists, 106 has no object (call fails).
{
  echo "101${TAB}open${TAB}aaa1${TAB}alice/agent-deck${TAB}1"
  echo "102${TAB}open${TAB}bbb1${TAB}bob/agent-deck${TAB}2"
  echo "103${TAB}open${TAB}ccc2${TAB}carol/agent-deck${TAB}1"
  echo "105${TAB}open${TAB}eee1${TAB}erin/agent-deck${TAB}350"
  echo "107${TAB}open${TAB}ggg1${TAB}grace/agent-deck${TAB}1"
  echo "108${TAB}open${TAB}hhh1${TAB}heidi/agent-deck${TAB}1"
  echo "109${TAB}closed${TAB}iii1${TAB}ivan/agent-deck${TAB}1"
  echo "110${TAB}open${TAB}jjj1${TAB}judy/agent-deck${TAB}1"
} | tsv_to_json 'map({number: (.[0] | tonumber), state: .[1], head: {sha: .[2], repo: {full_name: .[3], fork: true}}, changed_files: (.[4] | tonumber)}) | .[]' | jq -c . \
  | while IFS= read -r obj; do printf '%s\n' "$obj" > "$TMP/fx/pull-$(printf '%s' "$obj" | jq -r .number)"; done

cat > "$TMP/bin/gh" <<'STUB'
#!/usr/bin/env bash
# Stub gh: picks a JSON fixture by endpoint and applies the caller's --jq
# filter to it with jq; every POST is logged. A missing fixture file makes the
# call fail, like an API error would.
set -euo pipefail
fx="$GH_STUB_FX"
args="$*"
echo "$args" >> "$GH_STUB_CALLS"
filter=.
prev=""
for a in "$@"; do [ "$prev" != --jq ] || filter="$a"; prev="$a"; done
pr_of() { local n="${1#*/pulls/}"; n="${n%%[/ ?]*}"; echo "$n"; }
answer() { [ -f "$1" ] || exit 1; jq -r "$filter" "$1"; }
case "$args" in
  *"-X POST"*|*"--method POST"*)
    echo "$args" >> "$GH_STUB_POSTS"
    # A fixture file fail-<run id> makes that approve POST fail.
    id="${args#*/actions/runs/}"; id="${id%%/*}"
    [ ! -e "$fx/fail-$id" ] || exit 1 ;;
  "api --paginate repos/"*"/actions/runs?status=action_required"*)
    answer "$fx/runs.json" ;;
  "api --paginate repos/"*"/pulls?state=open"*)
    answer "$fx/prs.json" ;;
  "api --paginate repos/"*"/pulls/"*"/files?"*)
    answer "$fx/files-$(pr_of "$args")" ;;
  "api repos/"*"/pulls/"[0-9]*)
    answer "$fx/pull-$(pr_of "$args")" ;;
  *)
    echo "gh stub: unexpected call: $args" >&2; exit 97 ;;
esac
STUB
chmod +x "$TMP/bin/gh"

export GH_STUB_FX="$TMP/fx"
export REPO="example/agent-deck"
# A token the script must never print or log.
export GH_TOKEN="ghs_stubtoken_must_not_leak_0123456789"

# run_case <name> [args...]: runs the script, output in $TMP/<name>.out,
# POST log in $TMP/<name>.posts, exit code in $TMP/<name>.rc.
run_case() {
  local name="$1"; shift
  : > "$TMP/$name.posts"
  : > "$TMP/$name.calls"
  local rc=0
  GH_STUB_POSTS="$TMP/$name.posts" GH_STUB_CALLS="$TMP/$name.calls" \
    PATH="$TMP/bin:$PATH" bash "$SCRIPT" "$@" > "$TMP/$name.out" 2>&1 || rc=$?
  echo "$rc" > "$TMP/$name.rc"
}

ok() { echo "ok   $1"; }
bad() { echo "FAIL $1"; ERRORS=$((ERRORS + 1)); }

expect_rc() {
  local name="$1" want="$2" got
  got="$(cat "$TMP/$name.rc")"
  if [ "$got" = "$want" ]; then ok "$name: exit $want"; else bad "$name: exit $got, want $want"; sed 's/^/     | /' "$TMP/$name.out"; fi
}
expect_posts() {
  # expect_posts <name> <space separated run ids, sorted>
  local name="$1" want="$2" got
  got="$(sed -n 's#.*/actions/runs/\([0-9]*\)/approve.*#\1#p' "$TMP/$name.posts" | sort -n | tr '\n' ' ' | sed 's/ $//')"
  if [ "$got" = "$want" ]; then ok "$name: approved [$want]"; else bad "$name: approved [$got], want [$want]"; fi
}
expect_out() {
  if grep -qF -- "$2" "$TMP/$1.out"; then ok "$1: output has '$2'"; else bad "$1: output lacks '$2'"; sed 's/^/     | /' "$TMP/$1.out"; fi
}
expect_no_out() {
  if grep -qF -- "$2" "$TMP/$1.out"; then bad "$1: output has '$2'"; else ok "$1: output lacks '$2'"; fi
}
# expect_class <case> <pr> <safe|SENSITIVE>: the table row of that PR.
expect_class() {
  local row
  row="$(grep -E "^#$2 " "$TMP/$1.out" || true)"
  if printf '%s\n' "$row" | grep -qE "[[:space:]]$3[[:space:]]"; then ok "$1: #$2 is $3"
  else bad "$1: #$2 is not $3 (row: '$row')"; fi
}

# 1. Dry run is the default and makes zero POSTs.
run_case dryrun
expect_rc dryrun 0
expect_posts dryrun ""
expect_out dryrun "14 total, 2 on superseded or closed heads"
expect_class dryrun 101 safe
expect_class dryrun 102 SENSITIVE
expect_class dryrun 103 safe
expect_out dryrun "dry run: nothing approved"
if grep -qE 'pulls/[0-9]+ .*head\.sha' "$TMP/dryrun.calls"; then bad "dryrun: re-read heads although not approving"; else ok "dryrun: no head re-reads"; fi
if grep -q '^pr diff' "$TMP/dryrun.calls"; then bad "dryrun: used gh pr diff (fails over 300 files)"; else ok "dryrun: file list not from gh pr diff"; fi
if grep -q 'pulls/101/files?per_page=100' "$TMP/dryrun.calls" && grep -q '^api --paginate repos/example/agent-deck/pulls/101/files' "$TMP/dryrun.calls"; then
  ok "dryrun: file list from the paginated pulls/N/files API"
else bad "dryrun: file list not from the paginated pulls/N/files API"; fi

# 2. Run filter: only pull_request runs from the PR's own head repo count.
#    PR 101 has 4 runs on aaa1 but only 11 and 12 qualify.
if grep -E '^#101 ' "$TMP/dryrun.out" | grep -qE '[[:space:]]2[[:space:]]+safe'; then ok "dryrun: #101 counts 2 eligible runs"
else bad "dryrun: #101 does not count 2 eligible runs: $(grep -E '^#101 ' "$TMP/dryrun.out" || true)"; fi
expect_out dryrun "ignored 2 runs on this head (event is not pull_request, or the head repo is not alice/agent-deck)"

# 3. Fail closed on the file list.
expect_class dryrun 105 SENSITIVE
expect_out dryrun "file list incomplete: listed 300 of 350 changed files"
expect_class dryrun 106 SENSITIVE
expect_class dryrun 110 SENSITIVE
expect_out dryrun "file list unavailable, treated as sensitive"
# A rename out of a sensitive path is sensitive (previous_filename counts).
expect_class dryrun 107 SENSITIVE
expect_out dryrun "touches: .github/workflows/old-ci.yml"
# tests/known-flaky.txt decides which test failures the gate forgives.
expect_class dryrun 108 SENSITIVE
expect_out dryrun "summary: 9 PRs with waiting runs: 3 safe, 6 SENSITIVE; 2 stale runs; 2 runs ignored"

# 4. --approve: safe current-head runs only. Stale 13 and 41 never, 14 (other
#    head repo) and 15 (not pull_request) never, SENSITIVE PRs held, 103
#    skipped because its head moved, 109 skipped because it closed.
run_case approve --approve
expect_rc approve 0
expect_posts approve "11 12"
expect_out approve "held: sensitive paths"
expect_out approve "skipped: head moved"
expect_out approve "skipped: PR #109 is no longer open"

# 5. --include 102 releases the SENSITIVE PR. Stale and foreign runs still never.
run_case include --approve --include 102
expect_rc include 0
expect_posts include "11 12 21"

# 6. --pr limits to one PR.
run_case only --approve --pr 102 --include 102
expect_rc only 0
expect_posts only "21"
if grep -q '#101' "$TMP/only.out"; then bad "only: listed PR 101 despite --pr 102"; else ok "only: other PRs not listed"; fi

# 7. --include without --approve still writes nothing.
run_case include_dry --include 102
expect_rc include_dry 0
expect_posts include_dry ""

# 8. A failing file list for an otherwise safe PR holds it (fail closed).
mv "$TMP/fx/files-101" "$TMP/fx/files-101.bak"
run_case diff_fail --approve
mv "$TMP/fx/files-101.bak" "$TMP/fx/files-101"
expect_posts diff_fail ""
expect_class diff_fail 101 SENSITIVE
expect_out diff_fail "held: sensitive paths"

# 9. A failed approve POST is reported, not counted, and makes the exit code 1.
touch "$TMP/fx/fail-12"
run_case post_fail --approve
trash_or_rm() { if command -v trash >/dev/null 2>&1; then trash "$1"; else rm -f "$1"; fi; }
trash_or_rm "$TMP/fx/fail-12"
expect_rc post_fail 1
expect_out post_fail "failed to approve run 12"
expect_out post_fail "approved 1 of 2 runs on aaa1"
expect_out post_fail "approved runs: 1"

# 10. Unknown argument is rejected before any gh call.
run_case badarg --bogus
expect_rc badarg 2
if [ -s "$TMP/badarg.calls" ]; then bad "badarg: gh was called"; else ok "badarg: no gh calls"; fi

# 11. Without REPO, the repo is parsed from the git origin remote.
git -C "$TMP" init -q repo
git -C "$TMP/repo" remote add origin https://github.com/someone/forked-deck.git/
: > "$TMP/origin.posts"; : > "$TMP/origin.calls"
( cd "$TMP/repo" && env -u REPO GH_STUB_POSTS="$TMP/origin.posts" GH_STUB_CALLS="$TMP/origin.calls" \
    PATH="$TMP/bin:$PATH" bash "$SCRIPT" > "$TMP/origin.out" 2>&1 ) || true
if grep -q 'repos/someone/forked-deck/actions/runs' "$TMP/origin.calls"; then ok "origin: repo parsed from remote"; else bad "origin: repo not parsed from remote"; sed 's/^/     | /' "$TMP/origin.calls"; fi

# 12. --log appends one JSON line per approval and prints it too.
LOG="$TMP/logs/approvals.jsonl"
mkdir -p "$TMP/logs"
echo '{"pre":"existing line kept"}' > "$LOG"
run_case logged --approve --log "$LOG"
expect_rc logged 0
expect_posts logged "11 12"
if [ "$(wc -l < "$LOG" | tr -d ' ')" = 3 ]; then ok "logged: 2 JSON lines appended to the log"
else bad "logged: log has $(wc -l < "$LOG") lines, want 3"; sed 's/^/     | /' "$LOG"; fi
if node -e '
  const fs = require("fs")
  const lines = fs.readFileSync(process.argv[1], "utf8").trim().split("\n").slice(1).map(l => JSON.parse(l))
  const want = [
    { pr: 101, run_id: 11, head_sha: "aaa1", head_repo: "alice/agent-deck", workflow: "CI", author: "alice" },
    { pr: 101, run_id: 12, head_sha: "aaa1", head_repo: "alice/agent-deck", author: "alice" },
  ]
  lines.forEach((l, i) => {
    for (const [k, v] of Object.entries(want[i])) if (l[k] !== v) throw new Error(`line ${i} ${k}=${JSON.stringify(l[k])}, want ${JSON.stringify(v)}`)
    if (!/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$/.test(l.time)) throw new Error(`line ${i} time not UTC ISO: ${l.time}`)
    const keys = Object.keys(l).sort().join(",")
    if (keys !== "author,head_repo,head_sha,pr,run_id,time,workflow") throw new Error(`line ${i} keys ${keys}`)
  })
  if (!lines[1].workflow.includes("\"fast\"")) throw new Error(`quote lost: ${lines[1].workflow}`)
' "$LOG" 2>"$TMP/logged.node"; then ok "logged: each line is JSON with time, pr, run_id, head_sha, head_repo, workflow, author"
else bad "logged: JSON lines wrong: $(cat "$TMP/logged.node")"; sed 's/^/     | /' "$LOG"; fi
if grep -q '"run_id":11' "$TMP/logged.out" && grep -q '"run_id":12' "$TMP/logged.out"; then ok "logged: JSON lines also printed"
else bad "logged: JSON lines not printed"; sed 's/^/     | /' "$TMP/logged.out"; fi
if grep -rqF "$GH_TOKEN" "$LOG" "$TMP/logged.out" "$TMP/approve.out" "$TMP/dryrun.out"; then bad "token leaked into output or log"
else ok "token never printed or logged"; fi

# 13. --log in a dry run writes no lines; an unwritable --log stops before any gh call.
: > "$TMP/logs/dry.jsonl"
run_case logged_dry --log "$TMP/logs/dry.jsonl"
expect_rc logged_dry 0
if [ -s "$TMP/logs/dry.jsonl" ]; then bad "logged_dry: dry run wrote to the log"; else ok "logged_dry: dry run leaves the log empty"; fi
run_case log_bad --approve --log "$TMP/no/such/dir/x.jsonl"
expect_rc log_bad 2
if [ -s "$TMP/log_bad.calls" ]; then bad "log_bad: gh was called"; else ok "log_bad: no gh calls"; fi
run_case log_noarg --log
expect_rc log_noarg 2

# 14. --check-paths classifies stdin paths with SENSITIVE_RE and never calls gh.
{
  printf '%s\n' .github/workflows/go-test.yml .github/actions/setup/action.yml .github/scripts/x.sh \
    .github/CODEOWNERS .github/dependabot.yml Makefile .golangci.yml .goreleaser.yml go.mod go.sum \
    lefthook.yml install.sh scripts/ci-native-ssh.sh scripts/ci/release-test-reuse.sh \
    scripts/release-readiness.sh scripts/changelog-release.sh tests/ci/new.test.sh \
    scripts/maintainer/approve-fork-runs.sh tests/known-flaky.txt
} > "$TMP/sensitive.txt"
printf '%s\n' internal/ui/home.go README.md docs/guide.md cmd/agent-deck/main.go CHANGELOG.md \
  tests/eval/session/x_test.go internal/makefile.go > "$TMP/safe.txt"
: > "$TMP/check.calls"
cp_rc=0
GH_STUB_POSTS=/dev/null GH_STUB_CALLS="$TMP/check.calls" PATH="$TMP/bin:$PATH" \
  bash "$SCRIPT" --check-paths < <(cat "$TMP/sensitive.txt" "$TMP/safe.txt") > "$TMP/check.out" 2>&1 || cp_rc=$?
[ "$cp_rc" = 0 ] && ok "check_paths: exit 0" || bad "check_paths: exit $cp_rc"
[ -s "$TMP/check.calls" ] && bad "check_paths: gh was called" || ok "check_paths: no gh calls"
while read -r p; do
  if grep -qxF "SENSITIVE $p" "$TMP/check.out"; then ok "check_paths: $p is SENSITIVE"; else bad "check_paths: $p not SENSITIVE"; fi
done < "$TMP/sensitive.txt"
while read -r p; do
  if grep -qxF "safe $p" "$TMP/check.out"; then ok "check_paths: $p is safe"; else bad "check_paths: $p not safe"; fi
done < "$TMP/safe.txt"

echo
if [ "$ERRORS" -eq 0 ]; then echo "PASS: approve-fork-runs"; else echo "FAILED: $ERRORS check(s)"; exit 1; fi
