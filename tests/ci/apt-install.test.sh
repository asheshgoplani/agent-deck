#!/usr/bin/env bash
# Unit tests for .github/scripts/apt-install.sh and a guard checking every
# workflow step in .github/workflows/ uses resilient APT installation
# (issue #3547). Needs bash and python3 with PyYAML, no root or network.

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SCRIPT="$ROOT/.github/scripts/apt-install.sh"
WF_DIR="$ROOT/.github/workflows"

ERRORS=0
pass() { echo "PASS: $1"; }
fail() { echo "FAIL: $1" >&2; ERRORS=$((ERRORS + 1)); }

TMP="$(mktemp -d)"
cleanup() {
  if [ -d "$TMP" ]; then
    find "$TMP" -mindepth 1 -delete 2>/dev/null || true
    rmdir "$TMP" 2>/dev/null || true
  fi
}
trap cleanup EXIT

# Build a fake apt-get that records every invocation and snapshots the
# Dir::Etc::sourcelist / Dir::Etc::sourceparts paths passed to it.
FAKE_APT="$TMP/fake-apt-get"
cat > "$FAKE_APT" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
echo "CALL: $*" >> "$FAKE_LOG"

subcmd="${1:-}"
for arg in "$@"; do
  case "$arg" in
    Dir::Etc::sourcelist=*)
      p="${arg#Dir::Etc::sourcelist=}"
      if [ -n "${FAKE_SNAP_DIR:-}" ] && [ -f "$p" ]; then
        cp "$p" "$FAKE_SNAP_DIR/sourcelist.$subcmd"
      fi
      ;;
    Dir::Etc::sourceparts=*)
      p="${arg#Dir::Etc::sourceparts=}"
      if [ -n "${FAKE_SNAP_DIR:-}" ] && [ -d "$p" ]; then
        ls -1 "$p" | sort > "$FAKE_SNAP_DIR/sourceparts.$subcmd"
      fi
      ;;
  esac
done

if [ "$subcmd" = "update" ]; then
  count=0
  if [ -f "$FAKE_COUNT_FILE" ]; then
    count="$(cat "$FAKE_COUNT_FILE")"
  fi
  count=$((count + 1))
  printf '%s\n' "$count" > "$FAKE_COUNT_FILE"
  if [ "${FAKE_UPDATE_FAIL_COUNT:-0}" -ge "$count" ]; then
    echo "E: Failed to fetch https://packages.microsoft.com/ubuntu/26.04/prod/dists/resolute/InRelease  403  Forbidden" >&2
    exit 100
  fi
  echo "Hit:1 http://azure.archive.ubuntu.com/ubuntu resolute InRelease"
  exit 0
fi

if [ "$subcmd" = "install" ]; then
  if [ "${FAKE_INSTALL_FAIL:-0}" -ne 0 ]; then
    echo "E: Unable to locate package nonexistent-pkg" >&2
    exit 100
  fi
  echo "Setting up requested packages..."
  exit 0
fi

exit 0
EOF
chmod +x "$FAKE_APT"

# ---- Case 1: Ubuntu 24.04/26.04 layout (ubuntu.sources + third-party lists) ----
C1="$TMP/case1"
mkdir -p "$C1/sources.list.d" "$C1/snap"
printf '# Ubuntu sources moved to ubuntu.sources\n' > "$C1/sources.list"
cat > "$C1/sources.list.d/ubuntu.sources" <<'EOF'
Types: deb
URIs: http://azure.archive.ubuntu.com/ubuntu/
Suites: resolute resolute-updates resolute-backports
Components: main universe restricted multiverse
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg

Types: deb
URIs: http://security.ubuntu.com/ubuntu/
Suites: resolute-security
Components: main universe restricted multiverse
Signed-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg
EOF
cat > "$C1/sources.list.d/microsoft-prod.list" <<'EOF'
deb [arch=amd64,arm64,armhf signed-by=/usr/share/keyrings/microsoft-prod.gpg] https://packages.microsoft.com/ubuntu/26.04/prod resolute main
EOF
cat > "$C1/sources.list.d/github-cli.sources" <<'EOF'
Types: deb
URIs: https://cli.github.com/packages
Suites: stable
Components: main
EOF

