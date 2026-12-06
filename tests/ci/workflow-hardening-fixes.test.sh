#!/usr/bin/env bash
# Guards two small workflow hardening fixes:
#   - lighthouse-ci.yml: the PR author login reaches the override step's shell
#     only through env:, never as a ${{ }} expansion inside run: (template
#     injection). The real step script is run with a hostile-looking value.
#   - ci-stalled-notify.yml: pull-requests: write is granted only to the
#     `stalled` job that labels PRs; the pull_request `selftest` job gets a
#     read-only token. Effective permissions are computed per job the way
#     GitHub does (a job block replaces the workflow block).
# Both files: every checkout sets persist-credentials: false.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
WF_DIR="$ROOT/.github/workflows"
ERRORS=0

fail() {
  echo "FAIL: $1" >&2
  ERRORS=$((ERRORS + 1))
}

pass() {
  echo "PASS: $1"
}

TMP="$(mktemp -d)"
trap 'trash "$TMP" 2>/dev/null || gio trash "$TMP" 2>/dev/null || command rm -rf "$TMP"' EXIT

# yq <file> <python expression over wf>: prints the value (raw string or JSON).
yq() {
  python3 -I -c '
import json, sys, yaml
wf = yaml.safe_load(open(sys.argv[1]))
v = eval(sys.argv[2])
sys.stdout.write(v if isinstance(v, str) else json.dumps(v, sort_keys=True))
' "$WF_DIR/$1" "$2"
}

# ---- lighthouse-ci.yml: override step with a hostile author login ----
LH=lighthouse-ci.yml
STEP='next(s for s in wf["jobs"]["lighthouse"]["steps"] if s.get("name") == "Apply ack-label override to delta gate")'
yq "$LH" "$STEP[\"run\"]" >"$TMP/override.sh"
# Every env value the step declares, with ${{ }} replaced by test values.
AUTHOR='evil$(touch '"$TMP"'/pwned)`touch '"$TMP"'/pwned2`'
ENV_ARGS=()
while IFS=$'\t' read -r key expr; do
  case "$expr" in
    *pull_request.labels*) ENV_ARGS+=("$key=bug,lighthouse-regression-acknowledged") ;;
    *pull_request.user.login*) ENV_ARGS+=("$key=$AUTHOR") ;;
    *) ENV_ARGS+=("$key=$expr") ;;
  esac
done < <(yq "$LH" "\"\".join(k + \"\\t\" + str(v) + \"\\n\" for k, v in $STEP.get(\"env\", {}).items())")

if (cd "$TMP" && env -i PATH="$PATH" ACK_LABEL=lighthouse-regression-acknowledged "${ENV_ARGS[@]}" \
  bash -e "$TMP/override.sh") >"$TMP/override.log" 2>&1; then
  if [[ -e "$TMP/pwned" || -e "$TMP/pwned2" ]]; then
    fail "$LH: the author login was executed as shell code"
  elif grep -Fq "label by $AUTHOR or a maintainer" "$TMP/override.log"; then
    pass "$LH: override step prints the author login verbatim and never executes it"
  else
    fail "$LH: override notice must name the PR author ($(tr '\n' '|' <"$TMP/override.log"))"
  fi
else
  fail "$LH: override step failed with the ack label present ($(tr '\n' '|' <"$TMP/override.log"))"
fi
if yq "$LH" '"\n".join(s.get("run", "") for j in wf["jobs"].values() for s in j.get("steps", []))' | grep -Fq '${{ github.event'; then
  fail "$LH: a run: script still expands github.event data with \${{ }}"
else
  pass "$LH: no run: script expands github.event data with \${{ }}"
fi

# ---- ci-stalled-notify.yml: write only where needed ----
CS=ci-stalled-notify.yml
EFFECTIVE='{j: (job.get("permissions", wf.get("permissions"))) for j, job in wf["jobs"].items()}'
PERMS=$(yq "$CS" "$EFFECTIVE")
if python3 -I -c '
import json, sys
p = json.loads(sys.argv[1])
def writes(x):
    if x in ("write-all",) or x is None: return True
    if isinstance(x, str): return x != "read-all"
    return any(v == "write" for v in x.values())
ok = not writes(p["selftest"]) and p["stalled"].get("pull-requests") == "write"
ok = ok and p["stalled"].get("actions") == "read" and p["stalled"].get("contents") == "read"
sys.exit(0 if ok else 1)
' "$PERMS"; then
  pass "$CS: selftest has a read-only token; only stalled gets pull-requests: write (+ actions/contents read)"
else
  fail "$CS: effective permissions wrong: $PERMS"
fi
if [[ "$(yq "$CS" 'wf.get("permissions")')" == '{"contents": "read"}' ]]; then
  pass "$CS: workflow-level permissions are contents: read"
else
  fail "$CS: workflow-level permissions must be contents: read, got $(yq "$CS" 'wf.get("permissions")')"
fi

# ---- both: persist-credentials: false on every checkout ----
for wf in "$LH" "$CS"; do
  BAD=$(yq "$wf" '[j + ":" + str(i) for j, job in wf["jobs"].items() for i, s in enumerate(job.get("steps", [])) if str(s.get("uses", "")).startswith("actions/checkout@") and (s.get("with") or {}).get("persist-credentials") is not False]')
  if [[ "$BAD" == "[]" ]]; then
    pass "$wf: every checkout sets persist-credentials: false"
  else
    fail "$wf: checkout(s) without persist-credentials: false: $BAD"
  fi
done

if [[ "$ERRORS" -ne 0 ]]; then
  exit 1
fi
