#!/usr/bin/env bash
# Resilient APT package installer for GitHub Actions runners and containers.
#
# Preinstalled third-party APT sources on hosted runners (such as
# packages.microsoft.com) occasionally return 403/5xx or time out and abort
# `apt-get update` before any test runs (issue #3547). All packages our
# workflows install (tmux, zoxide, jq, python3-yaml, openssh-*, python3) live
# in the official Ubuntu/Debian distribution repositories.
#
# Strategy (no new package sources or downloads are added, and /etc/apt is
# never modified):
#   1. Build a temporary APT sources view containing only official Ubuntu or
#      Debian entries already present in /etc/apt/sources.list and
#      /etc/apt/sources.list.d/*.{sources,list}, skipping third-party lists.
#      If no standard Ubuntu/Debian sources exist (e.g. a custom mirror),
#      fall back to the system sources unchanged.
#   2. Run `apt-get update -qq` with Acquire::Retries, network/lock timeouts,
#      and a short retry loop. If update still fails (for instance an
#      unreachable extra pocket or source in fallback mode), log a warning and
#      continue to `apt-get install`.
#   3. Run `apt-get install -y` with the same APT options and fail loudly if
#      the requested packages cannot be installed.
#
# Usage:
#   .github/scripts/apt-install.sh [--no-install-recommends] \
#     [--update-log <file>] [--install-log <file>] [--] <pkg> [<pkg> ...]

set -euo pipefail

usage() {
  echo "usage: $0 [--no-install-recommends] [--update-log <file>] [--install-log <file>] [--] <pkg> [<pkg> ...]" >&2
}

install_flags=()
update_log=""
install_log=""
packages=()

while [ $# -gt 0 ]; do
  case "$1" in
    --no-install-recommends)
      install_flags+=("--no-install-recommends")
      shift
      ;;
    --update-log)
      [ $# -ge 2 ] || { usage; exit 2; }
      update_log="$2"
      shift 2
      ;;
    --install-log)
      [ $# -ge 2 ] || { usage; exit 2; }
      install_log="$2"
      shift 2
      ;;
    --)
      shift
      packages+=("$@")
      break
      ;;
    -*)
      echo "apt-install: unknown option: $1" >&2
      usage
      exit 2
      ;;
    *)
      packages+=("$1")
      shift
      ;;
  esac
done

if [ "${#packages[@]}" -eq 0 ]; then
  usage
  exit 2
fi

apt_bin="${APT_GET_BIN:-apt-get}"
sources_list_path="${APT_SOURCES_LIST:-/etc/apt/sources.list}"
sources_dir_path="${APT_SOURCES_LIST_D:-/etc/apt/sources.list.d}"
apt_retries="${APT_RETRIES:-3}"
max_attempts="${APT_UPDATE_ATTEMPTS:-3}"
retry_base_delay="${APT_RETRY_BASE_DELAY:-2}"

apt_prefix=()
if [ -n "${APT_SUDO+x}" ]; then
  if [ -n "$APT_SUDO" ]; then
    read -ra apt_prefix <<< "$APT_SUDO"
  fi
elif [ "$(id -u)" -ne 0 ]; then
  apt_prefix=(sudo)
fi

