#!/usr/bin/env bash
# approve-fork-runs.test.sh: tests for scripts/maintainer/approve-fork-runs.sh.
#
# A stub `gh` is put first on PATH. It answers each call from raw API JSON
# fixtures filtered by the script's own --jq expression, and appends every
# POST to a log, so the test can count exactly which runs the script approved.
# Nothing here talks to GitHub.
#
# Fixture world (runs: id head_sha workflow head_repo event head_branch prs):
#   PR 101  safe fork PR alice/agent-deck, head aaa1, runs 11 12 on aaa1,
#           stale run 13 (old head), run 14 on aaa1 from ANOTHER head repo
#           (mallory), run 15 on aaa1 whose event is pull_request_target,
#           run 16 on aaa1 that GitHub ties to PR 999, run 17 on aaa1 from
#           another head branch, run 18 on aaa1 from mallory whose workflow
#           name (fork-written) embeds the row separator 0x1f and fake
#           fields that would make it look like an alice/b101 run
#   PR 102  touches .github/workflows, head bbb1, run 21 (SENSITIVE)
#   PR 103  safe, head ccc1, run 31; its head is already ccc2 when
#           changed_files is read: UNCERTAIN (held)
#   run 41  head ddd1 belongs to no open PR (closed or superseded): stale
#   PR 105  changed_files says 350 but the files API lists 300: UNCERTAIN
#   PR 106  the changed_files lookup fails: UNCERTAIN
#   PR 107  only renames a workflow out of .github/ (previous name sensitive)
#   PR 108  touches tests/known-flaky.txt (a file the test gate reads)
#   PR 109  safe, but closed by the time of the re-read
#   PR 110  the files API call fails: UNCERTAIN
#   PR 111  safe, head kkk1; the head moves to kkk2 right before approval
#   PR 112  pulls/N/files lists a harmless file, but the compare of the exact
#           head commit lll1 touches a workflow (force-push swap): SENSITIVE
#   PR 113  the compare call fails: UNCERTAIN
#   PR 114  and PR 115 have the same head commit nnn1 from the same fork
#           branch, opened against two base branches: both UNCERTAIN
#   PR 116  touches a GNUmakefile: SENSITIVE
#   PR 117  safe, but its base branch changes right before approval
#   PR 118  the compare lists fewer files than changed_files: UNCERTAIN
#   PR 119  safe files, but CLOSED PR 129 came from the same fork branch on
#           the same head commit rrr1: its held runs look the same, so UNCERTAIN
#           (its branch name has a '&', which must be percent-encoded)
#           (PR 101's branch also has a closed PR 130, on an older commit: no
#           effect)
#   PR 122  the closed-PR lookup for its branch fails: UNCERTAIN
#   PR 123  safe, but its author is null (a deleted account): an empty field
#           in the middle of a row must not shift the fields after it (head
#           branch, base branch), so it is approved like PR 101
#   PR 120  same-repo branch on aaa1 (not a fork): never listed, and it does
#           not make PR 101 ambiguous (different head repo)
#   PR 124  safe, head 12345678901234567890123456789012345e1234; run 1241 on
#           98765432109876543210987654321098e7654321 (same repo and branch).
#           Both shas look like numbers that overflow to inf, so a numeric
#           awk compare ties 1241 to the head: it is stale, never approved
#   PR 126  the same with two 0e<digits> shas (both 0 as numbers): 1261 stale
#   PR 127  head branch "01"; runs 128 and 1281 on its head come from branches
#           "1" and "1.0" (equal as numbers, not as names): ignored
#   PR 131  head repo 1e5/agent-deck; run 1311 on its head from the look-alike
#           100000/agent-deck: ignored
#   PR 125  its head sha "abc" is not a full 40-hex commit id: UNCERTAIN
#   PRs 150-158 live only in a copy of this world (fx-env, section 15):
#           each touches one built-in sensitive path: SENSITIVE whatever
#           SENSITIVE_RE / SENSITIVE_EXTRA_RE hold
#
# Classes: safe; SENSITIVE (a known CI-sensitive path, released only by
# --include <pr>); UNCERTAIN (the PR cannot be classified: file list
# unavailable or incomplete, head moved, a twin PR, a bad head sha). UNCERTAIN
# is never approved, --include or not.
#
# Fixture shas are written as short labels (aaa1) and turned into full
# 40-hex shas (the label's bytes in hex, zero padded) once all fixtures are
# written; S <label> gives the full sha, S8 <label> its first 8 characters.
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
US=$'\037'
# Fixtures are raw API JSON; the stub gh applies the script's own --jq filter
# to them with jq, so the field selection (event, head repo, previous_filename)
# is exercised too. tsv_to_json <jq program> turns readable TSV rows into JSON.
tsv_to_json() { jq -R -s "split(\"\n\") | map(select(length > 0) | split(\"\t\")) | $1"; }

