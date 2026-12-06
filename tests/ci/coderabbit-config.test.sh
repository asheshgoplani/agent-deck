#!/usr/bin/env bash
# Guards .coderabbit.yaml. CodeRabbit ignores a key it does not know, without a
# word: the old `reviews.ignore_users` list never applied for that reason. This
# test parses the YAML, then checks every key against the CodeRabbit schema
# (https://coderabbit.ai/integrations/schema.v2.json; the key lists below are
# copied from it) and the settings the maintainer asked for:
#   - bots and the maintainer's own PRs are skipped (auto_review.ignore_usernames);
#   - CodeRabbit never edits the PR body (summary in the walkthrough only);
#   - no sequence diagrams, suggested reviewers or generated unit tests.
# The checker runs first on broken fixtures (each must fail), then on the real file.
#
# Needs python3 plus a YAML parser: PyYAML, or Ruby's YAML (both on ubuntu-latest).
# Run: bash tests/ci/coderabbit-config.test.sh

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
ERRORS=0
fail() { echo "FAIL: $1" >&2; ERRORS=$((ERRORS + 1)); }
pass() { echo "PASS: $1"; }

TMP="$(mktemp -d)"
trap 'trash "$TMP" 2>/dev/null || command rm -rf "$TMP"' EXIT

# yaml2json <file>: the parsed YAML as JSON on stdout.
yaml2json() {
  if python3 -c 'import yaml' 2>/dev/null; then
    python3 -I -c 'import json,sys,yaml; print(json.dumps(yaml.safe_load(open(sys.argv[1]))))' "$1"
  elif command -v ruby >/dev/null 2>&1; then
    ruby -ryaml -rjson -e 'puts JSON.generate(YAML.safe_load(File.read(ARGV[0])))' "$1"
  else
    echo "no YAML parser (python3 yaml or ruby)" >&2
    return 2
  fi
}

cat >"$TMP/check.py" <<'PY'
import json, sys

# Allowed keys, from schema.v2.json (2026-11-30). Only the levels this repo uses.
TOP = {"chat", "code_generation", "early_access", "enable_free_tier", "inheritance",
       "issue_enrichment", "knowledge_base", "language", "reviews", "tone_instructions"}
REVIEWS = {"abort_on_close", "allow_author_approval", "assess_linked_issues",
           "auto_apply_labels", "auto_approvals", "auto_assign_reviewers", "auto_review",
           "auto_title_instructions", "auto_title_placeholder", "changed_files_summary",
           "collapse_walkthrough", "commit_status", "disable_cache",
           "enable_prompt_for_ai_agents", "estimate_code_review_effort",
           "fail_commit_status", "finishing_touches", "high_level_summary",
           "high_level_summary_in_walkthrough", "high_level_summary_instructions",
           "high_level_summary_placeholder", "in_progress_fortune", "labeling_instructions",
           "merge_risk_instructions", "mutually_exclusive_groups", "path_filters",
           "path_instructions", "poem", "post_merge_actions", "pre_merge_checks", "profile",
           "related_issues", "related_prs", "request_changes_workflow", "review_details",
           "review_info", "review_progress", "review_status", "security_risk_instructions",
           "sequence_diagrams", "slop_detection", "suggested_labels", "suggested_reviewers",
           "suggested_reviewers_instructions", "tools"}
AUTO_REVIEW = {"auto_incremental_review", "auto_pause_after_reviewed_commits",
               "base_branches", "description_keyword", "drafts", "enabled",
               "ignore_title_keywords", "ignore_usernames", "labels"}
FINISHING = {"autofix", "custom", "docstrings", "fix_ci", "resolve_merge_conflict",
             "simplify", "unit_tests"}
PRE_MERGE = {"override_requested_reviewers_only", "docstrings", "title", "description",
             "issue_assessment", "custom_checks"}
PRE_MERGE_SUB = {"title": {"mode", "requirements"}, "description": {"mode"},
                 "issue_assessment": {"mode"}, "docstrings": {"mode", "threshold"}}
TOOLS = {"actionlint", "ast-grep", "biome", "blinter", "brakeman", "buf", "checkmake",
         "checkov", "circleci", "clang", "clippy", "cppcheck", "detekt", "dotenvLint",
         "emberTemplateLint", "eslint", "fbinfer", "flake8", "fortitudeLint",
         "github-checks", "gitleaks", "golangci-lint", "hadolint", "htmlhint",
         "languagetool", "luacheck", "markdownlint", "oasdiff", "opengrep", "osvScanner",
         "oxc", "phpcs", "phpmd", "phpstan", "pmd", "presidio", "prismaLint",
         "psscriptanalyzer", "pylint", "reactDoctor", "regal", "rubocop", "ruff", "semgrep",
         "shellcheck", "shopifyThemeCheck", "skillspector", "smartyLint", "sqlfluff",
         "squawk", "stylelint", "swiftlint", "tflint", "trivy", "trufflehog", "vale",
         "verilator", "yamllint", "zizmor"}

MUST_SKIP = ["asheshgoplani", "dependabot[bot]", "github-actions[bot]", "renovate[bot]"]

cfg = json.load(open(sys.argv[1]))
errs = []

def keys(obj, allowed, where):
    if not isinstance(obj, dict):
        errs.append(f"{where} is not a mapping")
        return {}
    for k in obj:
        if k not in allowed:
            errs.append(f"{where}.{k} is not a CodeRabbit key (it would be ignored)")
    return obj

def dig(obj, *path, default=None):
    for p in path:
        if not isinstance(obj, dict) or p not in obj:
            return default
        obj = obj[p]
    return obj

