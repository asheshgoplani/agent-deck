#!/usr/bin/env bash
# approve-fork-runs.sh: list, and on request approve, fork PR workflow runs that
# GitHub holds at `action_required` ("Approve and run") for first-time contributors.
#
# Default is a read-only dry run: nothing is written unless --approve is passed
# (and, for PRs that touch CI plumbing, an explicit --include). Approvals run
# maintainer-side, on a schedule, with the maintainer's own gh login:
#   approve-fork-runs.sh --approve --log <file>
# (GitHub API calls only; it never checks out or runs fork code). The
# scheduled workflow .github/workflows/approve-fork-runs.yml runs it from the
# default branch as a read-only dry-run report and can never approve.
#
# Safety model:
#   * A run is approved only when its event is `pull_request`, its head_sha is
#     the CURRENT head of an OPEN fork PR, its head repository and head branch
#     are that PR's, and its pull_requests list is empty (GitHub leaves it
#     empty for fork runs) or names that PR. Shas, repos and branches are
#     compared as exact strings (awk would compare numeric-looking values such
#     as 0e123... or 01 as numbers), and the PR head must be a full 40-hex
#     commit id. Runs on superseded or closed heads
#     are counted as stale; other runs on the head are counted as ignored.
#     Neither is ever approved (nor deleted) by this script.
#   * Fork runs carry no PR number, so a run is tied to its PR by head commit
#     and head repo. If another open PR from the same head repo has the same
#     head commit (say, the same branch opened against two base branches), or
#     a closed PR from the same head branch had the same head commit (say, it
#     was closed and reopened as a new PR), the runs cannot be told apart and
#     the PR is held as UNCERTAIN. If the closed PRs cannot be listed, the PR
#     is UNCERTAIN too.
#   * Classes: safe (approved by --approve); SENSITIVE (a changed file is a
#     known CI-sensitive path; approved only with --include <pr>); UNCERTAIN
#     (the PR cannot be classified: see the holds above and below; never
#     approved, --include or not; fix the cause or approve by hand).
#   * A PR whose changed files touch a CI- or release-sensitive path
#     (SENSITIVE_RE) is held unless named with --include, because
#     `pull_request` runs execute the workflow files and scripts from the PR's
#     own merge ref: read those by hand first. Two file lists are checked,
#     old names of renamed files included: the paginated pulls/N/files API
#     (the PR as it is now) and the compare API for heads/<base>...<head sha>
#     (pinned to the exact commit whose runs are approved, so a force-push in
#     between cannot swap in a harmless file list). The PR is UNCERTAIN when
#     either list
#     cannot be read, when either lists a different number of files than the
#     PR's changed_files (compare lists at most 300, so bigger PRs are held),
#     or when the PR's head was no longer the listed commit when
#     changed_files was read.
#   * SENSITIVE_RE covers every repo-local file a workflow runs, the files
#     its steps hand to actions (with:), every package manifest and lockfile
#     (npm ci runs their install scripts), .npmrc and .nvmrc, and go.mod /
#     go.sum / go.work at any depth;
#     tests/ci/approve-fork-runs-sensitive.test.cjs fails when one is missed.
#   * The PR is re-read right before approving; if it closed, its head moved,
#     its head repo changed or its base branch changed, the PR is skipped.
#   * Approved fork `pull_request` runs still get a read-only GITHUB_TOKEN and no
#     repo secrets; approval does not change that. It does spend runner minutes
#     and lets the PR's code execute on a GitHub-hosted runner.
#
# Usage:
#   approve-fork-runs.sh                    # dry run: table of waiting PRs
#   approve-fork-runs.sh --approve          # approve current-head runs of safe PRs
#   approve-fork-runs.sh --approve --include 2551 --include 2554
#       (releases SENSITIVE PRs only; UNCERTAIN PRs stay held)
#   approve-fork-runs.sh --pr 2550          # limit to one PR (repeatable)
#   approve-fork-runs.sh --approve --log approvals.jsonl
#       append one JSON line per approved run (time in UTC, pr, run_id,
#       head_sha, head_repo, workflow, author) and print it too
#   approve-fork-runs.sh --check-paths < paths.txt
#       print "SENSITIVE <path>" or "safe <path>" per stdin line; no gh calls
# Env: REPO (owner/name; default parsed from the git origin remote),
#      SENSITIVE_EXTRA_RE (extended regex over changed paths; paths it
#      matches are SENSITIVE IN ADDITION to the built-in SENSITIVE_RE below,
#      which always applies and cannot be replaced or shrunk). An environment
#      SENSITIVE_RE (the old name) is also only added. An empty value adds
#      nothing; an invalid regex stops the script (exit 2) before any gh call.
# Needs gh, logged in (or GH_TOKEN) with read access to PRs and Actions, and
# Actions write for --approve. Nothing here prints or logs the token.
set -euo pipefail