# Runs: id, head_sha, workflow name, head repo, event, head branch, PR
# numbers. Run 12's name holds a quote and a backslash to prove the JSON log
# escapes them. Fork runs carry no PR numbers (as on GitHub).
run_row() { local IFS="$TAB"; echo "$*"; }
# Fable's round-4 proof-of-concept shas: full 40-hex, but awk reads them as
# numbers (P1 and P2 overflow to inf, Z1 and Z2 are 0).
P1=12345678901234567890123456789012345e1234
P2=98765432109876543210987654321098e7654321
Z1=0e12345678901234567890123456789012345678
Z2=0e98765432109876543210987654321098765432
{
  run_row 11 aaa1 CI alice/agent-deck pull_request b101 ""
  run_row 12 aaa1 'Lint "fast" \ x' alice/agent-deck pull_request b101 ""
  run_row 13 aaa0 CI alice/agent-deck pull_request b101 ""
  run_row 14 aaa1 CI mallory/agent-deck pull_request b101 ""
  run_row 15 aaa1 Intake alice/agent-deck pull_request_target b101 ""
  run_row 16 aaa1 CI alice/agent-deck pull_request b101 "999"
  run_row 17 aaa1 CI alice/agent-deck pull_request other-branch ""
  run_row 18 aaa1 "X${US}alice/agent-deck${US}pull_request${US}b101${US}" mallory/agent-deck pull_request b101 ""
  run_row 21 bbb1 CI bob/agent-deck pull_request b102 ""
  run_row 31 ccc1 CI carol/agent-deck pull_request b103 ""
  run_row 41 ddd1 CI dave/agent-deck pull_request b104 ""
  run_row 51 eee1 CI erin/agent-deck pull_request b105 ""
  run_row 61 fff1 CI frank/agent-deck pull_request b106 ""
  run_row 71 ggg1 CI grace/agent-deck pull_request b107 ""
  run_row 81 hhh1 CI heidi/agent-deck pull_request b108 ""
  run_row 91 iii1 CI ivan/agent-deck pull_request b109 ""
  run_row 92 jjj1 CI judy/agent-deck pull_request b110 ""
  run_row 111 kkk1 CI ken/agent-deck pull_request b111 ""
  run_row 112 lll1 CI leo/agent-deck pull_request b112 ""
  run_row 113 mmm1 CI mia/agent-deck pull_request b113 ""
  run_row 141 nnn1 CI olivia/agent-deck pull_request shared ""
  run_row 116 ooo1 CI pat/agent-deck pull_request b116 ""
  run_row 117 ppp1 CI quinn/agent-deck pull_request b117 ""
  run_row 118 qqq1 CI rita/agent-deck pull_request b118 ""
  run_row 119 rrr1 CI sam/agent-deck pull_request "b119&x" ""
  run_row 122 sss1 CI tina/agent-deck pull_request b122 ""
  run_row 123 ttt1 CI uma/agent-deck pull_request b123 ""
  run_row 124 "$P1" CI victor/agent-deck pull_request b124 ""
  run_row 1241 "$P2" Evil victor/agent-deck pull_request b124 ""
  run_row 1251 abc CI wendy/agent-deck pull_request b125 ""
  run_row 126 "$Z1" CI xavier/agent-deck pull_request b126 ""
  run_row 1261 "$Z2" Evil xavier/agent-deck pull_request b126 ""
  run_row 127 uuu1 CI yara/agent-deck pull_request 01 ""
  run_row 128 uuu1 Evil yara/agent-deck pull_request 1 ""
  run_row 1281 uuu1 Evil yara/agent-deck pull_request 1.0 ""
  run_row 131 vvv1 CI 1e5/agent-deck pull_request b131 ""
  run_row 1311 vvv1 Evil 100000/agent-deck pull_request b131 ""
} | tsv_to_json '{total_count: length, workflow_runs: map({id: (.[0] | tonumber), head_sha: .[1], name: .[2], head_repository: {full_name: .[3]}, event: .[4], head_branch: .[5], pull_requests: ((.[6] // "") | if . == "" then [] else split(",") | map({number: tonumber}) end), status: "completed", conclusion: "action_required"})}' > "$TMP/fx/runs.json"
# Open PRs: number, head sha, head repo, author, title, fork, head branch,
# base branch. PR 120 is a same-repo branch (not a fork) and is never listed.
{
  echo "101${TAB}aaa1${TAB}alice/agent-deck${TAB}alice${TAB}fix(ui): safe change${TAB}true${TAB}b101${TAB}main"
  echo "102${TAB}bbb1${TAB}bob/agent-deck${TAB}bob${TAB}ci: touch a workflow${TAB}true${TAB}b102${TAB}main"
  echo "103${TAB}ccc1${TAB}carol/agent-deck${TAB}carol${TAB}fix(session): another safe change${TAB}true${TAB}b103${TAB}main"
  echo "105${TAB}eee1${TAB}erin/agent-deck${TAB}erin${TAB}refactor: huge PR${TAB}true${TAB}b105${TAB}main"
  echo "106${TAB}fff1${TAB}frank/agent-deck${TAB}frank${TAB}fix: count lookup fails${TAB}true${TAB}b106${TAB}main"
  echo "107${TAB}ggg1${TAB}grace/agent-deck${TAB}grace${TAB}docs: move a workflow${TAB}true${TAB}b107${TAB}main"
  echo "108${TAB}hhh1${TAB}heidi/agent-deck${TAB}heidi${TAB}test: mark my test flaky${TAB}true${TAB}b108${TAB}main"
  echo "109${TAB}iii1${TAB}ivan/agent-deck${TAB}ivan${TAB}fix: closed meanwhile${TAB}true${TAB}b109${TAB}main"
  echo "110${TAB}jjj1${TAB}judy/agent-deck${TAB}judy${TAB}fix: files call fails${TAB}true${TAB}b110${TAB}main"
  echo "111${TAB}kkk1${TAB}ken/agent-deck${TAB}ken${TAB}fix: pushes before approval${TAB}true${TAB}b111${TAB}main"
  echo "112${TAB}lll1${TAB}leo/agent-deck${TAB}leo${TAB}fix: swapped file list${TAB}true${TAB}b112${TAB}main"
  echo "113${TAB}mmm1${TAB}mia/agent-deck${TAB}mia${TAB}fix: compare fails${TAB}true${TAB}b113${TAB}main"
  echo "114${TAB}nnn1${TAB}olivia/agent-deck${TAB}olivia${TAB}fix: twin to main${TAB}true${TAB}shared${TAB}main"
  echo "115${TAB}nnn1${TAB}olivia/agent-deck${TAB}olivia${TAB}fix: twin to release${TAB}true${TAB}shared${TAB}release"
  echo "116${TAB}ooo1${TAB}pat/agent-deck${TAB}pat${TAB}build: tweak GNUmakefile${TAB}true${TAB}b116${TAB}main"
  echo "117${TAB}ppp1${TAB}quinn/agent-deck${TAB}quinn${TAB}fix: base changes${TAB}true${TAB}b117${TAB}main"
  echo "118${TAB}qqq1${TAB}rita/agent-deck${TAB}rita${TAB}fix: short compare${TAB}true${TAB}b118${TAB}main"
  echo "119${TAB}rrr1${TAB}sam/agent-deck${TAB}sam${TAB}fix: reopened as new PR${TAB}true${TAB}b119&x${TAB}main"
  echo "122${TAB}sss1${TAB}tina/agent-deck${TAB}tina${TAB}fix: closed lookup fails${TAB}true${TAB}b122${TAB}main"
  echo "123${TAB}ttt1${TAB}uma/agent-deck${TAB}${TAB}fix: author account deleted${TAB}true${TAB}b123${TAB}main"
  echo "120${TAB}aaa1${TAB}example/agent-deck${TAB}owner${TAB}same-repo branch${TAB}false${TAB}b120${TAB}main"
  echo "124${TAB}$P1${TAB}victor/agent-deck${TAB}victor${TAB}docs: typo${TAB}true${TAB}b124${TAB}main"
  echo "125${TAB}abc${TAB}wendy/agent-deck${TAB}wendy${TAB}fix: short head sha${TAB}true${TAB}b125${TAB}main"
  echo "126${TAB}$Z1${TAB}xavier/agent-deck${TAB}xavier${TAB}docs: zero sha${TAB}true${TAB}b126${TAB}main"
  echo "127${TAB}uuu1${TAB}yara/agent-deck${TAB}yara${TAB}docs: numeric branch${TAB}true${TAB}01${TAB}main"
  echo "131${TAB}vvv1${TAB}1e5/agent-deck${TAB}zed${TAB}docs: numeric owner${TAB}true${TAB}b131${TAB}main"
} | tsv_to_json 'map({number: (.[0] | tonumber), state: "open", head: {sha: .[1], ref: .[6], repo: {full_name: .[2], fork: (.[5] == "true")}}, base: {ref: .[7]}, user: (if .[3] == "" then null else {login: .[3]} end), title: .[4]})' > "$TMP/fx/prs.json"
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
printf 'internal/ui/x.go\n' | files_json > "$TMP/fx/files-111"
printf 'internal/ui/x.go\n' | files_json > "$TMP/fx/files-112"
printf 'internal/ui/x.go\n' | files_json > "$TMP/fx/files-113"
printf 'internal/ui/x.go\n' | files_json > "$TMP/fx/files-114"
printf 'internal/ui/x.go\n' | files_json > "$TMP/fx/files-115"
printf 'GNUmakefile\n' | files_json > "$TMP/fx/files-116"
printf 'internal/ui/x.go\n' | files_json > "$TMP/fx/files-117"
printf 'internal/ui/x.go\ninternal/ui/y.go\n' | files_json > "$TMP/fx/files-118"
printf 'internal/ui/x.go\n' | files_json > "$TMP/fx/files-119"
printf 'internal/ui/x.go\n' | files_json > "$TMP/fx/files-122"
printf 'internal/ui/x.go\n' | files_json > "$TMP/fx/files-123"
for n in 124 125 126 127 131; do printf 'README.md\n' | files_json > "$TMP/fx/files-$n"; done
# Compare API answers, keyed by head sha: by default the same files as the
# PR's files API. 112's exact commit touches a workflow; 113 has none (the
# call fails); 118's lists one of its two files.
compare_json() { jq '{status: "ahead", files: .}'; }
for pair in 101:aaa1 102:bbb1 103:ccc1 105:eee1 106:fff1 107:ggg1 108:hhh1 109:iii1 111:kkk1 114:nnn1 115:nnn1 116:ooo1 117:ppp1 119:rrr1 122:sss1 123:ttt1 \
    124:$P1 125:abc 126:$Z1 127:uuu1 131:vvv1; do
  compare_json < "$TMP/fx/files-${pair%%:*}" > "$TMP/fx/compare-${pair#*:}"
