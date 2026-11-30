#!/usr/bin/env bash
# approve-fork-runs.sh: list, and on request approve, fork PR workflow runs that
# GitHub holds at `action_required` ("Approve and run") for first-time contributors.
#
# Default is a read-only dry run: nothing is written unless --approve is passed
# (and, for PRs that touch CI plumbing, an explicit --include). The scheduled
# workflow .github/workflows/approve-fork-runs.yml runs it every 30 minutes from
# the default branch; a maintainer can run it by hand with their own gh login.
#
# Safety model:
#   * A run is approved only when its event is `pull_request`, its head_sha is
#     the CURRENT head of an OPEN fork PR, and its head repository is that PR's
#     head repository. Runs on superseded or closed heads are counted as stale;
#     other runs on the head (another event or head repo) are counted as
#     ignored. Neither is ever approved (nor deleted) by this script.
#   * A PR whose changed files (paginated pulls/N/files API, old names of
#     renamed files included) touch a CI- or release-sensitive path
#     (SENSITIVE_RE) is held unless named with --include, because
#     `pull_request` runs execute the workflow files and scripts from the PR's
#     own merge ref: read those by hand first. If the file list cannot be read,
#     or lists fewer files than the PR's changed_files, the PR is held too.
#   * SENSITIVE_RE covers every repo-local file a workflow runs;
#     tests/ci/approve-fork-runs-sensitive.test.cjs fails when one is missed.
#   * The PR is re-read right before approving; if its head moved, its head
#     repo changed or it closed, the PR is skipped.
#   * Approved fork `pull_request` runs still get a read-only GITHUB_TOKEN and no
#     repo secrets; approval does not change that. It does spend runner minutes
#     and lets the PR's code execute on a GitHub-hosted runner.
#
# Usage:
#   approve-fork-runs.sh                    # dry run: table of waiting PRs
#   approve-fork-runs.sh --approve          # approve current-head runs of safe PRs
#   approve-fork-runs.sh --approve --include 2551 --include 2554
#   approve-fork-runs.sh --pr 2550          # limit to one PR (repeatable)
#   approve-fork-runs.sh --approve --log approvals.jsonl
#       append one JSON line per approved run (time in UTC, pr, run_id,
#       head_sha, head_repo, workflow, author) and print it too
#   approve-fork-runs.sh --check-paths < paths.txt
#       print "SENSITIVE <path>" or "safe <path>" per stdin line; no gh calls
# Env: REPO (owner/name; default parsed from the git origin remote),
#      SENSITIVE_RE (extended regex over changed paths; default below).
# Needs gh, logged in (or GH_TOKEN) with read access to PRs and Actions, and
# Actions write for --approve. Nothing here prints or logs the token.
set -euo pipefail

DEFAULT_SENSITIVE_RE='^(\.github/|(docs/)?CODEOWNERS$|Makefile$|[^/]*\.mk$|\.golangci|\.goreleaser|go\.(mod|sum|work|work\.sum)$|lefthook\.ya?ml$|install\.sh$|uninstall\.sh$|\.lighthouserc\.json$|sandbox/Dockerfile$|bench/(run-docker\.sh$|Dockerfile|baseline/)|tools/(bench|funccheck)/|scripts/(ci|release|changelog-release\.sh$|check-fix-has-test|maintainer/|runtime-health/|watchdog/|verify-[^/]*$|verify-[^/]*\.d/|go-test-split)|tests/(ci/|known-flaky|lighthouse/|comms_matrix/))'
SENSITIVE_RE="${SENSITIVE_RE:-$DEFAULT_SENSITIVE_RE}"
APPROVE=0
CHECK_PATHS=0
LOG=""
INCLUDE=()
ONLY=()

die() { echo "approve-fork-runs: $*" >&2; exit 2; }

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
    if printf '%s\n' "$p" | grep -qE "$SENSITIVE_RE"; then echo "SENSITIVE $p"; else echo "safe $p"; fi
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

# JSON string literal for the --log line.
json_str() {
  local s
  s="$(printf '%s' "$1" | tr -d '\000-\010\013\014\016-\037\177')"
  s="${s//\\/\\\\}"; s="${s//\"/\\\"}"; s="${s//$'\t'/\\t}"; s="${s//$'\n'/\\n}"; s="${s//$'\r'/\\r}"
  s="${s//\`/\\u0060}"
  printf '"%s"' "$s"
}

# One TSV row per held run: id, head_sha, workflow name, head repo, event.
runs="$(gh api --paginate "repos/$REPO/actions/runs?status=action_required&per_page=100" \
  --jq '.workflow_runs[] | [.id, .head_sha, .name, (.head_repository.full_name // ""), .event] | @tsv')"