# Built-in list: always applies; the environment can only add to it.
BUILTIN_SENSITIVE_RE='^(\.github/|([^/]+/)*(package(-lock)?\.json|npm-shrinkwrap\.json|yarn\.lock|pnpm-lock\.yaml|\.npmrc|\.nvmrc|go\.(mod|sum|work|work\.sum))$|(docs/)?CODEOWNERS$|([^/]+/)*(GNU)?[Mm]akefile$|[^/]*\.mk$|\.golangci|\.goreleaser|lefthook\.ya?ml$|install\.sh$|uninstall\.sh$|\.lighthouserc\.json$|sandbox/Dockerfile$|bench/(run-docker\.sh$|Dockerfile|baseline/)|tools/(bench|funccheck|docsgen)/|scripts/(ci|release|changelog-release\.sh$|check-fix-has-test|check-flake-gate|maintainer/|runtime-health/|watchdog/|verify-[^/]*$|verify-[^/]*\.d/|go-test-split|check-site-csp\.sh$|check-site-links\.py$|install-hugo\.sh$)|tests/(ci/|known-flaky|lighthouse/|comms_matrix/|e2e/pw-visual-regression\.config\.ts$)|CHANGELOG\.md$)'
EXTRA_RES=()
for var in SENSITIVE_EXTRA_RE SENSITIVE_RE; do
  # Read the environment value before SENSITIVE_RE is set to the built-in list.
  val="${!var-}"
  [ -z "$val" ] || EXTRA_RES+=("$var" "$val")
done
SENSITIVE_RE="$BUILTIN_SENSITIVE_RE"
readonly BUILTIN_SENSITIVE_RE SENSITIVE_RE
# grep -E arguments: the built-in list plus each extra pattern (-e, so a
# pattern starting with '-' is never read as an option). A path is sensitive
# when ANY of them matches.
GREP_SENSITIVE=(-E -e "$SENSITIVE_RE")
APPROVE=0
CHECK_PATHS=0
LOG=""
INCLUDE=()
ONLY=()

die() { echo "approve-fork-runs: $*" >&2; exit 2; }

# Each extra pattern must be a valid regex (grep exit 2 = error): fail closed.
i=0
while [ "$i" -lt "${#EXTRA_RES[@]}" ]; do
  var="${EXTRA_RES[$i]}" val="${EXTRA_RES[$((i + 1))]}"
  rc=0
  printf 'x\n' | grep -E -e "$val" >/dev/null 2>&1 || rc=$?
  [ "$rc" -le 1 ] || die "invalid $var (not an extended regex): '$val'"
  GREP_SENSITIVE+=(-e "$val")
  i=$((i + 2))
done