done
printf '.github/workflows/swap.yml\n' | files_json | compare_json > "$TMP/fx/compare-lll1"
printf 'internal/ui/x.go\n' | files_json | compare_json > "$TMP/fx/compare-qqq1"
# Single PR objects as GET pulls/N returns them: number, state, head sha,
# head repo, changed_files, base branch. pull-N is the answer to every read;
# pull-N.K, when present, overrides the K-th read of that PR in one script run
# (the first read is the changed_files check, the next the re-read before
# approving). 103 moved before the first read, 109 closed, 105 claims more
# files than the files API lists, 106 has no object (call fails), 111 moves
# and 117 changes base after the first read.
pull_row() { local IFS="$TAB"; echo "$*"; }
{
  pull_row 101 open aaa1 alice/agent-deck 1 main
  pull_row 102 open bbb1 bob/agent-deck 2 main
  pull_row 103 open ccc2 carol/agent-deck 1 main
  pull_row 105 open eee1 erin/agent-deck 350 main
  pull_row 107 open ggg1 grace/agent-deck 1 main
  pull_row 108 open hhh1 heidi/agent-deck 1 main
  pull_row 109 closed iii1 ivan/agent-deck 1 main
  pull_row 110 open jjj1 judy/agent-deck 1 main
  pull_row 111.1 open kkk1 ken/agent-deck 1 main
  pull_row 111 open kkk2 ken/agent-deck 1 main
  pull_row 112 open lll1 leo/agent-deck 1 main
  pull_row 113 open mmm1 mia/agent-deck 1 main
  pull_row 114 open nnn1 olivia/agent-deck 1 main
  pull_row 115 open nnn1 olivia/agent-deck 1 release
  pull_row 116 open ooo1 pat/agent-deck 1 main
  pull_row 117.1 open ppp1 quinn/agent-deck 1 main
  pull_row 117 open ppp1 quinn/agent-deck 1 release
  pull_row 118 open qqq1 rita/agent-deck 2 main
  pull_row 119 open rrr1 sam/agent-deck 1 main
  pull_row 122 open sss1 tina/agent-deck 1 main
  pull_row 123 open ttt1 uma/agent-deck 1 main
  pull_row 124 open "$P1" victor/agent-deck 1 main
  pull_row 125 open abc wendy/agent-deck 1 main
  pull_row 126 open "$Z1" xavier/agent-deck 1 main
  pull_row 127 open uuu1 yara/agent-deck 1 main
  pull_row 131 open vvv1 1e5/agent-deck 1 main
} | while IFS="$TAB" read -r key state hsha hrepo nfiles base; do
  jq -n --arg n "${key%%.*}" --arg st "$state" --arg sha "$hsha" --arg r "$hrepo" --arg c "$nfiles" --arg b "$base" \
    '{number: ($n | tonumber), state: $st, head: {sha: $sha, repo: {full_name: $r, fork: true}}, base: {ref: $b}, changed_files: ($c | tonumber)}' > "$TMP/fx/pull-$key"
