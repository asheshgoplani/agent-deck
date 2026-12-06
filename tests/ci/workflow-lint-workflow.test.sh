#!/usr/bin/env bash
# Guards .github/workflows/workflow-lint.yml (actionlint + zizmor).
#
# The step scripts are extracted with Python's YAML parser and run against
# fake curl and zizmor binaries in a scratch git repo, so the test checks
# behaviour: a tampered tarball is refused before anything is extracted, the
# PR step lints exactly the workflow files the PR changed and fails on
# findings, and the push/dispatch report is advisory.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
WORKFLOW="$ROOT/.github/workflows/workflow-lint.yml"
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

# yq <python expression over wf / wf_on / job>: prints the value as JSON,
# or the raw string with -r.
yq() {
  local raw=0
  if [[ "$1" == "-r" ]]; then raw=1; shift; fi
  python3 -I -c '
import json, sys, yaml
wf = yaml.safe_load(open(sys.argv[1]))
wf_on = wf.get("on", wf.get(True))
job = wf["jobs"]["lint"]
v = eval(sys.argv[2])
sys.stdout.write(v if sys.argv[3] == "1" and isinstance(v, str) else json.dumps(v, sort_keys=True))
' "$WORKFLOW" "$1" "$raw"
}

step_run() {
  yq -r "[s for s in job['steps'] if s.get('name', '').startswith('$1')][0]['run']"
}

# ---- (1) Triggers, permissions, checkout ----
WANT_PATHS='[".github/workflows/**", ".github/actions/**"]'
if [[ "$(yq 'wf_on["pull_request"]["paths"]')" == "$WANT_PATHS" ]] &&
  [[ "$(yq 'wf_on["push"]["paths"]')" == "$WANT_PATHS" ]] &&
  [[ "$(yq 'wf_on["push"]["branches"]')" == '["main"]' ]] &&
  [[ "$(yq '"workflow_dispatch" in wf_on')" == "true" ]] &&
  [[ "$(yq 'sorted(wf_on)')" == '["pull_request", "push", "workflow_dispatch"]' ]]; then
  pass "triggers: pull_request and push to main on workflow/action paths, plus workflow_dispatch"
else
  fail "triggers must be pull_request + push(main) on $WANT_PATHS + workflow_dispatch, got $(yq 'wf_on')"
fi

if [[ "$(yq 'wf["permissions"]')" == '{"contents": "read"}' && "$(yq 'job.get("permissions")')" == '{"contents": "read"}' ]]; then
  pass "token is contents: read at workflow and job level"
else
  fail "permissions must be exactly contents: read (workflow $(yq 'wf["permissions"]'), job $(yq 'job.get("permissions")'))"
fi

CHECKOUT=$(yq '[s for s in job["steps"] if "uses" in s]')
if python3 -I -c '
import json, re, sys
steps = json.loads(sys.argv[1])
ok = steps and all(re.fullmatch(r"[\w.-]+/[\w.-]+@[0-9a-f]{40}", s["uses"]) for s in steps)
ok = ok and all(s.get("with", {}).get("persist-credentials") is False for s in steps if s["uses"].startswith("actions/checkout@"))
sys.exit(0 if ok else 1)
' "$CHECKOUT"; then
  pass "every action is pinned to a commit sha and checkout sets persist-credentials: false"
else
  fail "actions must be sha-pinned and checkout must set persist-credentials: false: $CHECKOUT"
fi
if grep -nE '^\s*(- )?uses:' "$WORKFLOW" | grep -vqE '@[0-9a-f]{40} # v[0-9]'; then
  fail "every uses: needs a '# vX' version comment after the sha"
else
  pass "every uses: carries a '# vX' version comment"
fi

ALL_RUN=$(yq -r '"\n".join(s.get("run", "") for s in job["steps"])')
if grep -Eq '(pip|pipx|npm|npx|uv|cargo|go) +(install|tool|exec)' <<<"$ALL_RUN"; then
  fail "tools must come from pinned release tarballs, not pip/npm/cargo/go installs"
else
  pass "no ad-hoc package-manager installs"