while [ $# -gt 0 ]; do
  case "$1" in
    --approve) APPROVE=1 ;;
    --check-paths) CHECK_PATHS=1 ;;
    --include|--pr)
      [ $# -ge 2 ] || die "$1 needs a PR number"
      case "$2" in '' | *[!0-9]*) die "$1 needs a PR number, got '$2'" ;; esac
      if [ "$1" = --include ]; then INCLUDE+=("$2"); else ONLY+=("$2"); fi
      shift ;;
    --log)
      [ $# -ge 2 ] && [ -n "$2" ] || die "--log needs a file"
      LOG="$2"
      shift ;;
    -h|--help) awk 'NR > 1 && /^#/ { sub(/^# ?/, ""); print; next } NR > 1 { exit }' "$0"; exit 0 ;;
    *) die "unknown arg: $1" ;;
  esac
  shift
done

# --check-paths: classify paths from stdin with the same regex, no network.
if [ "$CHECK_PATHS" -eq 1 ]; then
  while IFS= read -r p || [ -n "$p" ]; do
    [ -n "$p" ] || continue
    rc=0
    printf '%s\n' "$p" | grep -q "${GREP_SENSITIVE[@]}" || rc=$?
    case "$rc" in
      0) echo "SENSITIVE $p" ;;
      1) echo "safe $p" ;;
      *) die "sensitive-path check failed (grep exit $rc) on: $p" ;;
    esac
  done
  exit 0
fi

if [ -n "$LOG" ]; then
  # Fail before any API call if the log cannot be written.
  { : >> "$LOG"; } 2>/dev/null || die "cannot write --log file: $LOG"
fi

if [ -z "${REPO:-}" ]; then
  origin="$(git remote get-url origin 2>/dev/null || true)"
  REPO="$(printf '%s\n' "${origin%/}" | sed -nE 's#^.*github\.com[:/]+([^/]+/[^/]+)$#\1#p' | sed -E 's#\.git$##')"
  [ -n "$REPO" ] || die "set REPO=owner/name (could not parse a GitHub origin remote: '${origin}')"
fi

# Bash 3.2 treats "${arr[@]}" of an empty array as unbound under set -u, so
# callers check the length first.
in_list() { local x="$1" y; shift; for y in "$@"; do [ "$x" = "$y" ] && return 0; done; return 1; }

# Fork-written text (titles, logins, file names) is printed for a human and
# copied into a markdown job summary: drop control characters and backticks.
clean() { printf '%s' "$1" | tr -d '\000-\037\140\177'; }

