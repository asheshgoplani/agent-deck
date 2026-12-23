#!/usr/bin/env bash
# Exercise the exact PR filter and failure behavior without contacting GitHub.
set -euo pipefail
cd "$(dirname "$0")/../.."
export GITHUB_REPOSITORY=example/project PR_NUMBER=42
gh() {
  [[ "$*" == "api --paginate --slurp repos/example/project/code-scanning/alerts?pr=42&tool_name=CodeQL&state=open&per_page=100" ]] || return 2
  printf '%s\n' "$pages"
  return "$status"
}
export -f gh
export pages status=0
gate() { bash .github/scripts/codeql-pr-gate.sh; }
grep -q 'bash .github/scripts/codeql-pr-gate.sh' .github/workflows/codeql.yml || {
  echo 'missing CodeQL PR gate' >&2
  exit 1
}
grep -Eq '^[[:space:]]+run: bash tests/ci/codeql-pr-gate[.]test[.]sh$' .github/workflows/codeql.yml || {
  echo 'CodeQL workflow does not run the gate tests' >&2
  exit 1
}
pages='[[]]'
gate
pages='[[{"rule":{"security_severity_level":"medium"}},{"rule":{"security_severity_level":null}}]]'
gate
for severity in high critical; do
  pages="[[],[{\"rule\":{\"security_severity_level\":\"$severity\"}}]]"
  if gate; then echo "accepted $severity on page two" >&2; exit 1; fi
done
pages='[{}]'
if gate; then echo 'ignored malformed response' >&2; exit 1; fi
pages='[[]]'
status=1
if gate; then echo 'ignored API failure' >&2; exit 1; fi
echo 'CodeQL gate tests passed'
