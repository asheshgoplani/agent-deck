#!/usr/bin/env bash
# self-check.sh — agent-deck contributor pre-open gate.
#
# Runs, on your own branch and PR-body draft, the same checks the repo-side
# intake gate (.github/workflows/pr-intake.yml + .github/INTAKE.md) and the
# maintainer's review machine will run. Fix every FAIL before opening the PR;
# resolve or explain every WARN in the PR body.
#
# Usage:   scripts/self-check.sh [pr-body.md]
#          scripts/self-check.sh --pr-body [pr-body.md]
#          scripts/self-check.sh --in-docker [pr-body.md]
#          scripts/self-check.sh --pr-body --marker-only pr-body.md
#          (run from anywhere inside the agent-deck repo)
#          --in-docker runs the Docker command below (the one the host run
#          prints) instead of printing it: the whole check, go test included,
#          inside a throwaway container. pr-ready.sh uses it for its tests step.
#          --marker-only (with --pr-body) refreshes the marker and stops.
#          --pr-body writes or refreshes the gate marker line (last line) in the
#          PR body draft from `node .github/scripts/pr-check.mjs marker`, creating
#          the draft from .github/PULL_REQUEST_TEMPLATE.md when it is missing, then
#          runs the full check. The PR-body lint runs pr-check.mjs check-body (the
#          same rules the server pr-check applies) when node is installed.
# Env:     BASE_REF=origin/main   comparison base
#          REPRO_REPORT=<json>   validate a repro evidence manifest (references/repro-contract.md) for a bug fix
#          FULL_TESTS=1           run the whole suite, not just touched packages
#          LINKED_ISSUE=<n|url>   set when a >3000-line diff has an agreed issue/Discussion
#          SKIP_REVERT_CHECK=1    skip the revert-check (e.g. pure test-infra PRs)
#          AGENTDECK_TEST_CONTAINER=1  declare that this runs inside a container
#          SELF_CHECK_IMAGE=<img> image for the printed Docker command (default golang:<go.mod version>)
#          SELF_CHECK_CONTAINER_MARKERS="<paths>"  marker files that prove a container;
#                                 default "/.dockerenv /run/.containerenv". Test hook only:
#                                 tests point it at a temp path to fake or hide a container.
#
# Container guard: go test (sandboxed tests and the revert-check) runs only inside
# a container. agent-deck tests start real tmux servers and processes, so on a host
# they can touch your live sessions. Outside a container both checks report WARN,
# never PASS, and the script prints the exact Docker command that reruns it inside
# one. gofmt, vet and build still run on the host.
#
# Needs: git, grep, awk, perl. Go checks are skipped automatically on non-Go diffs.
# Exit 0 = no FAIL. Tests skipped by the container guard are WARN, not FAIL.

set -u

PR_BODY_MODE=0
MARKER_ONLY=0
IN_DOCKER=0
if [ "${1:-}" = "--pr-body" ]; then
  PR_BODY_MODE=1
  shift
  if [ "${1:-}" = "--marker-only" ]; then MARKER_ONLY=1; shift; fi
elif [ "${1:-}" = "--in-docker" ]; then
  IN_DOCKER=1
  shift
fi
BODY_FILE="${1:-pr-body.md}"
BASE_REF="${BASE_REF:-origin/main}"

pass=0; fail=0; warn=0; skip=0
PASS() { printf 'PASS  %-24s %s\n' "$1" "${2:-}"; pass=$((pass+1)); }
FAIL() { printf 'FAIL  %-24s %s\n' "$1" "${2:-}"; fail=$((fail+1)); }
WARN() { printf 'WARN  %-24s %s\n' "$1" "${2:-}"; warn=$((warn+1)); }
SKIP() { printf 'skip  %-24s %s\n' "$1" "${2:-}"; skip=$((skip+1)); }

ROOT=$(git rev-parse --show-toplevel 2>/dev/null) || { echo "not inside a git repo"; exit 2; }
cd "$ROOT" || exit 2
PR_CHECK_JS="$ROOT/.github/scripts/pr-check.mjs"
HAVE_NODE=0
command -v node >/dev/null 2>&1 && [ -f "$PR_CHECK_JS" ] && HAVE_NODE=1