# Percent-encode a branch name for a query string (bytes, not characters).
uri() {
  local LC_ALL=C s="$1" out="" c i
  for ((i = 0; i < ${#s}; i++)); do
    c="${s:i:1}"
    case "$c" in [A-Za-z0-9._~/-]) out+="$c" ;; *) out+="$(printf '%%%02X' "'$c")" ;; esac
  done
  printf '%s' "$out"
}

# API rows are joined with the ASCII unit separator (0x1f), not a tab: a tab
# is IFS whitespace, so `read` would merge an empty field with the next one
# and shift every later field. Control characters (0x1f among them) are
# dropped from every value, so a value can never hold the separator; null
# becomes an empty field.
US=$'\037'
ROW='def row: map(if . == null then "" else tostring end | explode | map(select(. > 31 and . != 127)) | implode) | join("\u001f");'

# JSON string literal for the --log line.
json_str() {
  local s
  s="$(printf '%s' "$1" | tr -d '\000-\010\013\014\016-\037\177')"
  s="${s//\\/\\\\}"; s="${s//\"/\\\"}"; s="${s//$'\t'/\\t}"; s="${s//$'\n'/\\n}"; s="${s//$'\r'/\\r}"
  s="${s//\`/\\u0060}"
  printf '"%s"' "$s"
}

# One row per held run: id, head_sha, workflow name, head repo, event,
# head branch, PR numbers GitHub tied it to (comma list, empty for forks).
runs="$(gh api --paginate "repos/$REPO/actions/runs?status=action_required&per_page=100" \
  --jq "$ROW"' .workflow_runs[] | [.id, .head_sha, .name, .head_repository.full_name, .event, .head_branch, ((.pull_requests // []) | map(.number | tostring) | join(","))] | row')"
# One row per open PR: number, head sha, head repo, author, head branch,
# base branch, fork flag, title. Same-repo PRs are listed only to spot two PRs
# that share a head; only fork PRs are approved.
all_prs="$(gh api --paginate "repos/$REPO/pulls?state=open&per_page=100" \
  --jq "$ROW"' .[] | [.number, .head.sha, .head.repo.full_name, .user.login, .head.ref, .base.ref, (.head.repo.fork == true), .title] | row')"
prs="$(printf '%s\n' "$all_prs" | awk -F"$US" '$7 == "true"')"

heads="$(printf '%s\n' "$prs" | cut -d "$US" -f2 | tr '\n' ' ')"
total="$(printf '%s\n' "$runs" | awk 'NF{c++} END{print c+0}')"
stale="$(printf '%s\n' "$runs" | awk -F"$US" -v heads="$heads" '
  BEGIN { n = split(heads, a, " "); for (i = 1; i <= n; i++) h["" a[i]] = 1 }
  NF && !(("" $2) in h) { c++ } END { print c+0 }')"
echo "action_required runs: $total total, $stale on superseded or closed heads (never approved by this script)"
# The runs API returns at most 1000 results when filtering by status; runs past
# that cap are not listed and so are simply not approved this time.
if [ "$total" -ge 1000 ]; then
  echo "note: GitHub caps this listing at 1000 runs; re-run after approving to reach the rest"
fi
echo
printf '%-6s %-16s %-5s %-9s %s\n' PR AUTHOR RUNS CLASS TITLE

approved=0
failed=0
n_prs=0
n_safe=0
n_sens=0
n_unc=0
ignored_total=0
# awk compares two numeric-looking values (a sha like 0e1234... or
# 123...e45, a branch like 01) as NUMBERS, so 0e12 == 0e98 and 01 == 1.
# Every awk test of a sha, repo, branch or PR number below forces string
# context with ("" x), so they match only as exact strings.
while IFS="$US" read -r pr sha hrepo author href bref _fork title <&3; do
  [ -n "$pr" ] || continue
  if [ ${#ONLY[@]} -gt 0 ] && ! in_list "$pr" "${ONLY[@]}"; then continue; fi
  on_head="$(printf '%s\n' "$runs" | awk -F"$US" -v s="$sha" '("" $2) == ("" s)' | awk 'NF{c++} END{print c+0}')"
  [ "$on_head" -gt 0 ] || continue
  # Eligible: pull_request runs on this head from the PR's own head repo and
  # branch, not tied by GitHub to some other PR.
  eligible="$(printf '%s\n' "$runs" | awk -F"$US" -v s="$sha" -v r="$hrepo" -v b="$href" -v p="$pr" '
    ("" $2) == ("" s) && ("" $4) == ("" r) && ("" $5) == "pull_request" && ("" $6) == ("" b) &&
    (("" $7) == "" || index("," $7 ",", "," p ",") > 0) { print $1 FS $3 }')"
  n=0
  [ -z "$eligible" ] || n="$(printf '%s\n' "$eligible" | wc -l | tr -d ' ')"
  ignored=$((on_head - n))
  ignored_total=$((ignored_total + ignored))
  [ "$n" -gt 0 ] || { echo "#$pr: ignored $ignored runs on this head (event is not pull_request, or the head repo or branch is not this PR's)"; continue; }
  n_prs=$((n_prs + 1))

  # Another open PR from the same head repo on the same head commit: its runs
  # look exactly like this PR's, so they cannot be tied to one PR. Hold.
  twins="$(printf '%s\n' "$all_prs" | awk -F"$US" -v s="$sha" -v r="$hrepo" -v p="$pr" '("" $2) == ("" s) && ("" $3) == ("" r) && ("" $1) != ("" p) { printf "%s#%s", sep, $1; sep = " " }')"
  # Changed files, old names of renames included. changed_files and the head
  # sha come from one read, so the count is the count of the listed commit.
  # hold: why the PR cannot be classified (UNCERTAIN); hits: the known
  # sensitive paths it touches (SENSITIVE).
  hold=""
  hits=""
  closed_twins=""
  if [ -z "$twins" ] && [[ "$sha" =~ ^[0-9a-f]{40}$ ]]; then
    # A closed PR from the same fork branch on the same head commit (say the
    # PR was closed and reopened as a new one) can leave held runs that look
    # exactly like this PR's too. Held as well; a failed lookup holds.
    if closed="$(gh api --paginate "repos/$REPO/pulls?state=closed&head=${hrepo%%/*}:$(uri "$href")&per_page=100" \
        --jq "$ROW"' .[] | [.number, .head.sha] | row')"; then
      closed_twins="$(printf '%s\n' "$closed" | awk -F"$US" -v s="$sha" -v p="$pr" '("" $2) == ("" s) && ("" $1) != ("" p) { printf "%s#%s", sep, $1; sep = " " }')"
    else
      closed_twins=unavailable
    fi
  fi
  if ! [[ "$sha" =~ ^[0-9a-f]{40}$ ]]; then
    hold="head sha is not a full 40-hex commit id"
  elif [ -n "$twins" ]; then
    hold="head commit is also the head of open PR $twins from the same repo; runs cannot be tied to one PR"
  elif [ "$closed_twins" = unavailable ]; then
    hold="closed PRs of the head branch unavailable"
  elif [ -n "$closed_twins" ]; then
    hold="head commit is also the head of closed PR $closed_twins from the same branch; runs cannot be tied to one PR"
  elif ! meta="$(gh api "repos/$REPO/pulls/$pr" --jq "$ROW"' [.changed_files, .head.sha] | row')"; then
    hold="file list unavailable"
  else
    IFS="$US" read -r changed meta_sha <<<"$meta" || true
    case "$changed" in '' | *[!0-9]*) changed=unknown ;; esac
    case "$bref" in '' | *[!A-Za-z0-9._/-]*) bref="" ;; esac
    if [ "${meta_sha:-}" != "$sha" ]; then
      hold="head moved to ${meta_sha:0:8} while checking files"
    elif [ -z "$bref" ]; then
      hold="unexpected base branch name"
    elif ! rows="$(gh api --paginate "repos/$REPO/pulls/$pr/files?per_page=100" --jq "$ROW"' .[] | [.filename, (.previous_filename // "")] | row')" \
       || ! pinned="$(gh api "repos/$REPO/compare/heads/$bref...$sha" --jq "$ROW"' .files // [] | .[] | [.filename, (.previous_filename // "")] | row')"; then
      hold="file list unavailable"
    else
      listed="$(printf '%s\n' "$rows" | awk 'NF{c++} END{print c+0}')"
      listed_pinned="$(printf '%s\n' "$pinned" | awk 'NF{c++} END{print c+0}')"
      if [ "$listed" != "$changed" ]; then
        hold="file list incomplete: listed $listed of $changed changed files"
      elif [ "$listed_pinned" != "$changed" ]; then
        hold="file list of ${sha:0:8} incomplete: compare listed $listed_pinned of $changed changed files"
      else
        # grep exit 1 is "no sensitive path"; anything above 1 is an error
        # and holds the PR (it must never read as "no sensitive path").
        grc=0
        hits="$(printf '%s\n%s\n' "$rows" "$pinned" | tr "$US" '\n' | grep "${GREP_SENSITIVE[@]}")" || grc=$?
        if [ "$grc" -gt 1 ]; then
          hold="sensitive-path check failed"
          hits=""
        else
          hits="$(printf '%s\n' "$hits" | sed '/^$/d' | sort -u)"
        fi
      fi
    fi
  fi
  class=safe
  if [ -n "$hold" ]; then class=UNCERTAIN; n_unc=$((n_unc + 1))
  elif [ -n "$hits" ]; then class=SENSITIVE; n_sens=$((n_sens + 1))
  else n_safe=$((n_safe + 1)); fi
  t="$(clean "$title")"
  printf '%-6s %-16s %-5s %-9s %s\n' "#$pr" "$(clean "$author")" "$n" "$class" "${t:0:60}"
  if [ -n "$hold" ]; then
    echo "         uncertain: $(clean "$hold")"
  elif [ -n "$hits" ]; then
    printf '%s\n' "$hits" | while IFS= read -r h; do echo "         touches: $(clean "$h")"; done
  fi
  if [ "$ignored" -gt 0 ]; then
    echo "         ignored $ignored runs on this head (event is not pull_request, or the head repo or branch is not this PR's)"
  fi

  [ "$APPROVE" -eq 1 ] || continue
  if [ "$class" = UNCERTAIN ]; then
    echo "         held: uncertain, the PR cannot be classified; --include does not release it"
    continue
  fi
  if [ "$class" = SENSITIVE ] && { [ ${#INCLUDE[@]} -eq 0 ] || ! in_list "$pr" "${INCLUDE[@]}"; }; then
    echo "         held: sensitive paths; re-run with --include $pr after reading the diff"
    continue
  fi
  # Re-read the PR right before approving so a push (or close) in between is
  # not approved blind.
  live="$(gh api "repos/$REPO/pulls/$pr" --jq "$ROW"' [.state, .head.sha, .head.repo.full_name, .base.ref] | row' || true)"
  IFS="$US" read -r live_state live_sha live_repo live_base <<<"$live" || true
  if [ "${live_state:-}" != open ]; then
    echo "         skipped: PR #$pr is no longer open"
    continue
  fi
  if [ "${live_sha:-}" != "$sha" ]; then
    echo "         skipped: head moved to ${live_sha:0:8} since listing"
    continue
  fi
  if [ "${live_repo:-}" != "$hrepo" ]; then
    echo "         skipped: head repo changed since listing"
    continue
  fi
  if [ "${live_base:-}" != "$bref" ]; then
    echo "         skipped: base branch changed since listing"
    continue
  fi
  ok=0
  while IFS="$US" read -r id wname; do
    if gh api -X POST "repos/$REPO/actions/runs/$id/approve" --silent; then
      ok=$((ok + 1))
      line="$(printf '{"time":%s,"pr":%d,"run_id":%d,"head_sha":%s,"head_repo":%s,"workflow":%s,"author":%s}' \
        "$(json_str "$(date -u +%Y-%m-%dT%H:%M:%SZ)")" "$pr" "$id" "$(json_str "$sha")" \
        "$(json_str "$hrepo")" "$(json_str "$wname")" "$(json_str "$author")")"
      echo "         approval: $line"
      [ -z "$LOG" ] || printf '%s\n' "$line" >> "$LOG"
    else
      failed=$((failed + 1))
      echo "         failed to approve run $id" >&2
    fi
  done <<EOF
$eligible
EOF
  approved=$((approved + ok))
  echo "         approved $ok of $n runs on ${sha:0:8}"
done 3<<EOF
$prs
EOF

echo
echo "summary: $n_prs PRs with waiting runs: $n_safe safe, $n_sens SENSITIVE, $n_unc UNCERTAIN; $stale stale runs; $ignored_total runs ignored"
if [ "$APPROVE" -eq 1 ]; then
  echo "approved runs: $approved"
  [ "$failed" -eq 0 ] || { echo "failed approvals: $failed" >&2; exit 1; }
else
  echo "dry run: nothing approved (pass --approve)"
fi
