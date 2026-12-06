#!/usr/bin/env bash
# Prove the website's Content-Security-Policy only lets pages send data to the
# configured early-access provider (website/hugo.toml params.earlyAccess):
#   1. form off: connect-src and form-action are 'self' only, on every page;
#   2. a supported provider: exactly 'self' plus that provider's origin;
#   3. a host outside params.earlyAccess.providers, or plain http: the build fails.
# Usage: scripts/check-site-csp.sh <hugo> <staged site dir (docsgen -site)> <work dir>
set -euo pipefail
hugo=$1 src=$2 work=$3
mkdir -p "$work"
work=$(cd "$work" && pwd)

csp_of() { # print "connect-src=... form-action=..." for a built page
  python3 -I - "$1" <<'PY'
import html, re, sys
page = open(sys.argv[1], encoding="utf-8").read()
m = re.search(r'http-equiv="?Content-Security-Policy"?\s+content="([^"]*)"', page)
if not m:
    sys.exit("no CSP meta tag in " + sys.argv[1])
csp = {d.split()[0]: " ".join(d.split()[1:]) for d in html.unescape(m.group(1)).split(";") if d.strip()}
print("connect-src=%s form-action=%s" % (csp.get("connect-src"), csp.get("form-action")))
PY
}

build() { # build <name> <action>; returns hugo's exit code
  HUGO_PARAMS_EARLYACCESS_ACTION="$2" HUGO_PARAMS_EARLYACCESS_PRIVACYREADY=true \
    "$hugo" --source "$src" --destination "$work/$1" --minify >"$work/$1.log" 2>&1
}

fail=0
expect() { # expect <what> <got> <want>
  if [ "$2" = "$3" ]; then echo "ok   $1: $2"; else echo "FAIL $1: got '$2', want '$3'"; fail=1; fi
}

build off ""
for page in index.html early-access/index.html guide/install/index.html; do
  expect "off, $page" "$(csp_of "$work/off/$page")" "connect-src='self' form-action='self'"
done

build formspree "https://formspree.io/f/test"
expect "formspree, early-access" "$(csp_of "$work/formspree/early-access/index.html")" \
  "connect-src='self' https://formspree.io form-action='self' https://formspree.io"
expect "formspree, home" "$(csp_of "$work/formspree/index.html")" \
  "connect-src='self' https://formspree.io form-action='self' https://formspree.io"

for bad in "https://evil.example/collect" "http://formspree.io/f/test" "https://formspree.io.evil.example/f/x"; do
  if build bad "$bad"; then
    echo "FAIL $bad: the build passed"; fail=1
  else
    echo "ok   $bad: the build fails ($(grep -o 'not in params.earlyAccess.providers\|must be an https URL' "$work/bad.log" | head -1))"
  fi
done
exit $fail
