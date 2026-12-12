#!/usr/bin/env bash
# go-test-concurrency.test.sh: guards the concurrency block of
# .github/workflows/go-test.yml. A push to main must never be cancelled by a
# newer push: that cancelled every job of the older run (including "Required
# macOS native SSH acceptance") and showed up as a red main although nothing
# failed. Only pull_request runs may cancel a stale run of the same PR.
#
# The block is read from the workflow and both GitHub expressions are
# evaluated for a push, a pull_request and a workflow_call event. Two pushes
# to main must land in different groups, two runs of one PR in the same group,
# and cancel-in-progress must be false for push/workflow_call.
#
# Usage: bash tests/ci/go-test-concurrency.test.sh [workflow.yml]
# Exit 0 on pass, 1 on any failure. Needs bash, python3 with PyYAML.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
WF="${1:-$ROOT/.github/workflows/go-test.yml}"

python3 -I - "$WF" <<'PY'
import re, sys, yaml

wf = yaml.safe_load(open(sys.argv[1]))
conc = wf.get("concurrency")
errors = []

def ev(expr, ctx):
    """Evaluate the small expression subset used here: ${{ a == 'x' && b || c }}."""
    if isinstance(expr, bool):
        return expr
    m = re.fullmatch(r"\s*\$\{\{(.*)\}\}\s*", str(expr), re.S)
    if not m:
        return str(expr)
    e = m.group(1).strip()
    e = re.sub(r"github\.(\w+)", lambda g: repr(ctx[g.group(1)]), e)
    e = e.replace("&&", " and ").replace("||", " or ").replace("==", " == ")
    return eval(e, {"__builtins__": {}}, {})

def group(ctx):
    g = conc["group"]
    out = re.sub(r"\$\{\{.*?\}\}", lambda m: str(ev(m.group(0), ctx)), g)
    return out

def ctx(event, ref, run_id):
    return {"event_name": event, "ref": ref, "run_id": run_id, "workflow": "Go tests"}

if not isinstance(conc, dict):
    errors.append("workflow has no concurrency block")
else:
    push1 = ctx("push", "refs/heads/main", "1")
    push2 = ctx("push", "refs/heads/main", "2")
    pr1 = ctx("pull_request", "refs/pull/7/merge", "3")
    pr2 = ctx("pull_request", "refs/pull/7/merge", "4")
    call = ctx("workflow_call", "refs/tags/v1", "5")
    cip = conc.get("cancel-in-progress")
    if group(push1) == group(push2):
        errors.append("two pushes to main share a group, so the newer one supersedes the older")
    if group(pr1) != group(pr2):
        errors.append("two runs of one PR no longer share a group, so stale PR runs are not cancelled")
    if ev(cip, pr1) is not True:
        errors.append("cancel-in-progress is not true for a pull_request")
    for name, c in (("push", push1), ("workflow_call", call)):
        if ev(cip, c) is not False:
            errors.append("cancel-in-progress is not false for " + name)

for e in errors:
    print("FAIL:", e, file=sys.stderr)
if errors:
    sys.exit(1)
print("PASS: main pushes are never cancelled; PR runs still cancel stale runs")
PY