fi
if grep -Fq '${{' <<<"$ALL_RUN"; then
  fail "run: scripts must not expand \${{ }} expressions (use env:)"
else
  pass "no \${{ }} expansion inside run: scripts"
fi

# ---- (2) Install step: versions, sha256 refusal ----
ENV_JSON=$(yq 'job["env"]')
if python3 -I -c '
import json, re, sys
e = json.loads(sys.argv[1])
ok = str(e.get("ACTIONLINT_VERSION")) == "1.7.7" and str(e.get("ZIZMOR_VERSION")) == "1.33.1"
ok = ok and all(re.fullmatch(r"[0-9a-f]{64}", str(e.get(k, ""))) for k in ("ACTIONLINT_SHA256", "ZIZMOR_SHA256"))
sys.exit(0 if ok else 1)
' "$ENV_JSON"; then
  pass "actionlint 1.7.7 and zizmor 1.33.1 pinned with hard-coded sha256 sums"
else
  fail "job env must pin ACTIONLINT_VERSION=1.7.7, ZIZMOR_VERSION=1.33.1 and 64-hex sha256 sums: $ENV_JSON"
fi
env_val() { python3 -I -c 'import json,sys; print(json.loads(sys.argv[1])[sys.argv[2]])' "$ENV_JSON" "$1"; }

step_run "Install actionlint and zizmor" >"$TMP/install.sh"

# Fake tarballs: each holds a stub binary that prints its name.
mkdir -p "$TMP/src" "$TMP/fakebin"
for tool in actionlint zizmor; do
  printf '#!/usr/bin/env bash\necho "%s fake"\n' "$tool" >"$TMP/src/$tool"
  chmod +x "$TMP/src/$tool"
  tar -czf "$TMP/$tool.tar.gz" -C "$TMP/src" "$tool"
done
# A tampered tarball is a valid archive holding both names, so only the
# sha256 check can stop it.
mkdir -p "$TMP/evil"
for tool in actionlint zizmor; do
  printf '#!/usr/bin/env bash\necho "%s tampered"\n' "$tool" >"$TMP/evil/$tool"
  chmod +x "$TMP/evil/$tool"
done
tar -czf "$TMP/tampered.tar.gz" -C "$TMP/evil" actionlint zizmor
# Fake curl: `-o <file> <url>`; serves FAKE_<TOOL>_TARBALL for the matching URL.
cat >"$TMP/fakebin/curl" <<'EOF'
#!/usr/bin/env bash
out="" url=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    -o) out="$2"; shift 2 ;;
    --proto) shift 2 ;;
    --retry) shift 2 ;;
    -*) shift ;;
    *) url="$1"; shift ;;
  esac
done
echo "$url" >>"$FAKE_CURL_LOG"
case "$url" in
  *rhysd/actionlint*) cp "$FAKE_ACTIONLINT_TARBALL" "$out" ;;
  *zizmorcore/zizmor*) cp "$FAKE_ZIZMOR_TARBALL" "$out" ;;
  *) echo "fake curl: unexpected url $url" >&2; exit 22 ;;
esac
EOF
chmod +x "$TMP/fakebin/curl"

# run_install <name> <actionlint tarball> <zizmor tarball> <actionlint sha> <zizmor sha>
run_install() {
  local d="$TMP/install-$1"
  mkdir -p "$d/runner"
  : >"$d/github_path"
  env -i PATH="$TMP/fakebin:$PATH" HOME="$d" RUNNER_TEMP="$d/runner" GITHUB_PATH="$d/github_path" \
    FAKE_CURL_LOG="$d/curl.log" FAKE_ACTIONLINT_TARBALL="$2" FAKE_ZIZMOR_TARBALL="$3" \
    ACTIONLINT_VERSION="$(env_val ACTIONLINT_VERSION)" ZIZMOR_VERSION="$(env_val ZIZMOR_VERSION)" \
    ACTIONLINT_SHA256="$4" ZIZMOR_SHA256="$5" \
    bash -e "$TMP/install.sh" >"$d/log" 2>&1
}