# --pr-body: write or refresh the gate marker as the last line of the draft.
# The marker carries facts with a source (model from the session transcript or
# ANTHROPIC_MODEL, tool, agent-deck version); every value is allowlisted by
# pr-check.mjs. The AI box itself stays the human's claim.
if [ "$PR_BODY_MODE" = 1 ]; then
  if [ "$HAVE_NODE" != 1 ]; then
    echo "--pr-body needs node (to run .github/scripts/pr-check.mjs); install node or add the marker by hand"; exit 2
  fi
  if [ ! -f "$BODY_FILE" ]; then
    grep -v '^<!-- gate:' "$ROOT/.github/PULL_REQUEST_TEMPLATE.md" >"$BODY_FILE" || { echo "cannot create $BODY_FILE"; exit 2; }
    echo "created $BODY_FILE from .github/PULL_REQUEST_TEMPLATE.md: fill every section"
  fi
  NEW_MARKER=$(node "$PR_CHECK_JS" marker "$BODY_FILE") || { echo "pr-check.mjs marker failed"; exit 2; }
  # $(...) drops trailing blank lines; the old marker line(s) go, the new one is last.
  KEPT=$(grep -v '^[[:space:]]*<!--[[:space:]]*gate:' "$BODY_FILE")
  printf '%s\n\n%s\n' "$KEPT" "$NEW_MARKER" >"$BODY_FILE"
  echo "marker written to $BODY_FILE: $NEW_MARKER"
  [ "$MARKER_ONLY" = 1 ] && exit 0
fi

MB=$(git merge-base HEAD "$BASE_REF" 2>/dev/null) || { echo "no merge-base with $BASE_REF — run: git fetch origin main"; exit 2; }

CHANGED_ALL=$(git diff --name-only "$MB" HEAD)
if [ -z "$CHANGED_ALL" ]; then echo "no changes vs $BASE_REF — nothing to check"; exit 2; fi
GO_CHANGED=$(git diff --name-only --diff-filter=d "$MB" HEAD -- '*.go')
GO_TESTS_CHANGED=$(git diff --name-only --diff-filter=d "$MB" HEAD -- '*_test.go')
GO_PROD_CHANGED=$(printf '%s\n' "$GO_CHANGED" | grep -v '_test\.go$' || true)

ADDED_LINES=$(git diff "$MB" HEAD | grep '^+' | grep -v '^+++' | sed 's/^+//')
# Pattern scans read added CODE lines only: documentation (*.md) legitimately
# quotes the very patterns this sweep hunts, and this script necessarily
# contains its own regexes — both are excluded. The invisible-chars check
# still covers every file, and .github/ changes are human-gated regardless.
SELF_REL="skills/agent-deck/scripts/contributing/self-check.sh"
ADDED_CODE=$(git diff "$MB" HEAD -- . ':!*.md' ":!$SELF_REL" | grep '^+' | grep -v '^+++' | sed 's/^+//')

HAVE_GO=1
command -v go >/dev/null 2>&1 || HAVE_GO=0

in_container() {
  [ "${AGENTDECK_TEST_CONTAINER:-0}" = 1 ] && return 0
  for m in ${SELF_CHECK_CONTAINER_MARKERS-/.dockerenv /run/.containerenv}; do
    [ -e "$m" ] && return 0
  done
  return 1
}
IN_CONTAINER=0
in_container && IN_CONTAINER=1
TESTS_GATED=0
NO_CONTAINER_MSG="not run: no container detected; go test only runs in a container, use the Docker command printed below"

