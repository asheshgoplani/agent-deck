#!/usr/bin/env bash
# pr-notify.yml and issue-notify.yml were disabled on GitHub and then deleted:
# pr-notify ran on pull_request_target with the NTFY_TOPIC secret, a trigger a
# fork can fire. This test keeps them gone and enforces the rule behind the
# deletion over every workflow: a job reachable from pull_request_target never
# sees a repository secret (only the job token, GITHUB_TOKEN / github.token).
#
# Each workflow is parsed with Python's YAML parser and every string value is
# scanned for `secrets.<NAME>` expressions, so a secret passed through env:,
# with:, run: or a reusable-workflow `secrets: inherit` is caught.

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

for gone in pr-notify.yml issue-notify.yml; do
  if [[ -e "$WF_DIR/$gone" ]]; then
    fail "$gone was deleted on purpose (pull_request_target plus a secret); do not bring it back"
  else
    pass "$gone stays deleted"
  fi
done

# Prints one line per violation: <file>: <where>: <secret expression>.
# Exits 3 when no pull_request_target workflow was found at all, so an empty
# scan cannot pass silently.
scan_prt_secrets() {
  python3 -I - "$@" <<'PY'
import re, sys, yaml

SECRET = re.compile(r"secrets\.([A-Za-z_][A-Za-z0-9_]*)|secrets\[")
ALLOWED = {"GITHUB_TOKEN"}

def walk(node, where):
    if isinstance(node, dict):
        for k, v in node.items():
            yield from walk(v, f"{where}.{k}")
    elif isinstance(node, list):
        for i, v in enumerate(node):
            yield from walk(v, f"{where}[{i}]")
    elif isinstance(node, str):
        for m in SECRET.finditer(node):
            if m.group(1) not in ALLOWED:
                yield where, m.group(0)

seen = 0
for path in sys.argv[1:]:
    with open(path) as fh:
        wf = yaml.safe_load(fh) or {}
    on = wf.get("on", wf.get(True))
    triggers = on if isinstance(on, (list, dict)) else [on]
    if "pull_request_target" not in triggers:
        continue
    seen += 1
    name = path.rsplit("/", 1)[-1]
    for where, expr in walk(wf, "workflow"):
        print(f"{name}: {where}: {expr}")
    for job_id, job in (wf.get("jobs") or {}).items():
        if isinstance(job, dict) and job.get("secrets") == "inherit":
            print(f"{name}: jobs.{job_id}.secrets: inherit")
sys.exit(0 if seen else 3)
PY
}

shopt -s nullglob
WORKFLOWS=("$WF_DIR"/*.yml "$WF_DIR"/*.yaml)
set +e
VIOLATIONS="$(scan_prt_secrets "${WORKFLOWS[@]}")"
rc=$?
set -e
if [[ "$rc" -eq 3 ]]; then
  fail "no pull_request_target workflow found; the scan is not looking at the right directory"
elif [[ "$rc" -ne 0 ]]; then
  fail "secret scan crashed (exit $rc)"
elif [[ -n "$VIOLATIONS" ]]; then
  fail "pull_request_target workflow(s) reach a repository secret:"$'\n'"$VIOLATIONS"
else
  pass "no pull_request_target workflow references a repository secret"
fi

# The scanner itself must catch a secret in a pull_request_target workflow.
TMP="$(mktemp -d)"
trap 'trash "$TMP" 2>/dev/null || gio trash "$TMP" 2>/dev/null || command rm -rf "$TMP"' EXIT
cat >"$TMP/bad.yml" <<'EOF'
on:
  pull_request_target:
jobs:
  notify:
    runs-on: ubuntu-latest
    steps:
      - env:
          NTFY_TOPIC: ${{ secrets.NTFY_TOPIC }}
        run: echo hi
EOF
cat >"$TMP/ok.yml" <<'EOF'
on: [pull_request_target]
jobs:
  j:
    runs-on: ubuntu-latest
    steps:
      - env:
          GH_TOKEN: ${{ secrets.GITHUB_TOKEN }}
        run: echo hi
EOF
if scan_prt_secrets "$TMP/bad.yml" | grep -Fq 'secrets.NTFY_TOPIC' && [[ -z "$(scan_prt_secrets "$TMP/ok.yml")" ]]; then
  pass "the scan flags a secret in a pull_request_target job and allows GITHUB_TOKEN"
else
  fail "the scan does not flag secrets.NTFY_TOPIC in a pull_request_target fixture"
fi

if [[ "$ERRORS" -ne 0 ]]; then
  exit 1
fi
