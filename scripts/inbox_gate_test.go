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

// Mode 5 (notify and inbox delivery) defect-prevention gate:
//   1. Every Test* reference in docs/comms-test-matrix.md names a live Go test.
//   2. Core Mode 5 regression contract tests stay present (cannot be silently
//      dropped or renamed without updating the gate).
//   3. .github/workflows/go-test.yml runs comms-matrix on PRs that touch
//      inbox/comms/notify production paths (not only the test rig), with
//      advisory: false, and full-test-suite gates on comms-matrix when it runs.

const commsMatrixDocPath = "docs/comms-test-matrix.md"

var backtickTestRef = regexp.MustCompile("`(Test[A-Za-z0-9_*]+)`")

// commsMatrixTestProblems checks that every backticked Test* token in
// docs/comms-test-matrix.md matches at least one live Go test function in
// repoRoot. Tokens ending in "*" match by prefix.
func commsMatrixTestProblems(repoRoot string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(repoRoot, commsMatrixDocPath))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", commsMatrixDocPath, err)
	}
	allTests, err := testFuncsInRepo(repoRoot)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var refs []string
	for _, m := range backtickTestRef.FindAllStringSubmatch(string(data), -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			refs = append(refs, m[1])
		}
	}
	sort.Strings(refs)
	if len(refs) == 0 {
		return []string{commsMatrixDocPath + ": found no Test* references"}, nil
	}
	var problems []string
	for _, ref := range refs {
		if strings.HasSuffix(ref, "*") {
			prefix := strings.TrimSuffix(ref, "*")
			matched := false
			for name := range allTests {
				if strings.HasPrefix(name, prefix) {
					matched = true
					break
				}
			}
			if !matched {
				problems = append(problems, fmt.Sprintf("%s: prefix %q matches no Go test in the module", commsMatrixDocPath, ref))
			}
			continue
		}
		if !allTests[ref] {
			problems = append(problems, fmt.Sprintf("%s: %s does not exist in any *_test.go", commsMatrixDocPath, ref))
		}
	}
	return problems, nil
}

func TestCommsTestMatrixNamesLiveTests(t *testing.T) {
	problems, err := commsMatrixTestProblems(filepath.Clean(".."))
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) > 0 {
		t.Fatalf("%s has stale test references; update the matrix or restore the test:\n  %s",
			commsMatrixDocPath, strings.Join(problems, "\n  "))
	}
}

func TestCommsMatrixRefCheckCatchesStale(t *testing.T) {
	pkg := "package x\n\nimport \"testing\"\n\nfunc TestCommsLive_A(t *testing.T) {}\nfunc TestCommsLive_B(t *testing.T) {}\n"
	cases := []struct {
		name string
		doc  string
		want []string
	}{
		{
			name: "live exact and prefix refs pass",
			doc:  "| cell | `TestCommsLive_A`, `TestCommsLive_*` |\n",
			want: nil,
		},
		{
			name: "missing exact ref caught",
			doc:  "| cell | `TestCommsGone` |\n",
			want: []string{"TestCommsGone does not exist"},
		},
		{
			name: "missing prefix ref caught",
			doc:  "| cell | `TestMissingPrefix_*` |\n",
			want: []string{"prefix \"TestMissingPrefix_*\" matches no Go test"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := writeFixture(t, map[string]string{
				"internal/x/x_test.go": pkg,
				commsMatrixDocPath:     tc.doc,
			})
			got, err := commsMatrixTestProblems(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %d problems %q, want %d matching %q", len(got), got, len(tc.want), tc.want)
			}
			for i, w := range tc.want {
				if !strings.Contains(got[i], w) {
					t.Errorf("problem %d = %q, want substring %q", i, got[i], w)
				}
			}
		})
	}
}

// TestMode5InboxContractTestsExist pins the regression tests covering each
// recurring Mode 5 (notify & inbox delivery) defect family so none can be
// dropped silently during a refactor.
func TestMode5InboxContractTestsExist(t *testing.T) {
	required := []struct {
		pkg  string
		test string
		why  string
	}{
		{"cmd/agent-deck", "TestInboxDrain_ResolutionMatrix", "drain target resolution (#2022/#2030/#2038)"},
		{"cmd/agent-deck", "TestConductorHeartbeatTickCommitSurvivesInboxDrainedBySend", "heartbeat state commit across inbox drain (#2944)"},
		{"internal/session", "TestCommsSpoolSameMillisecondReadsInWriteOrder", "same-ms spool ordering (#2823)"},
		{"internal/session", "TestCommsDeliver_AFailedFlagWriteDoesNotHideAnUrgentRecord", "pending flag write failure (#3070)"},
		{"internal/session", "TestCommsDeliver_AnOldEpochFlagIsScannedOnceThenHoldsTheFastPath", "old-epoch pending flag rewrite (#3075)"},
		{"internal/session", "TestIssue2853_StartAfterStopIgnoresPreviousSessionEnd", "intentional stop must not send urgent error (#2853)"},
		{"internal/session", "TestIssue2954_FreshStartBoot", "fresh launch boot must not send premature urgent idle (#2954)"},
		{"internal/session", "TestIssue3053_StopHookMessageHeading", "normal inbox delivery must not look like Stop hook error (#3053)"},
		{"internal/session", "TestIssue3053_StopHookReplyDeliveredOnce", "Stop hook reply delivered once (#3053)"},
		{"internal/session", "TestIssue3131_WakeParentsOptInGate", "parent wake opt-in gate (#3138)"},
	}
	repoRoot := filepath.Clean("..")
	cache := map[string]map[string]bool{}
	for _, r := range required {
		funcs, ok := cache[r.pkg]
		if !ok {
			var err error
			funcs, err = testFuncsInDir(filepath.Join(repoRoot, filepath.FromSlash(r.pkg)))
			if err != nil {
				t.Fatalf("scan %s: %v", r.pkg, err)
			}
			cache[r.pkg] = funcs
		}
		if !funcs[r.test] {
			t.Errorf("missing Mode 5 contract test %s %s (%s)", r.pkg, r.test, r.why)
		}
	}
}