AL_SUM=$(sha256sum "$TMP/actionlint.tar.gz" | cut -d' ' -f1)
ZZ_SUM=$(sha256sum "$TMP/zizmor.tar.gz" | cut -d' ' -f1)
if run_install good "$TMP/actionlint.tar.gz" "$TMP/zizmor.tar.gz" "$AL_SUM" "$ZZ_SUM" &&
  [[ -x "$TMP/install-good/runner/workflow-lint-bin/actionlint" && -x "$TMP/install-good/runner/workflow-lint-bin/zizmor" ]] &&
  grep -qx "$TMP/install-good/runner/workflow-lint-bin" "$TMP/install-good/github_path"; then
  pass "install step installs both tools onto PATH when the sha256 sums match"
else
  fail "install step with matching sums must install both tools ($(tr '\n' '|' <"$TMP/install-good/log"))"
fi
if grep -qx "https://github.com/rhysd/actionlint/releases/download/v1.7.7/actionlint_1.7.7_linux_amd64.tar.gz" "$TMP/install-good/curl.log" &&
  grep -qx "https://github.com/zizmorcore/zizmor/releases/download/v1.33.1/zizmor-x86_64-unknown-linux-gnu.tar.gz" "$TMP/install-good/curl.log"; then
  pass "install step downloads the pinned GitHub release tarballs"
else
  fail "install step must download the v1.7.7 / v1.33.1 release tarballs: $(tr '\n' ' ' <"$TMP/install-good/curl.log")"
fi
for which in actionlint zizmor; do
  if [[ "$which" == actionlint ]]; then
    args=("$TMP/tampered.tar.gz" "$TMP/zizmor.tar.gz")
  else
    args=("$TMP/actionlint.tar.gz" "$TMP/tampered.tar.gz")
  fi
  if run_install "bad-$which" "${args[@]}" "$AL_SUM" "$ZZ_SUM"; then
    fail "install step accepted a tampered $which tarball"
  elif [[ -e "$TMP/install-bad-$which/runner/workflow-lint-bin/actionlint" || -e "$TMP/install-bad-$which/runner/workflow-lint-bin/zizmor" || -s "$TMP/install-bad-$which/github_path" ]]; then
    fail "install step extracted or put on PATH something before the sha256 check passed ($which)"
  else
    pass "a tampered $which tarball fails the job before anything is extracted"
  fi
done

# ---- (3) zizmor on a PR: changed workflow files only, fail on findings ----
step_run "zizmor (workflow files changed" >"$TMP/zizmor-pr.sh"
cat >"$TMP/fakebin/zizmor" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$@" >"$FAKE_ZIZMOR_LOG"
exit "${FAKE_ZIZMOR_EXIT:-0}"
EOF
chmod +x "$TMP/fakebin/zizmor"

REPO="$TMP/repo"
git init -q "$REPO"
gitc() { git -C "$REPO" -c user.name=t -c user.email=t@example.invalid -c commit.gpgsign=false "$@"; }
mkdir -p "$REPO/.github/workflows" "$REPO/.github/actions/a" "$REPO/docs"
for f in .github/workflows/a.yml .github/workflows/b.yml .github/workflows/c.yaml .github/workflows/README.md .github/actions/a/action.yml docs/x.md; do
  echo base >"$REPO/$f"
done
gitc add -A && gitc commit -qm base
gitc checkout -qb pr
echo change >>"$REPO/.github/workflows/a.yml"
echo change >>"$REPO/.github/workflows/c.yaml"
echo change >>"$REPO/.github/workflows/README.md"
echo change >>"$REPO/.github/actions/a/action.yml"
echo change >>"$REPO/docs/x.md"
gitc rm -q .github/workflows/b.yml
gitc commit -qam pr
# The PR checkout is a merge commit whose first parent is the base.
gitc checkout -q master 2>/dev/null || gitc checkout -q main
echo later >>"$REPO/docs/later.md" && gitc add -A && gitc commit -qm later-on-base
gitc merge -q --no-ff -m merge pr