if APT_GET_BIN="$FAKE_APT" APT_SUDO="" APT_RETRY_BASE_DELAY=0 \
  APT_SOURCES_LIST="$C1/sources.list" APT_SOURCES_LIST_D="$C1/sources.list.d" \
  FAKE_LOG="$C1/apt.log" FAKE_COUNT_FILE="$C1/count" FAKE_SNAP_DIR="$C1/snap" \
  bash "$SCRIPT" tmux zoxide >"$C1/out.log" 2>&1; then
  parts="$(cat "$C1/snap/sourceparts.update")"
  if [ "$parts" = "ubuntu.sources" ] && grep -Fq "Acquire::Retries=3" "$C1/apt.log" && grep -Fq -- "-- tmux zoxide" "$C1/apt.log"; then
    pass "Ubuntu 24.04/26.04 layout keeps only ubuntu.sources and excludes third-party lists"
  else
    fail "case 1 unexpected sourceparts='$parts' or log: $(cat "$C1/apt.log")"
  fi
else
  fail "case 1 failed unexpectedly: $(cat "$C1/out.log")"
fi

# ---- Case 1b: GitHub ubuntu-26.04 runner layout (mirror+file:/etc/apt/apt-mirrors.txt) ----
C1B="$TMP/case1b"
mkdir -p "$C1B/sources.list.d" "$C1B/snap"
cat > "$C1B/apt-mirrors.txt" <<'EOF'
http://azure.archive.ubuntu.com/ubuntu/	priority:1
http://archive.ubuntu.com/ubuntu/	priority:2
http://security.ubuntu.com/ubuntu/	priority:3
EOF
cat > "$C1B/bad-mirrors.txt" <<'EOF'
https://packages.microsoft.com/ubuntu/26.04/prod
EOF
cat > "$C1B/sources.list.d/ubuntu.sources" <<EOF
Types: deb
URIs: mirror+file:$C1B/apt-mirrors.txt
Suites: resolute resolute-updates resolute-backports
Components: main universe restricted multiverse
EOF
cat > "$C1B/sources.list.d/evil-mirror.sources" <<EOF
Types: deb
URIs: mirror+file:$C1B/bad-mirrors.txt
Suites: resolute
Components: main
EOF
cp "$C1/sources.list.d/microsoft-prod.list" "$C1B/sources.list.d/"

if APT_GET_BIN="$FAKE_APT" APT_SUDO="" APT_RETRY_BASE_DELAY=0 \
  APT_SOURCES_LIST="$C1/sources.list" APT_SOURCES_LIST_D="$C1B/sources.list.d" \
  FAKE_LOG="$C1B/apt.log" FAKE_COUNT_FILE="$C1B/count" FAKE_SNAP_DIR="$C1B/snap" \
  bash "$SCRIPT" tmux zoxide >"$C1B/out.log" 2>&1; then
  parts="$(cat "$C1B/snap/sourceparts.update")"
  if [ "$parts" = "ubuntu.sources" ] && ! grep -Fq "retry fallback" "$C1B/out.log"; then
    pass "GitHub runner mirror+file layout keeps ubuntu.sources and rejects third-party mirrorlist"
  else
    fail "case 1b unexpected sourceparts='$parts' out='$(cat "$C1B/out.log")'"
  fi
else
  fail "case 1b failed unexpectedly: $(cat "$C1B/out.log")"
fi

# ---- Case 2: Ubuntu 22.04 layout (sources.list with mixed lines + microsoft-prod.list) ----
C2="$TMP/case2"
mkdir -p "$C2/sources.list.d" "$C2/snap"
cat > "$C2/sources.list" <<'EOF'
# Official Ubuntu
deb http://archive.ubuntu.com/ubuntu/ jammy main universe
deb [arch=amd64] https://packages.microsoft.com/ubuntu/22.04/prod jammy main
deb http://security.ubuntu.com/ubuntu jammy-security main universe
EOF
printf 'deb https://packages.microsoft.com/ubuntu/22.04/prod jammy main\n' > "$C2/sources.list.d/microsoft-prod.list"

