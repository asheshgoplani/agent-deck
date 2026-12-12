package scripts

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Mode 10 (our own process) defect-prevention gate:
//   1. Every workflow with both pull_request and push triggers must cover every
//      push.paths pattern in pull_request.paths (or omit pull_request.paths so
//      it runs on all PRs), except the explicitly dated post-tag advisory suites
//      (#2977). Prevents silent PR-skip / main-red drift (#383).
//   2. go-test.yml's push.paths and PR gochanges regex must cover both gate
//      workflows (fix-regression-gate.yml, flake-gate.yml) and every literal
//      file in push.paths must match gochanges.
//   3. Every gate checker under scripts/check-*/ must be protected by CODEOWNERS
//      and by scripts/maintainer/approve-fork-runs.sh BUILTIN_SENSITIVE_RE.

// narrowPRAdvisoryAllowlist lists workflows intentionally narrower on PRs than
// on push to main (post-tag CI queue, PR #2977, documented in
// .github/workflows/README.md). Each entry carries a dated reason.
var narrowPRAdvisoryAllowlist = map[string]string{
	"bench-fleet.yml":        "2026-10-31 #2977: advisory benchmark suite kept off PR critical path",
	"functional-check.yml":   "2026-10-31 #2977: advisory functional check kept off PR critical path",
	"govulncheck.yml":        "2026-10-31 #2977: dependency-only on PR; full scan on push to main and nightly",
	"release-snapshot.yml":   "2026-10-31 #2977: advisory GoReleaser snapshot kept off PR critical path",
	"structure-advisory.yml": "2026-10-31 #2977: advisory structure diff kept off PR critical path",
}

type wfOn struct {
	PullRequest *wfTrigger
	Push        *wfTrigger
}

type wfTrigger struct {
	Present bool
	Paths   []string
}

func parseWorkflowOn(data []byte) (wfOn, error) {
	var raw map[string]any
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return wfOn{}, err
	}
	onNode := raw["on"]
	if onNode == nil {
		onNode = raw["true"] // YAML 1.1 fallback if ever unquoted
	}
	var out wfOn
	m, ok := onNode.(map[string]any)
	if !ok {
		return out, nil
	}
	extract := func(key string) *wfTrigger {
		val, exists := m[key]
		if !exists {
			return nil
		}
		tr := &wfTrigger{Present: true}
		if sub, ok := val.(map[string]any); ok {
			if ps, ok := sub["paths"].([]any); ok {
				for _, p := range ps {
					if s, ok := p.(string); ok {
						tr.Paths = append(tr.Paths, s)
					}
				}
			}
		}
		return tr
	}
	out.PullRequest = extract("pull_request")
	out.Push = extract("push")
	return out, nil
}

func workflowPushPRParityProblems(wfDir string, allowlist map[string]string) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(wfDir, "*.yml"))
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	var problems []string
	for _, f := range files {
		name := filepath.Base(f)
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		on, err := parseWorkflowOn(data)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
		if on.PullRequest == nil || on.Push == nil {
			continue
		}
		// No pull_request.paths means it runs on every PR (always >= push.paths).
		if len(on.PullRequest.Paths) == 0 {
			continue
		}
		if reason, ok := allowlist[name]; ok && strings.TrimSpace(reason) != "" {
			continue
		}
		if len(on.Push.Paths) == 0 {
			problems = append(problems, fmt.Sprintf("%s: push has no paths filter (runs on all pushes) but pull_request restricts paths=%v", name, on.PullRequest.Paths))
			continue
		}
		prSet := map[string]bool{}
		for _, p := range on.PullRequest.Paths {
			prSet[p] = true
		}
		for _, pp := range on.Push.Paths {
			if !prSet[pp] {
				problems = append(problems, fmt.Sprintf("%s: push.paths includes %q but pull_request.paths does not", name, pp))
			}
		}
	}
	return problems, nil
}

func TestWorkflowPushPathsHavePRParity(t *testing.T) {
	problems, err := workflowPushPRParityProblems(filepath.Join("..", ".github", "workflows"), narrowPRAdvisoryAllowlist)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) > 0 {
		t.Fatalf("workflow push/pull_request path-filter drift (a PR can skip a check that turns main red):\n  %s",
			strings.Join(problems, "\n  "))
	}
}