// extractCommsFilterRegex extracts the grep -E pattern from the commschanges
// step in go-test.yml.
func extractCommsFilterRegex(runScript string) (string, error) {
	re := regexp.MustCompile(`grep\s+-[a-zA-Z]*E\s+'([^']+)'`)
	m := re.FindStringSubmatch(runScript)
	if len(m) < 2 {
		return "", fmt.Errorf("no grep -E '<pattern>' found in commschanges step")
	}
	return m[1], nil
}

func TestGoTestWorkflow_CommsMatrixEnforcesInboxPaths(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", ".github", "workflows", "go-test.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Uses  string         `yaml:"uses"`
			Needs any            `yaml:"needs"`
			With  map[string]any `yaml:"with"`
			Steps []struct {
				ID   string `yaml:"id"`
				Name string `yaml:"name"`
				Run  string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(data, &wf); err != nil {
		t.Fatal(err)
	}

	cm, ok := wf.Jobs["comms-matrix"]
	if !ok {
		t.Fatal("go-test.yml has no comms-matrix job")
	}
	if cm.Uses != "./.github/workflows/comms-matrix.yml" {
		t.Fatalf("comms-matrix uses %q, want ./.github/workflows/comms-matrix.yml", cm.Uses)
	}
	if adv, ok := cm.With["advisory"].(bool); !ok || adv {
		t.Fatalf("comms-matrix with.advisory = %v, want false (enforcing Mode 5 gate)", cm.With["advisory"])
	}

	changes, ok := wf.Jobs["changes"]
	if !ok {
		t.Fatal("go-test.yml has no changes job")
	}
	var commsRun string
	for _, s := range changes.Steps {
		if s.ID == "commschanges" {
			commsRun = s.Run
			break
		}
	}
	if commsRun == "" {
		t.Fatal("changes job has no commschanges step")
	}
	pat, err := extractCommsFilterRegex(commsRun)
	if err != nil {
		t.Fatal(err)
	}
	rx, err := regexp.Compile(pat)
	if err != nil {
		t.Fatalf("compile commschanges pattern %q: %v", pat, err)
	}

	mustMatch := []string{
		"tests/comms_matrix/runner.py",
		".github/workflows/comms-matrix.yml",
		"sandbox/Dockerfile",
		"internal/comms/ledger.go",
		"internal/comms/delivery.go",
		"internal/session/comms_deliver.go",
		"internal/session/comms_spool.go",
		"internal/session/inbox_stophook.go",
		"internal/session/inbox_nudge.go",
		"internal/session/idle_exit_notify.go",
		"internal/session/notify_heartbeat.go",
		"internal/session/unowned_inbox.go",
		"internal/session/recall_notify.go",
		"internal/session/transition_daemon.go",
		"internal/session/transition_notifier.go",
		"cmd/agent-deck/inbox_cmd.go",
		"cmd/agent-deck/notify_daemon_cmd.go",
		"cmd/agent-deck/conductor_notify_cmd.go",
		"cmd/agent-deck/remote_drain_cmd.go",
		"cmd/agent-deck/msg_cmd.go",
		"cmd/agent-deck/hook_handler.go",
		"internal/core/session_stop_drain_test.go",
		"docs/comms-test-matrix.md",
	}
	for _, p := range mustMatch {
		if !rx.MatchString(p) {
			t.Errorf("commschanges pattern %q does not match Mode 5 path %q", pat, p)
		}
	}

	mustNotMatch := []string{
		"README.md",
		"internal/ui/theme.go",
		"internal/web/server.go",
		"cmd/agent-deck/main.go",
	}
	for _, p := range mustNotMatch {
		if rx.MatchString(p) {
			t.Errorf("commschanges pattern %q unexpectedly matches unrelated path %q", pat, p)
		}
	}

	gate, ok := wf.Jobs["full-test-suite"]
	if !ok {
		t.Fatal("go-test.yml has no full-test-suite job")
	}
	hasNeed := false
	switch n := gate.Needs.(type) {
	case string:
		hasNeed = n == "comms-matrix"
	case []any:
		for _, item := range n {
			if s, ok := item.(string); ok && s == "comms-matrix" {
				hasNeed = true
			}
		}
	}
	if !hasNeed {
		t.Fatal("full-test-suite must depend on comms-matrix so a failing comms matrix fails the required PR gate")
	}
	checked := false
	for _, s := range gate.Steps {
		if strings.Contains(s.Run, "needs.comms-matrix.result") {
			checked = true
			break
		}
	}
	if !checked {
		t.Fatal("full-test-suite gate script must check needs.comms-matrix.result when comms changes ran")
	}
}