if APT_GET_BIN="$FAKE_APT" APT_SUDO="" APT_RETRY_BASE_DELAY=0 \
  APT_SOURCES_LIST="$C2/sources.list" APT_SOURCES_LIST_D="$C2/sources.list.d" \
  FAKE_LOG="$C2/apt.log" FAKE_COUNT_FILE="$C2/count" FAKE_SNAP_DIR="$C2/snap" \
  bash "$SCRIPT" tmux >"$C2/out.log" 2>&1; then
  parts="$(cat "$C2/snap/sourceparts.update")"
  if [ -z "$parts" ] && grep -Fq "archive.ubuntu.com" "$C2/snap/sourcelist.update" && ! grep -Fq "packages.microsoft.com" "$C2/snap/sourcelist.update"; then
    pass "Ubuntu 22.04 layout strips third-party lines from sources.list and empties sourceparts"
  else
    fail "case 2 filtered list wrong: parts='$parts' list='$(cat "$C2/snap/sourcelist.update")'"
  fi
else
  fail "case 2 failed unexpectedly: $(cat "$C2/out.log")"
fi

# ---- Case 3: Debian container layout (debian.sources + third-party) ----
C3="$TMP/case3"
mkdir -p "$C3/sources.list.d" "$C3/snap"
cat > "$C3/sources.list.d/debian.sources" <<'EOF'
Types: deb
URIs: http://deb.debian.org/debian
Suites: trixie trixie-updates
Components: main
EOF
printf 'deb https://download.docker.com/linux/debian trixie stable\n' > "$C3/sources.list.d/docker.list"

if APT_GET_BIN="$FAKE_APT" APT_SUDO="" APT_RETRY_BASE_DELAY=0 \
  APT_SOURCES_LIST="$C3/nonexistent" APT_SOURCES_LIST_D="$C3/sources.list.d" \
  FAKE_LOG="$C3/apt.log" FAKE_COUNT_FILE="$C3/count" FAKE_SNAP_DIR="$C3/snap" \
  bash "$SCRIPT" tmux >"$C3/out.log" 2>&1; then
  parts="$(cat "$C3/snap/sourceparts.update")"
  if [ "$parts" = "debian.sources" ]; then
    pass "Debian layout keeps only debian.sources and skips third-party list"
  else
    fail "case 3 unexpected sourceparts='$parts'"
  fi
else
  fail "case 3 failed unexpectedly: $(cat "$C3/out.log")"
fi

# ---- Case 4: Fallback when no standard OS domain exists + update fails -> continues to install ----
C4="$TMP/case4"
mkdir -p "$C4/sources.list.d" "$C4/snap"
printf 'deb http://mirror.internal.example/ubuntu noble main\n' > "$C4/sources.list"

if APT_GET_BIN="$FAKE_APT" APT_SUDO="" APT_RETRY_BASE_DELAY=0 APT_UPDATE_ATTEMPTS=2 \
  APT_SOURCES_LIST="$C4/sources.list" APT_SOURCES_LIST_D="$C4/sources.list.d" \
  FAKE_LOG="$C4/apt.log" FAKE_COUNT_FILE="$C4/count" FAKE_UPDATE_FAIL_COUNT=99 \
  bash "$SCRIPT" tmux >"$C4/out.log" 2>&1; then
  attempts="$(cat "$C4/count")"
  if [ "$attempts" = "2" ] && ! grep -Fq "Dir::Etc::sourceparts" "$C4/apt.log" && grep -Fq "attempting package install anyway" "$C4/out.log"; then
    pass "fallback mode retries update and succeeds when install succeeds"
  else
    fail "case 4 unexpected attempts='$attempts' out='$(cat "$C4/out.log")'"
  fi
else
  fail "case 4 should have continued to install and succeeded: $(cat "$C4/out.log")"
fi

# ---- Case 5: Real install failure propagates non-zero exit ----
C5="$TMP/case5"
mkdir -p "$C5/sources.list.d"
cp "$C1/sources.list.d/ubuntu.sources" "$C5/sources.list.d/"