# One TSV row per open PR whose head lives in a fork: number, head sha, head
# repo, author, title.
prs="$(gh api --paginate "repos/$REPO/pulls?state=open&per_page=100" \
  --jq '.[] | select(.head.repo.fork == true) | [.number, .head.sha, .head.repo.full_name, .user.login, .title] | @tsv')"

heads="$(printf '%s\n' "$prs" | cut -f2 | tr '\n' ' ')"
total="$(printf '%s\n' "$runs" | awk 'NF{c++} END{print c+0}')"
stale="$(printf '%s\n' "$runs" | awk -F'\t' -v heads="$heads" '
  BEGIN { n = split(heads, a, " "); for (i = 1; i <= n; i++) h[a[i]] = 1 }
  NF && !($2 in h) { c++ } END { print c+0 }')"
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
ignored_total=0
while IFS=$'\t' read -r pr sha hrepo author title <&3; do
  [ -n "$pr" ] || continue
  if [ ${#ONLY[@]} -gt 0 ] && ! in_list "$pr" "${ONLY[@]}"; then continue; fi
  on_head="$(printf '%s\n' "$runs" | awk -F'\t' -v s="$sha" '$2 == s' | awk 'NF{c++} END{print c+0}')"
  [ "$on_head" -gt 0 ] || continue
  # Eligible: pull_request runs on this head from the PR's own head repo.
  eligible="$(printf '%s\n' "$runs" | awk -F'\t' -v s="$sha" -v r="$hrepo" '$2 == s && $4 == r && $5 == "pull_request" { print $1 "\t" $3 }')"
  n=0
  [ -z "$eligible" ] || n="$(printf '%s\n' "$eligible" | wc -l | tr -d ' ')"
  ignored=$((on_head - n))
  ignored_total=$((ignored_total + ignored))
  [ "$n" -gt 0 ] || { echo "#$pr: ignored $ignored runs on this head (event is not pull_request, or the head repo is not $(clean "$hrepo"))"; continue; }
  n_prs=$((n_prs + 1))

  # Changed files, old names of renames included, from the paginated files API
  # (gh pr diff fails past 300 files). The count must match changed_files.
  hits=""
  if changed="$(gh api "repos/$REPO/pulls/$pr" --jq .changed_files)" \
     && rows="$(gh api --paginate "repos/$REPO/pulls/$pr/files?per_page=100" --jq '.[] | [.filename, (.previous_filename // "")] | @tsv')"; then
    listed="$(printf '%s\n' "$rows" | awk 'NF{c++} END{print c+0}')"
    case "$changed" in '' | *[!0-9]*) changed=unknown ;; esac
    if [ "$listed" != "$changed" ]; then
      hits="(file list incomplete: listed $listed of $changed changed files, treated as sensitive)"
    else
      hits="$(printf '%s\n' "$rows" | tr '\t' '\n' | grep -E "$SENSITIVE_RE" | sort -u || true)"
    fi
  else
    hits="(file list unavailable, treated as sensitive)"
  fi
  class=safe
  [ -z "$hits" ] || class=SENSITIVE
  if [ "$class" = safe ]; then n_safe=$((n_safe + 1)); else n_sens=$((n_sens + 1)); fi
  t="$(clean "$title")"
  printf '%-6s %-16s %-5s %-9s %s\n' "#$pr" "$(clean "$author")" "$n" "$class" "${t:0:60}"
  if [ -n "$hits" ]; then
    printf '%s\n' "$hits" | while IFS= read -r h; do echo "         touches: $(clean "$h")"; done
  fi
  if [ "$ignored" -gt 0 ]; then
    echo "         ignored $ignored runs on this head (event is not pull_request, or the head repo is not $(clean "$hrepo"))"
  fi

  [ "$APPROVE" -eq 1 ] || continue
  if [ "$class" = SENSITIVE ] && { [ ${#INCLUDE[@]} -eq 0 ] || ! in_list "$pr" "${INCLUDE[@]}"; }; then
    echo "         held: sensitive paths; re-run with --include $pr after reading the diff"
    continue
  fi
  # Re-read the PR right before approving so a push (or close) in between is
  # not approved blind.
  live="$(gh api "repos/$REPO/pulls/$pr" --jq '[.state, .head.sha, .head.repo.full_name] | @tsv' || true)"
  IFS=$'\t' read -r live_state live_sha live_repo <<<"$live" || true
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
  ok=0
  while IFS=$'\t' read -r id wname; do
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
echo "summary: $n_prs PRs with waiting runs: $n_safe safe, $n_sens SENSITIVE; $stale stale runs; $ignored_total runs ignored"
if [ "$APPROVE" -eq 1 ]; then
  echo "approved runs: $approved"
  [ "$failed" -eq 0 ] || { echo "failed approvals: $failed" >&2; exit 1; }
else
  echo "dry run: nothing approved (pass --approve)"
fi