# The command that reruns this script inside a throwaway container: read-only
# source mount copied to /tmp, throwaway HOME and XDG dirs. It is built as an
# argument array (DOCKER_ARGV), so --in-docker runs it with no eval and no
# value (SELF_CHECK_IMAGE, BASE_REF, paths) is ever read as shell code.
docker_argv() {
  local img gover v gitdir commondir
  gover=$(awk '$1 == "go" { split($2, p, "."); print p[1] "." p[2]; exit }' "$ROOT/go.mod" 2>/dev/null)
  img="${SELF_CHECK_IMAGE:-golang:${gover:-latest}}"
  local mounts="type=bind,src=$ROOT,dst=/src,readonly" body_arg=""
  DOCKER_ARGV=(docker run --rm --mount "$mounts")
  # A linked worktree's .git file points into the main clone's git dir: mount it at the same path.
  gitdir=$(cd "$(git rev-parse --git-dir)" && pwd); commondir=$(cd "$(git rev-parse --git-common-dir)" && pwd)
  if [ "$gitdir" != "$commondir" ]; then
    DOCKER_ARGV+=(--mount "type=bind,src=$commondir,dst=$commondir,readonly")
  fi
  if [ -f "$BODY_FILE" ]; then
    DOCKER_ARGV+=(--mount "type=bind,src=$(cd "$(dirname "$BODY_FILE")" && pwd)/$(basename "$BODY_FILE"),dst=/tmp/pr-body.md,readonly")
    body_arg=" /tmp/pr-body.md"
  fi
  DOCKER_ARGV+=(-e AGENTDECK_TEST_CONTAINER=1 -e HOME=/tmp/home -e XDG_CONFIG_HOME=/tmp/xdg/config
    -e XDG_DATA_HOME=/tmp/xdg/data -e XDG_CACHE_HOME=/tmp/xdg/cache -e XDG_STATE_HOME=/tmp/xdg/state
    -e GIT_CONFIG_COUNT=1 -e GIT_CONFIG_KEY_0=safe.directory -e "GIT_CONFIG_VALUE_0=*"
    -e "BASE_REF=$BASE_REF")
  for v in FULL_TESTS LINKED_ISSUE SKIP_REVERT_CHECK; do
    [ -n "${!v:-}" ] && DOCKER_ARGV+=(-e "$v=${!v}")
  done
  # The inner script is a fixed string: no value above is spliced into it.
  DOCKER_IMG_AT=${#DOCKER_ARGV[@]}
  DOCKER_ARGV+=("$img" bash -c "mkdir -p \"\$HOME\" && cp -R /src /tmp/src && cd /tmp/src && (command -v tmux >/dev/null || (apt-get update -qq && apt-get install -y -qq tmux >/dev/null)) && $SELF_REL$body_arg")
}

# shq: one word, quoted for a POSIX shell only when it needs it.
shq() {
  case "$1" in
    *[!A-Za-z0-9_./:=,@+%-]*|'') printf "'%s'" "$(printf '%s' "$1" | sed "s/'/'\\\\''/g")" ;;
    *) printf '%s' "$1" ;;
  esac
}