if APT_GET_BIN="$FAKE_APT" APT_SUDO="" APT_RETRY_BASE_DELAY=0 \
  APT_SOURCES_LIST="$C1/sources.list" APT_SOURCES_LIST_D="$C5/sources.list.d" \
  FAKE_LOG="$C5/apt.log" FAKE_COUNT_FILE="$C5/count" FAKE_INSTALL_FAIL=1 \
  bash "$SCRIPT" nonexistent-pkg >"$C5/out.log" 2>&1; then
  fail "case 5 should have failed when apt-get install fails"
else
  pass "real apt-get install failure exits non-zero"
fi

# ---- Case 6: --no-install-recommends, --update-log, and --install-log ----
C6="$TMP/case6"
mkdir -p "$C6/sources.list.d"
cp "$C1/sources.list.d/ubuntu.sources" "$C6/sources.list.d/"

if APT_GET_BIN="$FAKE_APT" APT_SUDO="" APT_RETRY_BASE_DELAY=0 \
  APT_SOURCES_LIST="$C1/sources.list" APT_SOURCES_LIST_D="$C6/sources.list.d" \
  FAKE_LOG="$C6/apt.log" FAKE_COUNT_FILE="$C6/count" \
  bash "$SCRIPT" --no-install-recommends --update-log "$C6/u.log" --install-log "$C6/i.log" openssh-server tmux >"$C6/out.log" 2>&1; then
  if grep -Fq -- "--no-install-recommends" "$C6/apt.log" && [ -s "$C6/u.log" ] && [ -s "$C6/i.log" ]; then
    pass "--no-install-recommends and log files work as expected"
  else
    fail "case 6 missing flag or logs"
  fi
else
  fail "case 6 failed unexpectedly: $(cat "$C6/out.log")"
fi

# ---- Case 7: Every workflow in .github/workflows/ uses resilient apt-get ----
bad_workflows=()
shopt -s nullglob
for wf in "$WF_DIR"/*.yml "$WF_DIR"/*.yaml; do
  # Allow apt-get only inside Dockerfile RUN lines that pass Acquire::Retries,
  # or in comments. Any runner-level `apt-get update` must go through apt-install.sh.
  while IFS= read -r match; do
    [ -n "$match" ] || continue
    line_body="${match#*:}"
    # Skip YAML comments
    if [[ "$line_body" =~ ^[[:space:]]*# ]]; then
      continue
    fi
    # Allow inline Dockerfile RUN with Acquire::Retries
    if [[ "$line_body" =~ ^[[:space:]]*RUN[[:space:]] ]] && [[ "$line_body" == *"Acquire::Retries"* ]]; then
      continue
    fi
    bad_workflows+=("$(basename "$wf"):$match")
  done < <(grep -n "apt-get update" "$wf" || true)
done
shopt -u nullglob

if [ "${#bad_workflows[@]}" -eq 0 ]; then
  pass "no workflow runs unguarded apt-get update"
else
  fail "unguarded apt-get update found in workflows: ${bad_workflows[*]}"
fi

# The regression gate checks out the raw head, which may predate the helper.
# Run the actual install step with stub helpers in the two checkout directories.
python3 -I - "$WF_DIR/fix-regression-gate.yml" "$TMP" <<'PY'
from pathlib import Path
import subprocess
import sys
import yaml

steps = yaml.safe_load(Path(sys.argv[1]).read_text())["jobs"]["gate"]["steps"]
install = next(step for step in steps if step.get("name") == "Install tmux")
for copies in (["trusted"], ["trusted", "head"], ["head"]):
    workspace = Path(sys.argv[2]) / "-".join(copies)
    for checkout in ("trusted", "head"):
        helper = workspace / checkout / ".github/scripts/apt-install.sh"
        helper.parent.mkdir(parents=True)
        if checkout in copies:
            helper.write_text(f'echo "{checkout} $*"\n')
    output = subprocess.check_output(
        ["bash", "-e", "-c", install["run"]],
        cwd=workspace / install.get("working-directory", "."),
        text=True,
    )
    if output.strip() != f"{copies[0]} tmux":
        sys.exit(f"FAIL: helpers in {copies}, installer ran {output!r}")
    print(f"PASS: helpers in {copies}, installed tmux via {copies[0]}")
PY

if [ "$ERRORS" -ne 0 ]; then
  exit 1
fi