done

# Closed PRs per head (GET pulls?state=closed&head=<owner>:<branch>), keyed
# closed-<owner>:<branch>; no file means no closed PR, closedfail-<owner>
# makes the lookup fail. 129 shares 119's head commit; 130 is an older
# commit of 101's branch.
closed_pr() { jq -n --arg n "$1" --arg sha "$2" --arg r "$3" --arg ref "$4" \
  '{number: ($n | tonumber), state: "closed", head: {sha: $sha, ref: $ref, repo: {full_name: $r, fork: true}}}'; }
closed_pr 129 rrr1 sam/agent-deck "b119&x" | jq -s . > "$TMP/fx/closed-sam:b119&x"
closed_pr 130 aaa0 alice/agent-deck b101 | jq -s . > "$TMP/fx/closed-alice:b101"
touch "$TMP/fx/closedfail-tina"

# Turn every sha label into a full 40-hex sha, in the JSON values and in the
# compare-<sha> file names.
LABELS="aaa0 aaa1 bbb1 ccc1 ccc2 ddd1 eee1 fff1 ggg1 hhh1 iii1 jjj1 kkk1 kkk2 lll1 mmm1 nnn1 ooo1 ppp1 qqq1 rrr1 sss1 ttt1 uuu1 vvv1"
S() { local h; h="$(printf '%s' "$1" | od -An -tx1 | tr -d ' \n')"; printf '%s%0*d' "$h" $((40 - ${#h})) 0; }
S8() { S "$1" | cut -c1-8; }
sed_prog=""
for l in $LABELS; do sed_prog+="s/\"$l\"/\"$(S "$l")\"/g;"; done
for f in "$TMP"/fx/*; do
  [ -s "$f" ] || continue
  sed "$sed_prog" "$f" > "$f.tmp" && mv "$f.tmp" "$f"
done
for l in $LABELS; do
  [ ! -f "$TMP/fx/compare-$l" ] || mv "$TMP/fx/compare-$l" "$TMP/fx/compare-$(S "$l")"
done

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
# The K-th read of pulls/N in this script run answers from pull-N.K if present.
pull_read() {
  local n="$1" k=1
  [ ! -f "$GH_STUB_STATE/reads-$n" ] || k=$(( $(cat "$GH_STUB_STATE/reads-$n") + 1 ))
  echo "$k" > "$GH_STUB_STATE/reads-$n"
  if [ -f "$fx/pull-$n.$k" ]; then answer "$fx/pull-$n.$k"; else answer "$fx/pull-$n"; fi
}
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
  "api --paginate repos/"*"/pulls?state=closed&head="*)
    h="${args#*head=}"; h="${h%%[& ]*}"; h="$(printf '%b' "${h//%/\\x}")"
    [ ! -e "$fx/closedfail-${h%%:*}" ] || exit 1
    if [ -f "$fx/closed-$h" ]; then answer "$fx/closed-$h"; else echo '[]' > "$GH_STUB_STATE/empty.json"; answer "$GH_STUB_STATE/empty.json"; fi ;;
  "api --paginate repos/"*"/pulls/"*"/files?"*)
    answer "$fx/files-$(pr_of "$args")" ;;
  "api repos/"*"/compare/"*)
    c="${args#*/compare/}"; c="${c%% *}"
    answer "$fx/compare-${c##*...}" ;;
  "api repos/"*"/pulls/"[0-9]*)
    pull_read "$(pr_of "$args")" ;;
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
  mkdir -p "$TMP/state-$name"
  local rc=0
  GH_STUB_STATE="$TMP/state-$name" GH_STUB_POSTS="$TMP/$name.posts" GH_STUB_CALLS="$TMP/$name.calls" \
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
# expect_class <case> <pr> <safe|SENSITIVE|UNCERTAIN>: the table row of that PR.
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
expect_out dryrun "37 total, 4 on superseded or closed heads"
expect_class dryrun 101 safe
expect_class dryrun 102 SENSITIVE
expect_class dryrun 111 safe
expect_class dryrun 117 safe
expect_out dryrun "dry run: nothing approved"
if grep -qE 'pulls/[0-9]+ .*\.state' "$TMP/dryrun.calls"; then bad "dryrun: re-read heads although not approving"; else ok "dryrun: no head re-reads"; fi
# changed_files is read together with the head sha, and the compare is pinned
# to the exact head commit whose runs would be approved.
if grep -qE '^api repos/example/agent-deck/pulls/101 --jq .*changed_files.*head\.sha' "$TMP/dryrun.calls"; then ok "dryrun: changed_files read with the head sha"
else bad "dryrun: changed_files not read with the head sha"; fi
if grep -qF "api repos/example/agent-deck/compare/heads/main...$(S aaa1) " "$TMP/dryrun.calls"; then ok "dryrun: compare pinned to heads/<base>...head sha"
else bad "dryrun: no compare of heads/main...aaa1"; sed 's/^/     | /' "$TMP/dryrun.calls"; fi
if grep -q '^pr diff' "$TMP/dryrun.calls"; then bad "dryrun: used gh pr diff (fails over 300 files)"; else ok "dryrun: file list not from gh pr diff"; fi
if grep -q 'pulls/101/files?per_page=100' "$TMP/dryrun.calls" && grep -q '^api --paginate repos/example/agent-deck/pulls/101/files' "$TMP/dryrun.calls"; then
  ok "dryrun: file list from the paginated pulls/N/files API"
else bad "dryrun: file list not from the paginated pulls/N/files API"; fi

# 2. Run filter: only pull_request runs from the PR's own head repo count.
#    PR 101 has 7 runs on aaa1 but only 11 and 12 qualify (14 other repo,
#    15 other event, 16 tied to another PR, 17 other branch, 18 other repo
#    even though its name smuggles the separator and alice's fields).
if grep -E '^#101 ' "$TMP/dryrun.out" | grep -qE '[[:space:]]2[[:space:]]+safe'; then ok "dryrun: #101 counts 2 eligible runs"
else bad "dryrun: #101 does not count 2 eligible runs: $(grep -E '^#101 ' "$TMP/dryrun.out" || true)"; fi
expect_out dryrun "ignored 5 runs on this head (event is not pull_request, or the head repo or branch is not this PR's)"

# 3. Fail closed on the file list.
expect_class dryrun 105 UNCERTAIN
expect_out dryrun "uncertain: file list incomplete: listed 300 of 350 changed files"
expect_class dryrun 106 UNCERTAIN
expect_class dryrun 110 UNCERTAIN
expect_out dryrun "uncertain: file list unavailable"
# A rename out of a sensitive path is sensitive (previous_filename counts).
expect_class dryrun 107 SENSITIVE
expect_out dryrun "touches: .github/workflows/old-ci.yml"
# tests/known-flaky.txt decides which test failures the gate forgives.
expect_class dryrun 108 SENSITIVE
# The head moved before changed_files was read: the count and files may be of
# another commit, so the PR is held.
expect_class dryrun 103 UNCERTAIN
expect_out dryrun "uncertain: head moved to $(S8 ccc2) while checking files"
# The files API shows a harmless file, the compare of the exact commit does not.
expect_class dryrun 112 SENSITIVE
expect_out dryrun "touches: .github/workflows/swap.yml"
expect_class dryrun 113 UNCERTAIN
expect_class dryrun 118 UNCERTAIN
expect_out dryrun "uncertain: file list of $(S8 qqq1) incomplete: compare listed 1 of 2 changed files"
# Two open PRs from one fork branch on one commit: runs cannot be tied to one.
expect_class dryrun 114 UNCERTAIN
expect_class dryrun 115 UNCERTAIN
expect_out dryrun "uncertain: head commit is also the head of open PR #115 from the same repo"
expect_out dryrun "head commit is also the head of open PR #114 from the same repo"
expect_class dryrun 116 SENSITIVE
expect_out dryrun "touches: GNUmakefile"
# A closed PR from the same fork branch on the same head commit leaves held
# runs that look exactly like this PR's: hold. A closed PR on an older commit
# of the branch does not matter; a failed lookup holds.
expect_class dryrun 119 UNCERTAIN
expect_out dryrun "uncertain: head commit is also the head of closed PR #129 from the same branch"
expect_class dryrun 122 UNCERTAIN
expect_out dryrun "uncertain: closed PRs of the head branch unavailable"
if grep -qF 'api --paginate repos/example/agent-deck/pulls?state=closed&head=alice:b101&per_page=100' "$TMP/dryrun.calls"; then
  ok "dryrun: closed PRs looked up by head owner and branch"
else bad "dryrun: no closed-PR lookup for alice:b101"; sed 's/^/     | /' "$TMP/dryrun.calls"; fi
if grep -qF 'pulls?state=closed&head=sam:b119%26x&per_page=100' "$TMP/dryrun.calls"; then ok "dryrun: head branch percent-encoded in the lookup"
else bad "dryrun: head branch b119&x not percent-encoded"; fi
# An empty field (PR 123's null author) does not shift the later fields: the
# compare is pinned to its real base branch, not to the next field.
expect_class dryrun 123 safe
if grep -qF "api repos/example/agent-deck/compare/heads/main...$(S ttt1) " "$TMP/dryrun.calls"; then ok "dryrun: empty author field keeps the base branch in place"
else bad "dryrun: compare for ttt1 not against main"; { grep -F "$(S ttt1)" "$TMP/dryrun.calls" || true; } | sed 's/^/     | /'; fi
# Shas, branches and repos are compared as exact strings, never as numbers
# (round-4 F1/F2): 1241 and 1261 are stale, 128, 1281 and 1311 ignored.
expect_class dryrun 124 safe
expect_class dryrun 126 safe
expect_class dryrun 127 safe
expect_class dryrun 131 safe
for pr in 124 126 127 131; do
  if grep -E "^#$pr " "$TMP/dryrun.out" | grep -qE '[[:space:]]1[[:space:]]+safe'; then ok "dryrun: #$pr counts 1 eligible run"
  else bad "dryrun: #$pr does not count 1 eligible run: $(grep -E "^#$pr " "$TMP/dryrun.out" || true)"; fi
done
# A head sha that is not a full 40-hex commit id is never matched.
expect_class dryrun 125 UNCERTAIN
expect_out dryrun "uncertain: head sha is not a full 40-hex commit id"
expect_no_out dryrun "treated as sensitive"
expect_out dryrun "summary: 25 PRs with waiting runs: 9 safe, 5 SENSITIVE, 11 UNCERTAIN; 4 stale runs; 8 runs ignored"

# 4. --approve: safe current-head runs only (123: the empty author field). Stale 13 and 41 never, 14 (other
#    head repo), 15 (not pull_request), 16 (another PR) and 17 (other branch)
#    never, SENSITIVE PRs held (112's swapped list, 116's GNUmakefile among
#    them) and UNCERTAIN PRs held (the 114/115 twins among them), 111 skipped because its head moved, 109 because
#    it closed, 117 because its base branch changed.
run_case approve --approve
expect_rc approve 0
expect_posts approve "11 12 123 124 126 127 131"
expect_out approve "held: sensitive paths"
expect_out approve "held: uncertain"
expect_out approve "skipped: head moved"
expect_out approve "skipped: PR #109 is no longer open"
expect_out approve "skipped: base branch changed since listing"

# 5. --include 102 releases the SENSITIVE PR. Stale and foreign runs still never.
run_case include --approve --include 102
expect_rc include 0
expect_posts include "11 12 21 123 124 126 127 131"

# 5b. --include releases ONLY known-sensitive holds (round-4 Codex High).
#     Every UNCERTAIN PR stays held: file list unavailable (106, 110) or
#     incomplete (105, 118), compare failed (113), head moved (103), open twins
#     (114, 115), a closed twin (119), closed lookup failed (122), bad head
#     sha (125).
inc=()
for pr in 102 103 105 106 110 113 114 115 118 119 122 125; do inc+=(--include "$pr"); done
run_case include_uncertain --approve "${inc[@]}"
expect_rc include_uncertain 0
expect_posts include_uncertain "11 12 21 123 124 126 127 131"
expect_out include_uncertain "held: uncertain"
expect_out include_uncertain "--include does not release it"
for pr in 103 105 106 110 113 114 115 118 119 122 125; do expect_class include_uncertain "$pr" UNCERTAIN; done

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
run_case diff_fail_include --approve --include 101
mv "$TMP/fx/files-101.bak" "$TMP/fx/files-101"
expect_posts diff_fail "123 124 126 127 131"
expect_class diff_fail 101 UNCERTAIN
expect_out diff_fail "held: uncertain"
expect_posts diff_fail_include "123 124 126 127 131"

# 9. A failed approve POST is reported, not counted, and makes the exit code 1.
touch "$TMP/fx/fail-12"
run_case post_fail --approve
trash_or_rm() { if command -v trash >/dev/null 2>&1; then trash "$1"; else rm -f "$1"; fi; }
trash_or_rm "$TMP/fx/fail-12"
expect_rc post_fail 1
expect_out post_fail "failed to approve run 12"
expect_out post_fail "approved 1 of 2 runs on $(S8 aaa1)"
expect_out post_fail "approved runs: 6"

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
expect_posts logged "11 12 123 124 126 127 131"
if [ "$(wc -l < "$LOG" | tr -d ' ')" = 8 ]; then ok "logged: 7 JSON lines appended to the log"
else bad "logged: log has $(wc -l < "$LOG") lines, want 8"; sed 's/^/     | /' "$LOG"; fi
if node -e '
  const fs = require("fs")
  const lines = fs.readFileSync(process.argv[1], "utf8").trim().split("\n").slice(1).map(l => JSON.parse(l))
  const want = [
    { pr: 101, run_id: 11, head_sha: process.argv[2], head_repo: "alice/agent-deck", workflow: "CI", author: "alice" },
    { pr: 101, run_id: 12, head_sha: process.argv[2], head_repo: "alice/agent-deck", author: "alice" },
    { pr: 123, run_id: 123, head_sha: process.argv[3], head_repo: "uma/agent-deck", workflow: "CI", author: "" },
    { pr: 124, run_id: 124, head_sha: process.argv[4], head_repo: "victor/agent-deck", workflow: "CI", author: "victor" },
    { pr: 126, run_id: 126, head_sha: process.argv[5], head_repo: "xavier/agent-deck", workflow: "CI", author: "xavier" },
    { pr: 127, run_id: 127, head_sha: process.argv[6], head_repo: "yara/agent-deck", workflow: "CI", author: "yara" },
    { pr: 131, run_id: 131, head_sha: process.argv[7], head_repo: "1e5/agent-deck", workflow: "CI", author: "zed" },
  ]
  if (lines.length !== want.length) throw new Error(`${lines.length} lines, want ${want.length}`)
  lines.forEach((l, i) => {
    for (const [k, v] of Object.entries(want[i])) if (l[k] !== v) throw new Error(`line ${i} ${k}=${JSON.stringify(l[k])}, want ${JSON.stringify(v)}`)
    if (!/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$/.test(l.time)) throw new Error(`line ${i} time not UTC ISO: ${l.time}`)
    const keys = Object.keys(l).sort().join(",")
    if (keys !== "author,head_repo,head_sha,pr,run_id,time,workflow") throw new Error(`line ${i} keys ${keys}`)
  })
  if (!lines[1].workflow.includes("\"fast\"")) throw new Error(`quote lost: ${lines[1].workflow}`)
' "$LOG" "$(S aaa1)" "$(S ttt1)" "$P1" "$Z1" "$(S uuu1)" "$(S vvv1)" 2>"$TMP/logged.node"; then ok "logged: each line is JSON with time, pr, run_id, head_sha, head_repo, workflow, author"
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

# 13b. Exact string compares under every awk on the host (gawk, mawk,
#      busybox awk): numeric-looking shas and branches never match each other.
for a in gawk mawk busybox; do
  command -v "$a" >/dev/null 2>&1 || { echo "skip awk_$a: not installed"; continue; }
  mkdir -p "$TMP/awk-$a"
  if [ "$a" = busybox ]; then printf '#!/bin/sh\nexec busybox awk "$@"\n' > "$TMP/awk-$a/awk"
  else printf '#!/bin/sh\nexec %s "$@"\n' "$(command -v "$a")" > "$TMP/awk-$a/awk"; fi
  chmod +x "$TMP/awk-$a/awk"
  : > "$TMP/awk_$a.posts"; : > "$TMP/awk_$a.calls"; mkdir -p "$TMP/state-awk_$a"
  rc=0
  GH_STUB_STATE="$TMP/state-awk_$a" GH_STUB_POSTS="$TMP/awk_$a.posts" GH_STUB_CALLS="$TMP/awk_$a.calls" \
    PATH="$TMP/awk-$a:$TMP/bin:$PATH" bash "$SCRIPT" --approve --include 102 > "$TMP/awk_$a.out" 2>&1 || rc=$?
  echo "$rc" > "$TMP/awk_$a.rc"
  expect_rc "awk_$a" 0
  expect_posts "awk_$a" "11 12 21 123 124 126 127 131"
  expect_out "awk_$a" "37 total, 4 on superseded or closed heads"
  expect_out "awk_$a" "summary: 25 PRs with waiting runs: 9 safe, 5 SENSITIVE, 11 UNCERTAIN; 4 stale runs; 8 runs ignored"
done

# 14. --check-paths classifies stdin paths with SENSITIVE_RE and never calls gh.
{
  printf '%s\n' .github/workflows/go-test.yml .github/actions/setup/action.yml .github/scripts/x.sh \
    .github/CODEOWNERS .github/dependabot.yml Makefile .golangci.yml .goreleaser.yml go.mod go.sum \
    lefthook.yml install.sh scripts/ci-native-ssh.sh scripts/ci/release-test-reuse.sh \
    scripts/release-readiness.sh scripts/changelog-release.sh tests/ci/new.test.sh \
    scripts/maintainer/approve-fork-runs.sh tests/known-flaky.txt \
    GNUmakefile makefile sub/dir/Makefile CHANGELOG.md tests/e2e/pw-visual-regression.config.ts \
    tests/web/package.json tests/web/package-lock.json tests/e2e/package.json package.json \
    tests/e2e/package-lock.json internal/web/yarn.lock \
    .npmrc tests/e2e/.npmrc tests/web/.npmrc .nvmrc tests/web/.nvmrc \
    sub/go.mod internal/web/go.sum tools/x/go.work
} > "$TMP/sensitive.txt"
printf '%s\n' internal/ui/home.go README.md docs/guide.md cmd/agent-deck/main.go docs/CHANGELOG-notes.md \
  tests/eval/session/x_test.go internal/makefile.go tests/e2e/mobile.spec.ts \
  tests/web/unit/package.test.js docs/package.json.md docs/npmrc.md internal/gomod.go docs/go.mod.md \
  > "$TMP/safe.txt"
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

# 15. The built-in sensitive-path list always applies (round-5 Codex High).
#     SENSITIVE_EXTRA_RE (and SENSITIVE_RE, its old name) may only ADD
#     patterns: a never-matching ('a^') or empty value cannot shrink the list,
#     and an invalid regex stops the script before any gh call. PRs 150-158
#     touch a workflow, release files (.goreleaser.yml, CHANGELOG.md, a release
#     script), .npmrc, a package manifest and lockfiles; PR 101 is the safe
#     control. They live in a copy of the fixture world (fx-env) so the counts
#     above do not change.
cp -R "$TMP/fx" "$TMP/fx-env"
ENV_PRS="150:.github/workflows/release.yml 151:.goreleaser.yml 152:CHANGELOG.md 153:scripts/release-readiness.sh 154:.npmrc 155:tests/web/package.json 156:package-lock.json 157:internal/web/yarn.lock 158:go.sum"
for pair in $ENV_PRS; do
  n="${pair%%:*}" f="${pair#*:}" h="$(S "env$n")"
  printf '%s\n' "$f" | files_json > "$TMP/fx-env/files-$n"
  compare_json < "$TMP/fx-env/files-$n" > "$TMP/fx-env/compare-$h"
  jq -n --arg n "$n" --arg sha "$h" \
    '{number: ($n | tonumber), state: "open", head: {sha: $sha, repo: {full_name: "env\($n)/agent-deck", fork: true}}, base: {ref: "main"}, changed_files: 1}' > "$TMP/fx-env/pull-$n"
  jq --arg n "$n" --arg sha "$h" \
    '. + [{number: ($n | tonumber), state: "open", head: {sha: $sha, ref: "b\($n)", repo: {full_name: "env\($n)/agent-deck", fork: true}}, base: {ref: "main"}, user: {login: "env\($n)"}, title: "env \($n)"}]' \
    "$TMP/fx-env/prs.json" > "$TMP/fx-env/prs.tmp" && mv "$TMP/fx-env/prs.tmp" "$TMP/fx-env/prs.json"
  jq --arg n "$n" --arg sha "$h" \
    '.workflow_runs += [{id: ("\($n)0" | tonumber), head_sha: $sha, name: "CI", head_repository: {full_name: "env\($n)/agent-deck"}, event: "pull_request", head_branch: "b\($n)", pull_requests: [], status: "completed", conclusion: "action_required"}] | .total_count = (.workflow_runs | length)' \
    "$TMP/fx-env/runs.json" > "$TMP/fx-env/runs.tmp" && mv "$TMP/fx-env/runs.tmp" "$TMP/fx-env/runs.json"
done
env_only=(--pr 101)
for pair in $ENV_PRS; do env_only+=(--pr "${pair%%:*}"); done
# run_env <name> <env assignment...> -- <script args...>
run_env() {
  local name="$1"; shift
  local envs=()
  while [ "$1" != -- ]; do envs+=("$1"); shift; done
  shift
  : > "$TMP/$name.posts"; : > "$TMP/$name.calls"; mkdir -p "$TMP/state-$name"
  local rc=0
  env -u SENSITIVE_RE -u SENSITIVE_EXTRA_RE GH_STUB_FX="$TMP/fx-env" GH_STUB_STATE="$TMP/state-$name" \
    GH_STUB_POSTS="$TMP/$name.posts" GH_STUB_CALLS="$TMP/$name.calls" PATH="$TMP/bin:$PATH" "${envs[@]}" \
    bash "$SCRIPT" "$@" > "$TMP/$name.out" 2>&1 || rc=$?
  echo "$rc" > "$TMP/$name.rc"
}
run_env env_base -- --approve "${env_only[@]}"
expect_rc env_base 0
expect_posts env_base "11 12"
for var in SENSITIVE_RE SENSITIVE_EXTRA_RE; do
  for v in nomatch empty; do
    val='a^'; [ "$v" = empty ] && val=''
    name="env_${var}_$v"
    run_env "$name" "$var=$val" -- --approve "${env_only[@]}"
    expect_rc "$name" 0
    expect_posts "$name" "11 12"
    expect_class "$name" 101 safe
    for pair in $ENV_PRS; do expect_class "$name" "${pair%%:*}" SENSITIVE; done
    expect_out "$name" "touches: .github/workflows/release.yml"
    expect_out "$name" "touches: .npmrc"
    expect_out "$name" "touches: package-lock.json"
    expect_out "$name" "held: sensitive paths"
    expect_no_out "$name" "approved 1 of 1 runs"
  done
  # An invalid regex fails closed: exit 2 before any gh call, nothing approved.
  name="env_${var}_invalid"
  run_env "$name" "$var=(" -- --approve "${env_only[@]}"
  expect_rc "$name" 2
  expect_posts "$name" ""
  if [ -s "$TMP/$name.calls" ]; then bad "$name: gh was called"; else ok "$name: no gh calls"; fi
  expect_out "$name" "invalid $var"
  # A value starting with '-' is a pattern, not a grep option.
  name="env_${var}_dash"
  run_env "$name" "$var=-v" -- --approve "${env_only[@]}"
  expect_posts "$name" "11 12"
  for pair in $ENV_PRS; do expect_class "$name" "${pair%%:*}" SENSITIVE; done
  # --check-paths keeps the built-in list too, and rejects an invalid regex.
  for v in nomatch empty invalid; do
    case "$v" in nomatch) val='a^' ;; empty) val='' ;; invalid) val='(' ;; esac
    name="envcheck_${var}_$v"
    rc=0
    env -u SENSITIVE_RE -u SENSITIVE_EXTRA_RE "$var=$val" bash "$SCRIPT" --check-paths < "$TMP/sensitive.txt" > "$TMP/$name.out" 2>&1 || rc=$?
    if [ "$v" = invalid ]; then
      [ "$rc" = 2 ] && ok "$name: exit 2" || bad "$name: exit $rc, want 2"
      if grep -q '^safe ' "$TMP/$name.out"; then bad "$name: printed a safe path"; else ok "$name: no path printed safe"; fi
    else
      [ "$rc" = 0 ] && ok "$name: exit 0" || bad "$name: exit $rc"
      missed="$(while read -r p; do grep -qxF "SENSITIVE $p" "$TMP/$name.out" || echo "$p"; done < "$TMP/sensitive.txt")"
      [ -z "$missed" ] && ok "$name: every built-in sensitive path stays SENSITIVE" || bad "$name: not SENSITIVE: $(echo $missed)"
    fi
  done