# Print DOCKER_ARGV as a copy-paste command, one option per line.
docker_command() {
  local i a out="  docker"
  docker_argv
  for ((i = 1; i < ${#DOCKER_ARGV[@]}; i++)); do
    a=${DOCKER_ARGV[$i]}
    if [ "$a" = --mount ] || [ "$a" = -e ] || [ "$i" = "$DOCKER_IMG_AT" ]; then
      out="$out \\"$'\n'"    $(shq "$a")"
    else
      out="$out $(shq "$a")"
    fi
  done
  printf '%s\n' "$out"
}

# --in-docker: run that command here instead of printing it. Its exit status
# is the in-container self-check's.
if [ "$IN_DOCKER" = 1 ]; then
  command -v docker >/dev/null 2>&1 || { echo "--in-docker: docker is not installed"; exit 3; }
  echo "== running the self-check inside a throwaway container =="
  docker_argv
  "${DOCKER_ARGV[@]}"
  exit $?
fi

# Sandbox: throwaway HOME + cleared XDG, but keep Go caches so runs stay fast.
SANDBOX_HOME=$(mktemp -d)
GOMODCACHE_SAVED=""; GOCACHE_SAVED=""
if [ "$HAVE_GO" = 1 ]; then
  GOMODCACHE_SAVED=$(go env GOMODCACHE); GOCACHE_SAVED=$(go env GOCACHE)
fi
sandboxed() {
  HOME="$SANDBOX_HOME" XDG_CONFIG_HOME= XDG_DATA_HOME= XDG_CACHE_HOME= CLAUDE_CONFIG_DIR= \
    GOMODCACHE="$GOMODCACHE_SAVED" GOCACHE="$GOCACHE_SAVED" "$@"
}
cleanup() { rm -rf "$SANDBOX_HOME" 2>/dev/null; }
trap cleanup EXIT

echo "== agent-deck contributor self-check =="
echo "   base: $BASE_REF ($(git rev-parse --short "$MB"))   body: $BODY_FILE"
echo

# ---------------------------------------------------------------- code checks
if [ -n "$GO_CHANGED" ] && [ "$HAVE_GO" = 1 ]; then
  # 1. gofmt — lint CI fails on formatting.
  UNFMT=$(gofmt -l $GO_CHANGED 2>/dev/null)
  if [ -z "$UNFMT" ]; then PASS gofmt
  else FAIL gofmt "run: gofmt -w $(echo $UNFMT | tr '\n' ' ')"; fi

  # 2. go vet
  if OUT=$(sandboxed go vet ./... 2>&1); then PASS go-vet
  else FAIL go-vet "$(echo "$OUT" | head -3 | tr '\n' ' | ')"; fi

  # 3. go build
  if OUT=$(sandboxed go build ./... 2>&1); then PASS go-build
  else FAIL go-build "$(echo "$OUT" | head -3 | tr '\n' ' | ')"; fi

  # 4. sandboxed tests (CI invocation; touched packages by default, FULL_TESTS=1 for all)
  if [ "${FULL_TESTS:-0}" = 1 ]; then
    PKGS="./..."
  else
    PKGS=$(printf '%s\n' "$GO_CHANGED" | xargs -n1 dirname | sort -u | sed 's|^|./|' | tr '\n' ' ')
  fi
  if [ "$IN_CONTAINER" != 1 ]; then
    WARN sandboxed-tests "$NO_CONTAINER_MSG"; TESTS_GATED=1
  elif OUT=$(sandboxed go test -timeout 20m $PKGS 2>&1); then PASS sandboxed-tests "$PKGS"
  else FAIL sandboxed-tests "$(echo "$OUT" | grep -E '^(--- FAIL|FAIL|# )' | head -5 | tr '\n' ' | ')"; fi

  # 5. a test exists for production changes, in a package you actually touched
  if [ -n "$GO_PROD_CHANGED" ] && [ -z "$GO_TESTS_CHANGED" ]; then
    WARN test-added "production .go changed but no *_test.go changed — new behavior needs a test that fails without it"
  elif [ -n "$GO_PROD_CHANGED" ] && [ -n "$GO_TESTS_CHANGED" ]; then
    PROD_DIRS=$(printf '%s\n' "$GO_PROD_CHANGED" | xargs -n1 dirname | sort -u)
    TEST_DIRS=$(printf '%s\n' "$GO_TESTS_CHANGED" | xargs -n1 dirname | sort -u)
    if [ -n "$(comm -12 <(printf '%s\n' "$PROD_DIRS") <(printf '%s\n' "$TEST_DIRS"))" ]; then
      PASS test-added
    else
      WARN test-added "changed tests live only in packages your production change didn't touch — cover the changed packages"
    fi
  elif [ -n "$GO_TESTS_CHANGED" ]; then
    PASS test-added
  fi

  # 6. revert-check — your changed tests must FAIL on the base without your fix.
  #    (Mirrors the correctness lens: revert the core hunks, re-run the tests.)
  if [ -n "$GO_PROD_CHANGED" ] && [ -n "$GO_TESTS_CHANGED" ] && [ "${SKIP_REVERT_CHECK:-0}" != 1 ] && [ "$IN_CONTAINER" != 1 ]; then
    WARN revert-check "$NO_CONTAINER_MSG"; TESTS_GATED=1
  elif [ -n "$GO_PROD_CHANGED" ] && [ -n "$GO_TESTS_CHANGED" ] && [ "${SKIP_REVERT_CHECK:-0}" != 1 ]; then
    # The base tree comes from git archive, not git worktree add: in the
    # container a linked worktree's git dir is mounted read-only.
    WT=$(mktemp -d)/wt
    if mkdir -p "$WT" && git archive --format=tar -o "$WT.tar" "$MB" 2>/dev/null && tar -xf "$WT.tar" -C "$WT"; then
      RC_OK=1
      for f in $GO_TESTS_CHANGED; do
        mkdir -p "$WT/$(dirname "$f")"; cp "$f" "$WT/$f"
      done
      RC_PKGS=$(printf '%s\n' "$GO_TESTS_CHANGED" | xargs -n1 dirname | sort -u | sed 's|^|./|' | tr '\n' ' ')
      if OUT=$( cd "$WT" && sandboxed go test -timeout 20m $RC_PKGS 2>&1 ); then
        FAIL revert-check "your tests still PASS without your change — they prove nothing; make at least one fail on base"
        RC_OK=0
      else
        if echo "$OUT" | grep -q 'build failed\|cannot find\|undefined:'; then
          WARN revert-check "tests do not compile on base (new symbols) — acceptable, but note it in Evidence"
        else
          RED_TESTS=$(printf '%s\n' "$OUT" | sed -nE 's/^[[:space:]]*--- FAIL: ([A-Za-z0-9_/]+).*/\1/p' | sort -u | head -5 | tr '\n' ' ')
          PASS revert-check "tests fail without the change, as they should${RED_TESTS:+: ${RED_TESTS% }}"
        fi
      fi
      rm -rf "$(dirname "$WT")" 2>/dev/null
      : "$RC_OK"
    else
      WARN revert-check "could not create base worktree — run manually: revert non-test hunks, re-run tests, expect failure"
    fi
  elif [ "${SKIP_REVERT_CHECK:-0}" = 1 ]; then
    SKIP revert-check "SKIP_REVERT_CHECK=1"
  fi
elif [ -n "$GO_CHANGED" ]; then
  WARN go-toolchain "Go not installed — gofmt/vet/build/test/revert checks NOT run"
else
  SKIP go-checks "no .go files changed"
fi

# A bug-fix receipt is an additional check, not a substitute for the suite.
# The validator checks local evidence; it never executes receipt commands.
if [ -n "${REPRO_REPORT:-}" ]; then
  if ! command -v python3 >/dev/null 2>&1; then
    FAIL repro-report "python3 is required to validate REPRO_REPORT"
  elif OUT=$(python3 "$ROOT/skills/agent-deck/scripts/repro/validate.py" "$REPRO_REPORT" --require-status fixed 2>&1); then
    PASS repro-report "$OUT"
  else
    FAIL repro-report "$OUT"
  fi
else
  SKIP repro-report "no REPRO_REPORT provided; bug fixes need reproduction and test-first evidence"
fi

# ------------------------------------------------------------- diff hygiene
ADD=$(git diff --numstat "$MB" HEAD | awk '{a+=$1} END {print a+0}')
DEL=$(git diff --numstat "$MB" HEAD | awk '{d+=$2} END {print d+0}')
TOTAL=$((ADD + DEL))
if [ "$ADD" -gt 3000 ] && [ -z "${LINKED_ISSUE:-}" ]; then
  FAIL diff-size "+$ADD lines with no linked issue/Discussion — gate flags this needs-discussion; agree the shape first (or set LINKED_ISSUE=<n>)"
elif [ "$TOTAL" -gt 400 ]; then
  WARN diff-size "+$ADD/-$DEL — over ~400 changed lines review quality measurably degrades; split what can split, or justify the size in the PR body"
else
  PASS diff-size "+$ADD/-$DEL"
fi

if echo "$CHANGED_ALL" | grep -qx 'CHANGELOG.md'; then
  FAIL forbidden-paths "CHANGELOG.md is edited — entries are added at landing time; drop it from the diff"
else
  PASS no-changelog
fi
if echo "$CHANGED_ALL" | grep -q '^\.github/'; then
  WARN dot-github ".github/ changes never auto-merge (human security gate) — keep them out of unrelated PRs"
fi
if echo "$CHANGED_ALL" | grep -qE '^go\.(mod|sum)$'; then
  WARN dependency-change "go.mod/go.sum touched — community dependency changes get extra scrutiny; justify the module in the PR body"
  if [ "$HAVE_GO" = 1 ]; then
    if OUT=$(sandboxed go mod verify 2>&1) && echo "$OUT" | grep -q 'all modules verified'; then
      PASS go-mod-verify
    else
      FAIL go-mod-verify "$(echo "$OUT" | head -2 | tr '\n' ' | ')"
    fi
  fi
  if git diff "$MB" HEAD -- go.mod | grep -qE '^\+\s*replace\s'; then
    FAIL replace-directive "a 'replace' directive is an automatic stop-for-human — remove it"
  fi
fi
if printf '%s\n' "$ADDED_CODE" | grep -q 'GOPROXY'; then
  FAIL goproxy-override "GOPROXY/module-proxy override introduced — automatic stop-for-human; remove it"
fi

# --------------------------------------------------- hidden-logic self-scan
# Author-side version of the maintainer's hidden-logic sweep (see
# skills/agent-deck/references/contributing-security-self-scan.md for the full manual list). ADDED_LINES and
# ADDED_CODE are defined near the top of the script.
scan_hits() { printf '%s\n' "$ADDED_CODE" | grep -nE "$1" | head -3; }

HITS=$(printf '%s\n' "$ADDED_LINES" | perl -ne 'print if /[\x{200B}-\x{200F}\x{202A}-\x{202E}\x{2060}\x{FEFF}]/' | head -3)
if [ -n "$HITS" ]; then FAIL invisible-chars "zero-width/RTL-override characters in added lines — remove them"; else PASS invisible-chars; fi

HITS=$(scan_hits 'curl[^|;&]*\|[[:space:]]*(ba|z)?sh|wget[^|;&]*\|[[:space:]]*sh')
if [ -n "$HITS" ]; then FAIL curl-pipe-sh "curl|bash / wget|sh introduced — automatic stop-for-human: $HITS"; else PASS curl-pipe-sh; fi

HITS=$(scan_hits '0o?777|0o?666')
if [ -n "$HITS" ]; then WARN file-perms "world-writable mode in added lines — secrets/control dirs need 0600/0700: $HITS"; fi

HITS=$(scan_hits 'InsecureSkipVerify|crypto/(md5|rc4|des)')
if [ -n "$HITS" ]; then WARN weak-crypto "weak crypto / TLS-verify bypass in added lines — confirm or remove: $HITS"; fi

HITS=$(scan_hits 'time\.Now\(\)\.Unix\(\)[[:space:]]*>[[:space:]]*[0-9]{6,}')
if [ -n "$HITS" ]; then WARN time-bomb "literal-timestamp gate in added code — only OK as a fixed clock inside _test.go: $HITS"; fi

PROD_ADDED=$(git diff "$MB" HEAD -- '*.go' ':!*_test.go' | grep '^+' | grep -v '^+++' | sed 's/^+//')
HITS=$(printf '%s\n' "$PROD_ADDED" | grep -nE 'net\.Dial|http\.(Get|Post)\(|websocket|smtp\.' | head -3)
if [ -n "$HITS" ]; then WARN network-calls "new network calls in production paths — the security lens reads each one; justify in the PR body: $HITS"; fi
HITS=$(printf '%s\n' "$PROD_ADDED" | grep -nE 'exec\.Command(Context)?\([^)]*(\+|fmt\.Sprintf)' | head -3)
if [ -n "$HITS" ]; then WARN constructed-exec "exec of a constructed string — pass validated argv, never a shell-interpolated string: $HITS"; fi

# --------------------------------------------------------------- PR-body lint
# With node: .github/scripts/pr-check.mjs check-body, the same parser and rules
# as the server pr-check. Without node: the bash lint below, which mirrors
# .github/workflows/pr-intake.yml checks 1-3 + the INTAKE.md marker contract.
if [ ! -f "$BODY_FILE" ]; then
  WARN pr-body "no PR body draft at '$BODY_FILE' — write one from skills/agent-deck/references/contributing-pr-body-template.md, then re-run: self-check.sh $BODY_FILE"
elif [ "$HAVE_NODE" = 1 ]; then
  BODY=$(cat "$BODY_FILE")
  meaningful() {  # strip HTML comments, checkbox lines, blanks
    printf '%s\n' "$1" | perl -0pe 's/<!--.*?-->//gs' | grep -vE '^[-*][[:space:]]*\[[ xX]\]' | grep -q '[^[:space:]]'
  }
  PC_OUT=$(node "$PR_CHECK_JS" check-body "$BODY_FILE" 2>&1); PC_RC=$?
  if [ "$PC_RC" -gt 1 ]; then
    FAIL pr-check "pr-check.mjs check-body failed: $(printf '%s' "$PC_OUT" | head -2 | tr '\n' ' ')"
  else
    while IFS= read -r pc_line; do
      pc_status=${pc_line%% *}; pc_rest=${pc_line#* }; pc_id=${pc_rest%% *}; pc_msg=${pc_rest#* }
      case "$pc_status" in
        ok) PASS "pr-check/$pc_id" ;;
        return) FAIL "pr-check/$pc_id" "$pc_msg" ;;
        ai) AI_KIND=$pc_id ;;
      esac
    done <<<"$PC_OUT"
  fi
  # Section content beyond pr-check: evidence is a WARN for behaviour changes.
  EVIDENCE=$(printf '%s\n' "$BODY" | awk '/^## / { f = ($0 == "## Evidence") ? 1 : 0; next } f { print }')
  if meaningful "$EVIDENCE"; then PASS evidence
  else WARN evidence "empty — required for behavior changes: real output, capture, or before/after logs (mock-only proof is insufficient)"; fi
  # Marker hygiene (self-check only: the server reads the marker as
  # information and never fails on it). Same FAILs as the bash lint below.
  MARKER=$(printf '%s\n' "$BODY" | grep -E '^[[:space:]]*<!--[[:space:]]*gate:' | tail -1 | sed -E 's/^[[:space:]]+//; s/[[:space:]]+$//')
  LAST_LINE=$(printf '%s\n' "$BODY" | grep -v '^[[:space:]]*$' | tail -1 | sed -E 's/^[[:space:]]+//; s/[[:space:]]+$//')
  M_AI=$(printf '%s' "$MARKER" | sed -nE 's/.*gate:ai=([^ ]+).*/\1/p')
  if [ -n "$MARKER" ] && printf '%s' "$MARKER" | grep -q '<[a-z|-]*>'; then
    FAIL gate-marker "marker still has template placeholders — run: $SELF_REL --pr-body $BODY_FILE"
  elif [ -z "$MARKER" ] || ! printf '%s' "$MARKER" | grep -q 'model_src='; then
    WARN gate-marker "no gate marker with model_src — run: $SELF_REL --pr-body $BODY_FILE"
  elif [ -n "${AI_KIND:-}" ] && [ -n "$M_AI" ] && [ "$M_AI" != "$AI_KIND" ]; then
    FAIL gate-marker "marker says ai=$M_AI but the checked box says $AI_KIND — run: $SELF_REL --pr-body $BODY_FILE (visible sections are authoritative)"
  elif [ "$LAST_LINE" != "$MARKER" ]; then
    WARN gate-marker "marker present but not the last line of the body — run: $SELF_REL --pr-body $BODY_FILE"
  else
    PASS gate-marker
  fi
  if printf '%s\n' "$BODY" | grep -qE 'CRITICAL|URGENT|\bSECURITY\b'; then
    WARN urgency-language "urgency language in the body — without a concrete repro this trips the slop check; real vulnerabilities go through SECURITY.md privately"
  fi
else
  WARN pr-check "node not found: using the bash PR-body lint, which can disagree with the server pr-check; install node for the same result"
  BODY=$(cat "$BODY_FILE")
  section() {  # text of "## <h>" up to next "## "
    printf '%s\n' "$BODY" | awk -v h="## $1" '
      /^## / { f = ($0 == h) ? 1 : 0; next } f { print }'
  }
  meaningful() {  # strip HTML comments, checkbox lines, blanks
    printf '%s\n' "$1" | perl -0pe 's/<!--.*?-->//gs' | grep -vE '^[-*][[:space:]]*\[[ xX]\]' | grep -q '[^[:space:]]'
  }

  MISSING=""
  for h in "What problem does this solve?" "Why this change" "User impact" "AI disclosure" "What actually bothered you" "Checklist"; do
    printf '%s\n' "$BODY" | grep -q "^## $h" || MISSING="$MISSING '## $h'"
  done
  if [ -z "$MISSING" ]; then PASS body-headings
  else FAIL body-headings "missing required section(s):$MISSING (exact headings from .github/PULL_REQUEST_TEMPLATE.md)"; fi

  AI_SECTION=$(section "AI disclosure")
  BOXES=$(printf '%s\n' "$AI_SECTION" | grep -cE '^[-*][[:space:]]*\[[xX]\]' || true)
  AI_KIND=""
  if [ "$BOXES" = 1 ]; then
    LINE=$(printf '%s\n' "$AI_SECTION" | grep -E '^[-*][[:space:]]*\[[xX]\]' | tr '[:upper:]' '[:lower:]')
    case "$LINE" in
      *authored*) AI_KIND=authored ;; *assisted*) AI_KIND=assisted ;; *human*) AI_KIND=human ;;
    esac
    if [ -n "$AI_KIND" ]; then
      PASS ai-disclosure "$AI_KIND"
    else
      FAIL ai-disclosure "checked box not recognized — use the template's Human-written / AI-assisted / AI-authored lines"
    fi
  elif [ "$BOXES" = 0 ]; then
    FAIL ai-disclosure "no box checked — check exactly one (Human-written / AI-assisted / AI-authored)"
  else
    FAIL ai-disclosure "$BOXES boxes checked — check exactly one"
  fi

  if [ "$AI_KIND" = assisted ] || [ "$AI_KIND" = authored ]; then
    MODEL_LINE=$(printf '%s\n' "$AI_SECTION" | grep -i 'Model(s), if AI helped' | perl -pe 's/<!--.*?-->//g; s/.*helped:\**//i')
    if printf '%s' "$MODEL_LINE" | grep -q '[^[:space:]]'; then PASS model-named "$(echo $MODEL_LINE)"
    else FAIL model-named "AI helped but no model named — name it (e.g. claude-opus-4-x) or write 'unsure'"; fi
  fi

  if meaningful "$(section 'What actually bothered you')"; then PASS human-intent
  else FAIL human-intent "empty — one real sentence; if an agent opened this, quote what the human asked for (the one field intake cannot accept blank)"; fi

  if meaningful "$(section 'Evidence')"; then PASS evidence
  else WARN evidence "empty — required for behavior changes: real output, capture, or before/after logs (mock-only proof is insufficient)"; fi

  MARKER=$(printf '%s\n' "$BODY" | grep -oE '<!--[[:space:]]*gate:ai=[^[:space:]]+[[:space:]]+model=[^[:space:]]+[[:space:]]+intent=[^[:space:]]+[[:space:]]*-->' | tail -1)
  if [ -z "$MARKER" ]; then
    WARN gate-marker "no gate marker — add as the LAST line: <!-- gate:ai=$AI_KIND model=<name-or-unsure> intent=yes -->"
  elif printf '%s' "$MARKER" | grep -q '<[a-z|-]*>'; then
    FAIL gate-marker "marker still has template placeholders — fill in real values"
  else
    M_AI=$(printf '%s' "$MARKER" | sed -E 's/.*gate:ai=([^ ]+).*/\1/')
    LAST_LINE=$(printf '%s\n' "$BODY" | grep -v '^[[:space:]]*$' | tail -1)
    if [ -n "$AI_KIND" ] && [ "$M_AI" != "$AI_KIND" ]; then
      FAIL gate-marker "marker says ai=$M_AI but the checked box says $AI_KIND — make them agree (visible sections are authoritative)"
    elif [ "$LAST_LINE" != "$MARKER" ]; then
      WARN gate-marker "marker present but not the last line of the body — move it to the very end"
    else
      PASS gate-marker "$MARKER"
    fi
  fi

  if printf '%s\n' "$BODY" | grep -qE 'CRITICAL|URGENT|\bSECURITY\b'; then
    WARN urgency-language "urgency language in the body — without a concrete repro this trips the slop check; real vulnerabilities go through SECURITY.md privately"
  fi
fi

# ----------------------------------------------------------------- summary
if [ "$TESTS_GATED" = 1 ]; then
  echo
  echo "go test was NOT run on this host. Rerun this check inside a container:"
  docker_command
fi
echo
echo "== summary: $pass PASS, $fail FAIL, $warn WARN, $skip skipped =="
if [ "$fail" -gt 0 ]; then
  echo "Fix every FAIL before opening the PR (exact fixes: skills/agent-deck/references/contributing-gate-spec.md)."
  exit 1
fi
if [ "$warn" -gt 0 ]; then
  echo "Resolve each WARN or explain it honestly in the PR body — stated imperfections pass; silent ones become review flags."
fi
if [ "$TESTS_GATED" = 1 ]; then
  echo "Not ready yet: go test has not run. Run the Docker command above, then open."
else
  echo "Ready to open. Use the PR body you just linted, marker line last."
fi
exit 0
