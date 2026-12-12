#!/usr/bin/env bash
# Install the pinned Hugo release into DIR (default: ./build/bin), checking its
# sha256 against the value pinned here, never trusting the download alone.
# Used by .github/workflows/pages.yml and docs-sync.yml and by `make site`.
# Bump: change HUGO_VERSION and the sums from the release's checksums.txt.
set -euo pipefail

HUGO_VERSION=0.170.1
declare -A HUGO_SHA256=(
  [linux-amd64]=841a5462853aefc9942e4de1e8a5d75584b6a5181941e6ad3f1d745190e03cd8
  [linux-arm64]=6f57f13bc47c000c0d36c7f5a446d6c06f7956d8e102cc2a13735e0c0225b2d2
)

dir=${1:-build/bin}
os=$(uname -s | tr '[:upper:]' '[:lower:]')
arch=$(uname -m)
case "$arch" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
esac
key="$os-$arch"
if [ -z "${HUGO_SHA256[$key]:-}" ]; then
  echo "install-hugo: no pinned Hugo build for $key; install Hugo $HUGO_VERSION yourself (macOS: brew install hugo)" >&2
  exit 2
fi
if [ -x "$dir/hugo" ] && "$dir/hugo" version 2>/dev/null | grep -q "v$HUGO_VERSION-"; then
  exit 0
fi

asset="hugo_${HUGO_VERSION}_${key}.tar.gz"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
curl -fsSL --retry 3 -o "$tmp/$asset" "https://github.com/gohugoio/hugo/releases/download/v${HUGO_VERSION}/${asset}"
echo "${HUGO_SHA256[$key]}  $tmp/$asset" | sha256sum -c --status - || {
  echo "install-hugo: sha256 mismatch for $asset" >&2
  exit 1
}
mkdir -p "$dir"
tar -xzf "$tmp/$asset" -C "$tmp" hugo
install -m 0755 "$tmp/hugo" "$dir/hugo"
"$dir/hugo" version
