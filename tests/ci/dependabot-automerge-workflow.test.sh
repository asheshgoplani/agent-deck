#!/usr/bin/env bash
# Guards issue #2131's Dependabot auto-merge workflow (PR #2141): auto-merge
# is only enabled for a PR that dependabot[bot] opened from a branch of this
# repo, only for patch/minor bumps, never for a PR touching .github/, and the
# workflow never self-approves the PR it is merging.
#
# The eligibility checks run the real "Decide" step script (extracted with
# Python's YAML parser) against a fake gh, so they test behaviour: any API
# error, a short or empty file list, or a .github/ path must leave the PR
# ineligible (fail closed).

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
WORKFLOW="$ROOT/.github/workflows/dependabot-automerge.yml"
ERRORS=0

fail() {
  echo "FAIL: $1" >&2
  ERRORS=$((ERRORS + 1))
}

pass() {
  echo "PASS: $1"
}

if [[ ! -f "$WORKFLOW" ]]; then
  fail "workflow file not found: $WORKFLOW"
  exit 1
fi

TMP="$(mktemp -d)"
trap 'trash "$TMP" 2>/dev/null || gio trash "$TMP" 2>/dev/null || command rm -rf "$TMP"' EXIT

# yq_get <python expression over `wf`>: prints the value as JSON. The YAML
# 1.1 key `on` parses as True, so `on` is exposed as wf_on.
yq_get() {
  python3 -I -c '
import json, sys, yaml
wf = yaml.safe_load(open(sys.argv[1]))
wf_on = wf.get("on", wf.get(True))
print(json.dumps(eval(sys.argv[2])))
' "$WORKFLOW" "$1"
}

# (1) Gate: the PR author and the head repo, never github.actor.
JOB_IF=$(yq_get 'wf["jobs"]["automerge"]["if"]')
WANT_IF='"github.event.pull_request.user.login == '"'"'dependabot[bot]'"'"' && github.event.pull_request.head.repo.full_name == github.repository"'
if [[ "$JOB_IF" == "$WANT_IF" ]]; then
  pass "job is gated on the PR author being dependabot[bot] and the head repo being this repo"
else
  fail "job if must be exactly $WANT_IF, got $JOB_IF"
fi
# Comments may explain why; only YAML content counts.
CODE=$(grep -vE '^[[:space:]]*#' "$WORKFLOW")
if grep -Fq 'github.actor' <<<"$CODE"; then
  fail "workflow must not use the spoofable github.actor anywhere"
else
  pass "workflow never uses github.actor"
fi
if grep -Fq 'skip-verification' <<<"$CODE"; then
  fail "fetch-metadata must never set skip-verification"
else
  pass "fetch-metadata keeps its own author/commit verification (no skip-verification)"
fi

# (2) Run the real decide step against a fake gh.
yq_get '[s for s in wf["jobs"]["automerge"]["steps"] if s.get("id") == "decide"][0]["run"]' \
  | python3 -I -c 'import json,sys; sys.stdout.write(json.load(sys.stdin))' >"$TMP/decide.sh"

mkdir -p "$TMP/bin"
# Fake gh: FAKE_PR_JSON / FAKE_FILES_JSON hold the API answers (a JSON array of
# pages for the files list); FAKE_FAIL names an endpoint that errors. --jq is
# applied with the real jq so the step's own filter is what runs.
cat >"$TMP/bin/gh" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
[[ "$1" == "api" ]] || { echo "fake gh: unexpected command: $*" >&2; exit 2; }
shift
paginate=0 jqf="." path=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --paginate) paginate=1; shift ;;
    --jq) jqf="$2"; shift 2 ;;
    -*) echo "fake gh: unexpected flag $1" >&2; exit 2 ;;
    *) path="$1"; shift ;;
  esac