run_pr() {
  (cd "$REPO" && env -i PATH="$TMP/fakebin:$PATH" HOME="$TMP" FAKE_ZIZMOR_LOG="$TMP/zizmor.args" \
    FAKE_ZIZMOR_EXIT="$1" bash -e "$TMP/zizmor-pr.sh") >"$TMP/zizmor-pr.log" 2>&1
}

: >"$TMP/zizmor.args"
if run_pr 0; then
  got=$(grep -E '^\.github/' "$TMP/zizmor.args" | sort | tr '\n' ' ')
  want=".github/actions/a/action.yml .github/workflows/a.yml .github/workflows/c.yaml "
  if [[ "$got" == "$want" ]]; then
    pass "PR step runs zizmor on exactly the changed workflow/action files (not deleted, README or base-only files)"
  else
    fail "PR step linted '$got', want '$want'"
  fi
  if grep -qx -- '--min-severity' "$TMP/zizmor.args" && grep -qx low "$TMP/zizmor.args" && grep -qx -- '--offline' "$TMP/zizmor.args"; then
    pass "PR step uses --offline --min-severity low"
  else
    fail "PR step must pass --offline --min-severity low: $(tr '\n' ' ' <"$TMP/zizmor.args")"
  fi
else
  fail "PR step failed with a clean zizmor ($(tr '\n' '|' <"$TMP/zizmor-pr.log"))"
fi
if run_pr 14; then
  fail "PR step must fail when zizmor reports findings"
else
  pass "PR step fails when zizmor reports findings"
fi

# A PR that changes no workflow file never calls zizmor and passes.
gitc checkout -qb docs-only HEAD
echo more >>"$REPO/docs/x.md" && gitc commit -qam docs
: >"$TMP/zizmor.args"
if run_pr 14 && [[ ! -s "$TMP/zizmor.args" ]]; then
  pass "PR with no workflow changes passes without running zizmor"
else
  fail "PR with no workflow changes must pass without calling zizmor"
fi

# ---- (4) push/dispatch: advisory report over all workflows ----
ADVISORY=$(yq '[s for s in job["steps"] if s.get("name", "").startswith("zizmor (all workflows")][0]')
if python3 -I -c '
import json, sys
s = json.loads(sys.argv[1])
sys.exit(0 if s.get("continue-on-error") is True and s.get("if") == "github.event_name != '"'"'pull_request'"'"'" else 1)
' "$ADVISORY"; then
  pass "full-repo zizmor report runs on push/dispatch only and is continue-on-error"
else
  fail "full-repo zizmor step must be continue-on-error and skip pull_request: $ADVISORY"
fi
if [[ "$(yq 'next(s for s in job["steps"] if s.get("name", "").startswith("zizmor (workflow files changed")).get("if")')" == '"github.event_name == '"'"'pull_request'"'"'"' ]]; then
  pass "changed-files zizmor gate runs on pull_request"
else
  fail "changed-files zizmor step must run on pull_request"
fi
step_run "zizmor (all workflows" >"$TMP/zizmor-all.sh"
: >"$TMP/summary.md"
printf '#!/usr/bin/env bash\necho "error[unpinned-uses]: unpinned action reference"\necho "79 findings"\nexit 14\n' >"$TMP/fakebin/zizmor"
if (cd "$REPO" && env -i PATH="$TMP/fakebin:$PATH" HOME="$TMP" RUNNER_TEMP="$TMP" GITHUB_STEP_SUMMARY="$TMP/summary.md" \
  bash -e "$TMP/zizmor-all.sh") >"$TMP/zizmor-all.log" 2>&1; then
  fail "advisory step must still exit non-zero on findings (continue-on-error keeps the job green)"
elif grep -q 'unpinned-uses' "$TMP/summary.md" && grep -q '79 findings' "$TMP/summary.md"; then
  pass "advisory step writes the findings to the job summary"
else
  fail "advisory step must write findings to GITHUB_STEP_SUMMARY: $(cat "$TMP/summary.md")"
fi

if [[ "$ERRORS" -ne 0 ]]; then
  exit 1
fi
