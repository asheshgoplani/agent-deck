#!/usr/bin/env bash
# GitHub scopes pr= to the PR's alerts. A branch-wide query would also
# include existing findings on main. Fail closed on API and parsing errors.
set -euo pipefail
url="repos/${GITHUB_REPOSITORY:?}/code-scanning/alerts?pr=${PR_NUMBER:?}&tool_name=CodeQL&state=open&per_page=100"
count=$(gh api --paginate --slurp "$url" | jq -e '
  if type != "array" or length == 0 or any(.[]; type != "array")
  then error("expected pages of code scanning alerts") end |
  [.[][] | .rule.security_severity_level | select(. == "critical" or . == "high")] | length')
if (( count > 0 )); then
  echo "Found $count high or critical CodeQL alert(s) on this pull request. See code scanning for details." >&2
  exit 1
fi
echo "No open high or critical CodeQL alerts on this pull request."