done
echo "$path" >>"$FAKE_GH_LOG"
case "$path" in
  */files*)
    [[ "${FAKE_FAIL:-}" == files ]] && { echo "HTTP 500" >&2; exit 1; }
    if [[ "$paginate" == 1 ]]; then
      jq -c '.[]' <<<"$FAKE_FILES_JSON" | while read -r page; do jq -r "$jqf" <<<"$page"; done
    else
      jq -c '.[0]' <<<"$FAKE_FILES_JSON" | jq -r "$jqf"
    fi
    ;;
  repos/*/pulls/*)
    [[ "${FAKE_FAIL:-}" == pr ]] && { echo "HTTP 502" >&2; exit 1; }
    jq -r "$jqf" <<<"$FAKE_PR_JSON"
    ;;
  *) echo "fake gh: unexpected path $path" >&2; exit 2 ;;
esac
EOF
chmod +x "$TMP/bin/gh"

# files_pages <count> [extra json objects...]: pages of 100 plain files.
files_pages() {
  python3 -I -c '
import json, sys
n = int(sys.argv[1])
files = [{"filename": "go.sum" if i == 0 else f"vendor/f{i}.go"} for i in range(n)]
files += [json.loads(x) for x in sys.argv[2:]]
print(json.dumps([files[i:i + 100] for i in range(0, len(files), 100)] or [[]]))
' "$@"
}

# decide <name> <update-type> <pr json> <files pages json> [fail endpoint]
# Prints the eligible= value the step wrote.
decide() {
  local name="$1" out
  name="$(tr -c 'A-Za-z0-9\n' '_' <<<"$1")"
  out="$TMP/$name.out"
  : >"$out"
  env -i PATH="$TMP/bin:$PATH" HOME="$TMP" GITHUB_OUTPUT="$out" FAKE_GH_LOG="$TMP/$name.gh" \
    UPDATE_TYPE="$2" FAKE_PR_JSON="$3" FAKE_FILES_JSON="$4" FAKE_FAIL="${5:-}" \
    PR_NUMBER=42 REPO=owner/repo GH_TOKEN=x \
    bash -e "$TMP/decide.sh" >"$TMP/$name.log" 2>&1 || echo "exit=$?" >>"$out"
  grep -E '^(eligible=|exit=)' "$out" | tr '\n' ' ' | sed 's/ $//'
}

# expect <name> <want> <args for decide...>
expect() {
  local name="$1" want="$2"
  shift 2
  local got
  got="$(decide "$name" "$@")"
  local safe
  safe="$(tr -c 'A-Za-z0-9\n' '_' <<<"$name")"
  if [[ "$got" == "$want" ]]; then
    pass "$name -> $want"
  else
    fail "$name: want '$want', got '$got' (log: $(tr '\n' '|' <"$TMP/$safe.log"))"
  fi
}

PATCH=version-update:semver-patch
expect "patch bump, 2 plain files" eligible=true "$PATCH" '{"changed_files":2}' "$(files_pages 2)"
expect "minor bump, 2 plain files" eligible=true version-update:semver-minor '{"changed_files":2}' "$(files_pages 2)"
expect "major bump" eligible=false version-update:semver-major '{"changed_files":2}' "$(files_pages 2)"
expect "empty update type" eligible=false "" '{"changed_files":2}' "$(files_pages 2)"
expect "touches .github/" eligible=false "$PATCH" '{"changed_files":2}' "$(files_pages 1 '{"filename":".github/workflows/x.yml"}')"
expect "renames a file out of .github/" eligible=false "$PATCH" '{"changed_files":2}' \
  "$(files_pages 1 '{"filename":"docs/x.yml","previous_filename":".github/workflows/x.yml"}')"
expect "350 files across 4 pages, all plain" eligible=true "$PATCH" '{"changed_files":350}' "$(files_pages 350)"
expect ".github/ file on page 4 of 4" eligible=false "$PATCH" '{"changed_files":350}' \
  "$(files_pages 349 '{"filename":".github/actions/a/action.yml"}')"
expect "file list shorter than changed_files (API cap)" eligible=false "$PATCH" '{"changed_files":3001}' "$(files_pages 300)"
expect "empty file list" eligible=false "$PATCH" '{"changed_files":0}' '[[]]'
expect "empty file list, count claims files" eligible=false "$PATCH" '{"changed_files":5}' '[[]]'
expect "PR lookup fails" eligible=false "$PATCH" '{"changed_files":2}' "$(files_pages 2)" pr
expect "file listing fails" eligible=false "$PATCH" '{"changed_files":2}' "$(files_pages 2)" files
expect "changed_files missing" eligible=false "$PATCH" '{}' "$(files_pages 2)"
# Counting: the list is captured with $(...), which strips the final newline.
# The count must still be exact at the smallest size, at a page boundary, and
# with a file name that holds a newline (jq's @tsv escapes it to one line).
expect "exactly 1 file" eligible=true "$PATCH" '{"changed_files":1}' "$(files_pages 1)"
expect "exactly 100 files (one full page)" eligible=true "$PATCH" '{"changed_files":100}' "$(files_pages 100)"
expect "file name with a newline counts once" eligible=true "$PATCH" '{"changed_files":2}' \
  "$(files_pages 1 '{"filename":"docs/a\nb.md"}')"
expect "1 file but count says 2" eligible=false "$PATCH" '{"changed_files":2}' "$(files_pages 1)"

if grep -q 'per_page=100' "$TMP/350_files_across_4_pages__all_plain.gh" 2>/dev/null; then
  pass "file list is read through the paginated pulls/N/files API"
else
  fail "file list must come from the paginated pulls/N/files API"
fi

# (3) No self-approval: the workflow enables auto-merge but never approves the PR.
if grep -Eq 'gh pr review .*--approve|pr\.createReview' "$WORKFLOW"; then
  fail "workflow must never approve the PR itself (required review must stay human)"
else
  pass "workflow never approves the PR (no gh pr review --approve / createReview)"
fi

MERGE=$(yq_get '[s for s in wf["jobs"]["automerge"]["steps"] if s.get("name") == "Enable auto-merge (squash)"][0]')
if grep -Fq 'gh pr merge --auto --squash' <<<"$MERGE"; then
  pass "merge step uses --auto (deferred to required checks/review), not an immediate merge"
else
  fail "merge step must use 'gh pr merge --auto --squash', not an unconditional merge"
fi
if grep -Fq "\"if\": \"steps.decide.outputs.eligible == 'true'\"" <<<"$MERGE"; then
  pass "the merge step is gated on the eligibility decision"
else
  fail "the merge step must be gated on steps.decide.outputs.eligible == 'true'"
fi

# (4) A PR that stops qualifying (a later push, a non-dependabot commit, a
# failed metadata check) gets auto-merge switched off again, if it was on.
step_field() {
  yq_get '([s for s in wf["jobs"]["automerge"]["steps"] if s.get("id") == "disable"] or [{}])[0].get("'"$1"'")'
}
OFF_IF=$(step_field if)
WANT_OFF_IF='"!cancelled() && steps.decide.outputs.eligible != '"'"'true'"'"' && github.event.pull_request.auto_merge != null"'
if [[ "$OFF_IF" == "$WANT_OFF_IF" ]]; then
  pass "auto-merge is turned off when the PR is not eligible (also after a failed step)"
else
  fail "disable step if must be exactly $WANT_OFF_IF, got $OFF_IF"
fi
OFF_RUN=$(step_field run)
OFF_ENV=$(step_field env)
if [[ "$OFF_RUN" == null ]]; then
  fail "no disable step (id: disable) found"
else
  python3 -I -c 'import json,sys; sys.stdout.write(json.loads(sys.argv[1]))' "$OFF_RUN" >"$TMP/disable.sh"
  if grep -Fq '${{' "$TMP/disable.sh"; then
    fail 'disable step must take its inputs through env:, not ${{ }} in run:'
  fi
  if [[ "$(python3 -I -c 'import json,sys; print((json.loads(sys.argv[1]) or {}).get("PR_URL",""))' "$OFF_ENV")" == '${{ github.event.pull_request.html_url }}' ]]; then
    pass "disable step gets the PR url through env:"
  else
    fail "disable step must set PR_URL from github.event.pull_request.html_url in env:"
  fi
  mkdir -p "$TMP/offbin"
  printf '%s\n' '#!/usr/bin/env bash' 'printf "%s\n" "$*" >>"$FAKE_GH_LOG"' >"$TMP/offbin/gh"
  chmod +x "$TMP/offbin/gh"
  : >"$TMP/disable.gh"
  if env -i PATH="$TMP/offbin:$PATH" HOME="$TMP" FAKE_GH_LOG="$TMP/disable.gh" GH_TOKEN=x \
      PR_URL='https://github.com/owner/repo/pull/42' bash -e "$TMP/disable.sh" >"$TMP/disable.log" 2>&1 \
     && [[ "$(cat "$TMP/disable.gh")" == "pr merge --disable-auto https://github.com/owner/repo/pull/42" ]]; then
    pass "disable step runs 'gh pr merge --disable-auto <PR url>'"
  else
    fail "disable step must run 'gh pr merge --disable-auto \$PR_URL' (gh calls: $(tr '\n' '|' <"$TMP/disable.gh"))"
  fi
fi

if [[ "$ERRORS" -ne 0 ]]; then
  exit 1
fi