is_official_os_uri() {
  local uri="$1" host mirror_file mline mcount
  case "$uri" in
    http://*|https://*)
      host="${uri#*://}"
      host="${host%%/*}"
      host="${host%%:*}"
      host="${host,,}"
      case "$host" in
        ubuntu.com|*.ubuntu.com|debian.org|*.debian.org)
          return 0
          ;;
        *)
          return 1
          ;;
      esac
      ;;
    mirror+file:/*)
      mirror_file="${uri#mirror+file:}"
      [ -f "$mirror_file" ] && [ -r "$mirror_file" ] || return 1
      mcount=0
      while IFS= read -r mline || [ -n "$mline" ]; do
        mline="${mline%$'\r'}"
        mline="${mline#"${mline%%[![:space:]]*}"}"
        [ -n "$mline" ] || continue
        [[ "$mline" != \#* ]] || continue
        mline="${mline%%[[:space:]]*}"
        mcount=$((mcount + 1))
        case "$mline" in
          http://*|https://*)
            is_official_os_uri "$mline" || return 1
            ;;
          *)
            return 1
            ;;
        esac
      done < "$mirror_file"
      [ "$mcount" -gt 0 ]
      return $?
      ;;
    *)
      return 1
      ;;
  esac
}

# Extract the URI from one active .list line; prints nothing if the line is
# blank, a comment, or not a deb/deb-src entry.
extract_list_line_uri() {
  local line="${1%$'\r'}"
  local trimmed="${line#"${line%%[![:space:]]*}"}"
  [ -n "$trimmed" ] || return 0
  [[ "$trimmed" != \#* ]] || return 0
  case "$trimmed" in
    deb\ *|deb$'\t'*|deb-src\ *|deb-src$'\t'*) ;;
    *) return 0 ;;
  esac
  local rest="${trimmed%%#*}"
  rest="${rest#deb-src}"
  rest="${rest#deb}"
  rest="${rest#"${rest%%[![:space:]]*}"}"
  if [[ "$rest" == \[*\]* ]]; then
    rest="${rest#*\]}"
    rest="${rest#"${rest%%[![:space:]]*}"}"
  fi
  printf '%s\n' "${rest%%[[:space:]]*}"
}

# Return 0 iff file has at least one active official Ubuntu/Debian URI and no
# third-party URIs.
file_has_only_official_sources() {
  local file="$1"
  local ext="${file##*.}"
  local active_uri_count=0
  local stanza_uri_count=0
  local stanza_disabled=0
  local in_uris=0
  local line trimmed token rest uri
  local -a tokens=()

  if [ "$ext" = "sources" ]; then
    while IFS= read -r line || [ -n "$line" ]; do
      line="${line%$'\r'}"
      trimmed="${line#"${line%%[![:space:]]*}"}"
      if [ -z "$trimmed" ]; then
        if [ "$stanza_disabled" -eq 0 ]; then
          active_uri_count=$((active_uri_count + stanza_uri_count))
        fi
        stanza_uri_count=0
        stanza_disabled=0
        in_uris=0
        continue
      fi
      if [[ "$trimmed" == \#* ]]; then
        continue
      fi
      if [[ "$line" =~ ^[[:space:]]+ ]] && [ "$in_uris" -eq 1 ]; then
        rest="$trimmed"
      elif [[ "$trimmed" =~ ^[Uu][Rr][Ii][Ss]:[[:space:]]*(.*)$ ]]; then
        in_uris=1
        rest="${BASH_REMATCH[1]}"
      elif [[ "$trimmed" =~ ^[Ee][Nn][Aa][Bb][Ll][Ee][Dd]:[[:space:]]*([Nn][Oo]|[Ff][Aa][Ll][Ss][Ee]|0)[[:space:]]*$ ]]; then
        stanza_disabled=1
        in_uris=0
        continue
      else
        in_uris=0
        continue
      fi
      read -ra tokens <<< "$rest"
      for token in "${tokens[@]}"; do
        stanza_uri_count=$((stanza_uri_count + 1))
        if ! is_official_os_uri "$token"; then
          return 1
        fi
      done
    done < "$file"
    if [ "$stanza_disabled" -eq 0 ]; then
      active_uri_count=$((active_uri_count + stanza_uri_count))
    fi
    [ "$active_uri_count" -gt 0 ]
    return $?
  fi

  while IFS= read -r line || [ -n "$line" ]; do
    uri="$(extract_list_line_uri "$line")"
    [ -n "$uri" ] || continue
    active_uri_count=$((active_uri_count + 1))
    if ! is_official_os_uri "$uri"; then
      return 1
    fi
  done < "$file"

  [ "$active_uri_count" -gt 0 ]
}

tmp_dir="$(mktemp -d)"
cleanup() {
  if [ -d "$tmp_dir" ]; then
    find "$tmp_dir" -mindepth 1 -delete 2>/dev/null || true
    rmdir "$tmp_dir" 2>/dev/null || true
  fi
}
trap cleanup EXIT

filtered_list="$tmp_dir/sources.list"
filtered_parts="$tmp_dir/sources.list.d"
: > "$filtered_list"
mkdir -p "$filtered_parts"

os_sources_found=0

if [ -f "$sources_list_path" ] && [ -r "$sources_list_path" ]; then
  while IFS= read -r line || [ -n "$line" ]; do
    uri="$(extract_list_line_uri "$line")"
    [ -n "$uri" ] || continue
    if is_official_os_uri "$uri"; then
      printf '%s\n' "${line%$'\r'}" >> "$filtered_list"
      os_sources_found=$((os_sources_found + 1))
    else
      echo "apt-install: skipping third-party entry in sources.list ($uri)" >&2
    fi
  done < "$sources_list_path"
fi

if [ -d "$sources_dir_path" ]; then
  shopt -s nullglob
  for src_file in "$sources_dir_path"/*.sources "$sources_dir_path"/*.list; do
    [ -f "$src_file" ] && [ -r "$src_file" ] || continue
    if file_has_only_official_sources "$src_file"; then
      cp "$src_file" "$filtered_parts/$(basename "$src_file")"
      os_sources_found=$((os_sources_found + 1))
    else
      echo "apt-install: skipping third-party source $(basename "$src_file")" >&2
    fi
  done
  shopt -u nullglob
fi

apt_source_opts=()
if [ "$os_sources_found" -gt 0 ]; then
  apt_source_opts=(
    -o "Dir::Etc::sourcelist=$filtered_list"
    -o "Dir::Etc::sourceparts=$filtered_parts"
    -o "APT::Get::List-Cleanup=false"
  )
else
  echo "apt-install: no official Ubuntu/Debian sources detected; using system sources with retry fallback" >&2
fi

apt_common_opts=(
  -o "Acquire::Retries=$apt_retries"
  -o "Acquire::http::Timeout=30"
  -o "Acquire::https::Timeout=30"
  -o "Dpkg::Lock::Timeout=60"
  ${apt_source_opts[@]+"${apt_source_opts[@]}"}
)

run_apt() {
  ${apt_prefix[@]+"${apt_prefix[@]}"} env DEBIAN_FRONTEND=noninteractive "$apt_bin" "$@"
}

if [ -n "$update_log" ]; then
  : > "$update_log"
fi

update_ok=0
attempt=1
while [ "$attempt" -le "$max_attempts" ]; do
  rc=0
  if [ -n "$update_log" ]; then
    run_apt update -qq "${apt_common_opts[@]}" 2>&1 | tee -a "$update_log" || rc=$?
  else
    run_apt update -qq "${apt_common_opts[@]}" || rc=$?
  fi
  if [ "$rc" -eq 0 ]; then
    update_ok=1
    break
  fi
  if [ "$attempt" -lt "$max_attempts" ]; then
    delay=$((attempt * retry_base_delay))
    echo "apt-install: apt-get update failed (attempt $attempt/$max_attempts, exit $rc); retrying in ${delay}s" >&2
    if [ "$delay" -gt 0 ]; then
      sleep "$delay"
    fi
  fi
  attempt=$((attempt + 1))
done

if [ "$update_ok" -ne 1 ]; then
  echo "apt-install: warning: apt-get update failed after $max_attempts attempt(s); attempting package install anyway" >&2
fi

if [ -n "$install_log" ]; then
  run_apt install -y ${install_flags[@]+"${install_flags[@]}"} "${apt_common_opts[@]}" -- "${packages[@]}" 2>&1 | tee "$install_log"
else
  run_apt install -y ${install_flags[@]+"${install_flags[@]}"} "${apt_common_opts[@]}" -- "${packages[@]}"
fi