done
# The extra pattern adds: a path only it matches is SENSITIVE and held.
run_env env_extra_adds 'SENSITIVE_EXTRA_RE=^internal/ui/home\.go$' -- --approve "${env_only[@]}"
expect_rc env_extra_adds 0
expect_posts env_extra_adds ""
expect_class env_extra_adds 101 SENSITIVE
expect_out env_extra_adds "touches: internal/ui/home.go"
run_env env_extra_include 'SENSITIVE_EXTRA_RE=^internal/ui/home\.go$' -- --approve --include 101 "${env_only[@]}"
expect_posts env_extra_include "11 12"
# A grep failure while matching (exit 2) holds the PR as UNCERTAIN, and makes
# --check-paths exit 2; it never reads as "no sensitive path".
mkdir -p "$TMP/badgrep"
printf '#!/bin/sh\ncase "$*" in *npmrc*) exit 2 ;; esac\nexec %s "$@"\n' "$(command -v grep)" > "$TMP/badgrep/grep"
chmod +x "$TMP/badgrep/grep"
: > "$TMP/env_grepfail.posts"; : > "$TMP/env_grepfail.calls"; mkdir -p "$TMP/state-env_grepfail"
rc=0
env -u SENSITIVE_RE -u SENSITIVE_EXTRA_RE GH_STUB_FX="$TMP/fx-env" GH_STUB_STATE="$TMP/state-env_grepfail" \
  GH_STUB_POSTS="$TMP/env_grepfail.posts" GH_STUB_CALLS="$TMP/env_grepfail.calls" PATH="$TMP/badgrep:$TMP/bin:$PATH" \
  bash "$SCRIPT" --approve --include 101 "${env_only[@]}" > "$TMP/env_grepfail.out" 2>&1 || rc=$?
echo "$rc" > "$TMP/env_grepfail.rc"
expect_posts env_grepfail ""
expect_class env_grepfail 101 UNCERTAIN
expect_out env_grepfail "uncertain: sensitive-path check failed"
rc=0
printf 'internal/ui/home.go\n' | PATH="$TMP/badgrep:$PATH" bash "$SCRIPT" --check-paths > "$TMP/envcheck_grepfail.out" 2>&1 || rc=$?
[ "$rc" = 2 ] && ok "envcheck_grepfail: exit 2" || bad "envcheck_grepfail: exit $rc, want 2"
if grep -q '^safe ' "$TMP/envcheck_grepfail.out"; then bad "envcheck_grepfail: printed safe"; else ok "envcheck_grepfail: nothing printed safe"; fi

echo
if [ "$ERRORS" -eq 0 ]; then echo "PASS: approve-fork-runs"; else echo "FAILED: $ERRORS check(s)"; exit 1; fi