keys(cfg, TOP, "")
r = keys(cfg.get("reviews", {}), REVIEWS, "reviews")
keys(r.get("auto_review", {}), AUTO_REVIEW, "reviews.auto_review")
keys(r.get("finishing_touches", {}), FINISHING, "reviews.finishing_touches")
pm = keys(r.get("pre_merge_checks", {}), PRE_MERGE, "reviews.pre_merge_checks")
for name, allowed in PRE_MERGE_SUB.items():
    if name in pm:
        keys(pm[name], allowed, f"reviews.pre_merge_checks.{name}")
keys(r.get("tools", {}), TOOLS, "reviews.tools")

skip = dig(cfg, "reviews", "auto_review", "ignore_usernames", default=[]) or []
for u in MUST_SKIP:
    if u not in skip:
        errs.append(f"reviews.auto_review.ignore_usernames does not skip {u}")
if dig(cfg, "reviews", "auto_review", "enabled", default=True) is not True:
    errs.append("reviews.auto_review.enabled is off: outside PRs would not be reviewed")

# Schema defaults: high_level_summary true, in_walkthrough false, sequence_diagrams
# true, suggested_reviewers true, finishing_touches.unit_tests.enabled true. A
# missing key means the default, so each must be set explicitly.
want = [
    (("reviews", "high_level_summary"), True, False, "edits the PR body"),
    (("reviews", "high_level_summary_in_walkthrough"), False, True, "summary not in the walkthrough"),
    (("reviews", "sequence_diagrams"), True, False, "sequence diagrams on"),
    (("reviews", "suggested_reviewers"), True, False, "suggested reviewers on"),
    (("reviews", "finishing_touches", "unit_tests", "enabled"), True, False, "generated unit tests on"),
]
for path, default, value, why in want:
    got = dig(cfg, *path, default=default)
    if got is not value:
        errs.append(f"{'.'.join(path)} is {json.dumps(got)}, want {json.dumps(value)} ({why})")

for e in errs:
    print(e)
sys.exit(1 if errs else 0)
PY

# check <yaml file>: exit 0 when the config is valid and as asked, 1 otherwise.
check() {
  yaml2json "$1" >"$TMP/cfg.json" || return 2
  python3 -I "$TMP/check.py" "$TMP/cfg.json"
}

CONFIG="${CODERABBIT_CONFIG:-$ROOT/.coderabbit.yaml}"

# 1. Broken fixtures: the checker must reject each one.
good_fixture() {
  cat <<'YAML'
language: en
reviews:
  high_level_summary: false
  high_level_summary_in_walkthrough: true
  sequence_diagrams: false
  suggested_reviewers: false
  finishing_touches:
    unit_tests:
      enabled: false
  auto_review:
    enabled: true
    ignore_usernames: [asheshgoplani, "dependabot[bot]", "github-actions[bot]", "renovate[bot]"]
  tools:
    golangci-lint:
      enabled: true
YAML
}

good_fixture >"$TMP/good.yaml"
if out=$(check "$TMP/good.yaml"); then pass "fixture: a valid config passes"; else fail "fixture: a valid config was rejected: $out"; fi

expect_reject() { # <name> <sed expression> <message the checker must print>
  good_fixture | sed -e "$2" >"$TMP/bad.yaml"
  local out rc=0
  out=$(check "$TMP/bad.yaml") || rc=$?
  if [ "$rc" -eq 1 ] && grep -qF -- "$3" <<<"$out"; then
    pass "fixture: $1 is rejected"
  else
    fail "fixture: $1 was not rejected (rc=$rc): $out"
  fi
}

expect_reject "the old reviews.ignore_users key" \
  's/^  auto_review:/  ignore_users: [x]\n  auto_review:/' "reviews.ignore_users is not a CodeRabbit key"
expect_reject "a misspelled review key" \
  's/^  sequence_diagrams: false/  sequence_diagrams: false\n  estimated_code_review_effort: true/' \
  "reviews.estimated_code_review_effort is not a CodeRabbit key"
expect_reject "a tool that is not in the schema" \
  's/^    golangci-lint:/    gosec:\n      enabled: true\n    golangci-lint:/' "reviews.tools.gosec is not a CodeRabbit key"
expect_reject "owner PRs reviewed" 's/asheshgoplani, //' "does not skip asheshgoplani"
expect_reject "PR body edits" 's/high_level_summary: false/high_level_summary: true/' \
  "reviews.high_level_summary is true"
expect_reject "summary missing from the walkthrough" '/high_level_summary_in_walkthrough/d' \
  "reviews.high_level_summary_in_walkthrough is false"
expect_reject "sequence diagrams left at the default" '/sequence_diagrams/d' "reviews.sequence_diagrams is true"
expect_reject "suggested reviewers on" 's/suggested_reviewers: false/suggested_reviewers: true/' \
  "reviews.suggested_reviewers is true"
expect_reject "generated unit tests on" '/^      enabled: false/d' \
  "reviews.finishing_touches.unit_tests.enabled is true"
expect_reject "auto review off" 's/^    enabled: true/    enabled: false/' "reviews.auto_review.enabled is off"

# 2. The real config.
if out=$(check "$CONFIG"); then
  pass ".coderabbit.yaml: every key is a CodeRabbit key and the settings are as asked"
else
  fail ".coderabbit.yaml: $(printf '%s' "$out" | paste -sd ';' -)"
fi

if [ "$ERRORS" -gt 0 ]; then
  echo "$ERRORS check(s) failed" >&2
  exit 1
fi
echo "all checks passed"