func TestWorkflowPushPRParityCatchesDrift(t *testing.T) {
	dir := t.TempDir()
	bad := "name: bad\non:\n  pull_request:\n    paths:\n      - 'a.py'\n  push:\n    branches: [main]\n    paths:\n      - 'a.py'\n      - 'b.py'\njobs:\n  j:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo ok\n"
	good := "name: good\non:\n  pull_request:\n    paths:\n      - 'a.py'\n      - 'b.py'\n  push:\n    branches: [main]\n    paths:\n      - 'a.py'\n      - 'b.py'\njobs:\n  j:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo ok\n"
	if err := os.WriteFile(filepath.Join(dir, "bad.yml"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "good.yml"), []byte(good), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := workflowPushPRParityProblems(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !strings.Contains(got[0], `bad.yml: push.paths includes "b.py"`) {
		t.Fatalf("got problems %q, want 1 problem naming bad.yml and b.py", got)
	}
}

func TestGoTestWorkflow_CoversGateWorkflowsAndPushPaths(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", ".github", "workflows", "go-test.yml"))
	if err != nil {
		t.Fatal(err)
	}
	on, err := parseWorkflowOn(data)
	if err != nil {
		t.Fatal(err)
	}
	if on.Push == nil {
		t.Fatal("go-test.yml has no push trigger")
	}
	var wf struct {
		Jobs map[string]struct {
			Steps []struct {
				ID  string `yaml:"id"`
				Run string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatal(err)
	}
	var goRun string
	for _, s := range wf.Jobs["changes"].Steps {
		if s.ID == "gochanges" {
			goRun = s.Run
			break
		}
	}
	pat, err := extractCommsFilterRegex(goRun)
	if err != nil {
		t.Fatalf("gochanges regex: %v", err)
	}
	rx, err := regexp.Compile(pat)
	if err != nil {
		t.Fatalf("compile gochanges regex: %v", err)
	}

	if !strings.Contains(goRun, "--name-only -z") || !strings.Contains(goRun, "grep -z") {
		t.Error("gochanges must use NUL-delimited paths throughout")
	}
	for _, path := range []string{"docs/comms-test-matrix.md", ".github/workflows/other.yml", ".github/actions/check/run.sh", "tools/action.yaml", ".github/dependabot.yml"} {
		if !rx.MatchString(path) {
			t.Errorf("gochanges misses %q", path)
		}
	}

	// Every literal (non-glob) path in push.paths must also match gochanges on PRs.
	for _, pp := range on.Push.Paths {
		if strings.ContainsAny(pp, "*?[") {
			continue
		}
		if !rx.MatchString(pp) {
			t.Errorf("go-test.yml push.paths has %q, which does not match PR gochanges pattern %q", pp, pat)
		}
	}

	// Editing either gate workflow must trigger go-test.yml's workflow tests.
	for _, gateWF := range []string{".github/workflows/fix-regression-gate.yml", ".github/workflows/flake-gate.yml"} {
		if !rx.MatchString(gateWF) {
			t.Errorf("go-test.yml gochanges does not cover gate workflow %q", gateWF)
		}
		coveredOnPush := false
		for _, pp := range on.Push.Paths {
			if pp == gateWF || pp == ".github/workflows/**" {
				coveredOnPush = true
				break
			}
		}
		if !coveredOnPush {
			t.Errorf("go-test.yml push.paths does not cover gate workflow %q", gateWF)
		}
	}
}

func TestGateCheckersProtectedByCodeownersAndForkApproval(t *testing.T) {
	checkers, err := filepath.Glob(filepath.Join("..", "scripts", "check-*"))
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, p := range checkers {
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			dirs = append(dirs, filepath.Base(p))
		}
	}
	if len(dirs) == 0 {
		t.Fatal("expected at least one scripts/check-* directory")
	}
	codeowners, err := os.ReadFile(filepath.Join("..", "CODEOWNERS"))
	if err != nil {
		t.Fatal(err)
	}
	approve, err := os.ReadFile(filepath.Join("..", "scripts", "maintainer", "approve-fork-runs.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		coEntry := "scripts/" + d + "/"
		if !strings.Contains(string(codeowners), coEntry) {
			t.Errorf("CODEOWNERS does not explicitly protect %q", coEntry)
		}
		if !strings.Contains(string(approve), d) {
			t.Errorf("scripts/maintainer/approve-fork-runs.sh BUILTIN_SENSITIVE_RE does not protect %q", d)
		}
	}
}
