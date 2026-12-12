package main

import (
	"bytes"
	"fmt"
	"go/build"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestChangedTests_PicksAddedAndModifiedIgnoresLayoutAndTestMain(t *testing.T) {
	baseSrc := `package demo

import "testing"

func TestMain(m *testing.M) {}

func TestUnchanged(t *testing.T) {
	if 1 != 1 {
		t.Fatal("x")
	}
}

func TestModified(t *testing.T) {
	if 1 != 1 {
		t.Fatal("old")
	}
}
`
	headSrc := `package demo

import "testing"

// comment-only edit to TestMain and TestUnchanged must not trigger stress
func TestMain(m *testing.M) {
	// comment
}

func TestUnchanged(t *testing.T) {
	// comment
	if 1 != 1 { t.Fatal("x") }
}

func TestModified(t *testing.T) {
	if 1 != 2 {
		t.Fatal("new")
	}
}

func TestAdded(t *testing.T) {}
`
	helperBase := `package h
import "testing"
func helper() int { return 1 }
func TestUsesHelper(t *testing.T) { _ = helper() }
`
	helperHead := `package h
import "testing"
func helper() int { return 2 }
func TestUsesHelper(t *testing.T) { _ = helper() }
`
	headFiles := map[string]string{
		"internal/demo/a_test.go": headSrc,
		"internal/h/h_test.go":    helperHead,
	}
	baseFiles := map[string]string{
		"internal/demo/a_test.go": baseSrc,
		"internal/h/h_test.go":    helperBase,
	}
	changes := []Change{
		{Status: "M", Path: "internal/demo/a_test.go"},
		{Status: "M", Path: "internal/h/h_test.go"},
		{Status: "D", Path: "internal/deleted/d_test.go"},
		{Status: "M", Path: "internal/demo/prod.go"},
	}
	got, err := ChangedTests(changes,
		func(p string) ([]byte, error) { return []byte(headFiles[p]), nil },
		func(p string) ([]byte, bool, error) {
			s, ok := baseFiles[p]
			return []byte(s), ok, nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	want := []Target{
		{Pkg: "./internal/demo", Tests: []string{"TestAdded", "TestModified"}},
		{Pkg: "./internal/h", Tests: []string{"TestUsesHelper"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func TestEvalRun_CountsIterationsFlakesSkipsAndBuildFail(t *testing.T) {
	t.Run("one fail out of three marks flaky", func(t *testing.T) {
		stream := strings.Join([]string{
			`{"Action":"pass","Test":"TestFlaky"}`,
			`{"Action":"fail","Test":"TestFlaky"}`,
			`{"Action":"pass","Test":"TestFlaky"}`,
			`{"Action":"pass","Test":"TestSolid"}`,
			`{"Action":"pass","Test":"TestSolid"}`,
			`{"Action":"pass","Test":"TestSolid"}`,
		}, "\n")
		got, _ := EvalRun([]byte(stream), []string{"TestFlaky", "TestSolid"}, 3)
		if got["TestFlaky"].Fail != 1 || got["TestFlaky"].Pass != 2 {
			t.Fatalf("TestFlaky = %+v, want pass=2 fail=1", got["TestFlaky"])
		}
		if got["TestSolid"].Pass != 3 || got["TestSolid"].Fail != 0 {
			t.Fatalf("TestSolid = %+v, want pass=3 fail=0", got["TestSolid"])
		}
	})

	t.Run("build fail with no test events marks no-build", func(t *testing.T) {
		stream := `{"Action":"build-fail","Package":"example.com/p"}` + "\n" + `{"Action":"fail","Package":"example.com/p"}` + "\n"
		got, _ := EvalRun([]byte(stream), []string{"TestA"}, 3)
		if !got["TestA"].NoBuild {
			t.Fatalf("TestA = %+v, want NoBuild=true", got["TestA"])
		}
	})

	t.Run("skips counted without failure", func(t *testing.T) {
		stream := strings.Join([]string{
			`{"Action":"skip","Test":"TestMacOnly"}`,
			`{"Action":"skip","Test":"TestMacOnly"}`,
			`{"Action":"skip","Test":"TestMacOnly"}`,
		}, "\n")
		got, _ := EvalRun([]byte(stream), []string{"TestMacOnly"}, 3)
		if got["TestMacOnly"].Skip != 3 || got["TestMacOnly"].Fail != 0 {
			t.Fatalf("TestMacOnly = %+v, want skip=3 fail=0", got["TestMacOnly"])
		}
	})
}

func TestStressChanged_FailsOnAnyFlakyIterationAndPassesAllGreen(t *testing.T) {
	targets := []Target{{Pkg: "./internal/x", Tests: []string{"TestA", "TestB"}}}

	t.Run("all pass 3/3 succeeds", func(t *testing.T) {
		var gotArgs []string
		rep := StressChanged(targets, 3, "10m", func(name string, args ...string) ([]byte, error) {
			gotArgs = append([]string{name}, args...)
			out := strings.Join([]string{
				`{"Action":"pass","Test":"TestA"}`,
				`{"Action":"pass","Test":"TestA"}`,
				`{"Action":"pass","Test":"TestA"}`,
				`{"Action":"pass","Test":"TestB"}`,
				`{"Action":"pass","Test":"TestB"}`,
				`{"Action":"pass","Test":"TestB"}`,
			}, "\n")
			return []byte(out), nil
		})
		if !rep.OK {
			t.Fatalf("expected OK=true, lines=%v", rep.Lines)
		}
		joined := strings.Join(gotArgs, " ")
		if !strings.Contains(joined, "-race") || !strings.Contains(joined, "-count=3") {
			t.Fatalf("expected -race and -count=3 in command %q", joined)
		}
	})

	t.Run("one failure out of three fails gate", func(t *testing.T) {
		rep := StressChanged(targets, 3, "10m", func(name string, args ...string) ([]byte, error) {
			out := strings.Join([]string{
				`{"Action":"pass","Test":"TestA"}`,
				`{"Action":"fail","Test":"TestA"}`,
				`{"Action":"pass","Test":"TestA"}`,
				`{"Action":"pass","Test":"TestB"}`,
				`{"Action":"pass","Test":"TestB"}`,
				`{"Action":"pass","Test":"TestB"}`,
			}, "\n")
			return []byte(out), fmt.Errorf("exit status 1")
		})
		if rep.OK {
			t.Fatalf("expected OK=false when TestA flaked 1/3, lines=%v", rep.Lines)
		}
		joined := strings.Join(rep.Lines, "\n")
		if !strings.Contains(joined, "flaky-or-failing") {
			t.Fatalf("expected flaky-or-failing line, got %v", rep.Lines)
		}
		if !strings.Contains(joined, "flake-gate-failed:") {
			t.Fatalf("expected flake-gate-failed summary line, got %v", rep.Lines)
		}
	})

	t.Run("build error fails gate", func(t *testing.T) {
		rep := StressChanged(targets, 3, "10m", func(name string, args ...string) ([]byte, error) {
			return []byte(`{"Action":"build-fail"}`), fmt.Errorf("exit status 2")
		})
		if rep.OK {
			t.Fatalf("expected OK=false on build failure, lines=%v", rep.Lines)
		}
	})
}

func TestExemptLabel_OnlyAdminOrMaintainSkipsGate(t *testing.T) {
	cases := []struct {
		name     string
		perm     string
		wantRun  string
		wantText string
	}{
		{"admin exempts", "admin", "no", "exempt: flake-gate-exempt added by alice (admin)"},
		{"maintain exempts", "maintain", "no", "exempt: flake-gate-exempt added by alice (maintain)"},
		{"triage ignored", "triage", "yes", "flake-gate-exempt ignored: added by alice (triage)"},
		{"write ignored", "write", "yes", "flake-gate-exempt ignored: added by alice (write)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runOut := filepath.Join(t.TempDir(), "run.txt")
			var buf bytes.Buffer
			code := run([]string{"--pr", "42", "--repo", "o/r", "--exempt-label", "flake-gate-exempt", "--run-out", runOut}, &buf, func(name string, args ...string) ([]byte, error) {
				joined := strings.Join(args, " ")
				switch {
				case strings.Contains(joined, "pr view"):
					return []byte(`{"labels":[{"name":"flake-gate-exempt"}]}`), nil
				case strings.Contains(joined, "/events"):
					return []byte("alice\n"), nil
				case strings.Contains(joined, "/permission"):
					return []byte(tc.perm + "\n"), nil
				default:
					return nil, fmt.Errorf("unexpected call: %s %s", name, joined)
				}
			})
			if code != 0 {
				t.Fatalf("code=%d want 0; out=%s", code, buf.String())
			}
			if !strings.Contains(buf.String(), tc.wantText) {
				t.Fatalf("output %q does not contain %q", buf.String(), tc.wantText)
			}
			b, err := os.ReadFile(runOut)
			if err != nil {
				t.Fatal(err)
			}
			if strings.TrimSpace(string(b)) != tc.wantRun {
				t.Fatalf("run-out = %q, want %q", strings.TrimSpace(string(b)), tc.wantRun)
			}
		})
	}
}

func TestAssumeRun_NeverCallsGH(t *testing.T) {
	var buf bytes.Buffer
	code := run([]string{"--range", "base..HEAD", "--assume-run", "--count", "3"}, &buf, func(name string, args ...string) ([]byte, error) {
		if name == "gh" {
			t.Fatalf("--assume-run must never call gh: %v", args)
		}
		if name == "git" && len(args) > 0 && args[0] == "diff" {
			return []byte("M\x00README.md\x00"), nil
		}
		return nil, fmt.Errorf("unexpected call: %s %v", name, args)
	})
	if code != 0 {
		t.Fatalf("code=%d want 0; out=%s", code, buf.String())
	}
	if !strings.Contains(buf.String(), "ok: no Go test functions added or changed") {
		t.Fatalf("unexpected output: %s", buf.String())
	}
}

func TestChangedTests_HonorsBuildConstraintsPlatformSuffixesAndIgnoredDirs(t *testing.T) {
	files := map[string]string{
		"internal/procfd/procfd_darwin_test.go": `package procfd
import "testing"
func TestDarwinOnly(t *testing.T) {}
`,
		"internal/win/only_windows_test.go": `package win
import "testing"
func TestWindowsOnly(t *testing.T) {}
`,
		"tests/capability/groups_test.go": `//go:build capability

package capability
import "testing"
func TestCapabilityTagged(t *testing.T) {}
`,
		"internal/legacy/oldtag_test.go": `// +build integration

package legacy
import "testing"
func TestLegacyTag(t *testing.T) {}
`,
		"internal/x/testdata/fixture_test.go": `package x
import "testing"
func TestInTestdata(t *testing.T) {}
`,
		"internal/_scratch/tmp_test.go": `package scratch
import "testing"
func TestInUnderscoreDir(t *testing.T) {}
`,
		".hidden/h_test.go": `package hidden
import "testing"
func TestInHiddenDir(t *testing.T) {}
`,
		"internal/real/plain_test.go": `package real
import "testing"
func TestPlainMatches(t *testing.T) {}
`,
		"internal/real/explicit_linux_test.go": `//go:build linux

package real
import "testing"
func TestLinuxMatches(t *testing.T) {}
`,
	}
	var changes []Change
	for p := range files {
		changes = append(changes, Change{Status: "A", Path: p})
	}
	linuxCtx := build.Default
	linuxCtx.GOOS = "linux"
	linuxCtx.GOARCH = "amd64"
	linuxCtx.BuildTags = nil
	got, err := ChangedTestsForContext(linuxCtx, changes,
		func(p string) ([]byte, error) { return []byte(files[p]), nil },
		func(string) ([]byte, bool, error) { return nil, false, nil },
	)
	if err != nil {
		t.Fatal(err)
	}
	want := []Target{
		{Pkg: "./internal/real", Tests: []string{"TestLinuxMatches", "TestPlainMatches"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v (non-matching platform/tagged/ignored test files must be skipped)", got, want)
	}
}

func TestChangedTests_SkipsRealRepoDarwinAndTaggedTestFiles(t *testing.T) {
	repoRoot := filepath.Clean("../..")
	realFiles := []string{"tests/capability/groups_test.go"}
	if runtime.GOOS != "darwin" {
		realFiles = append(realFiles, "internal/procfd/procfd_darwin_test.go")
	}
	var changes []Change
	for _, rel := range realFiles {
		if _, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("expected real repo file %s: %v", rel, err)
		}
		changes = append(changes, Change{Status: "M", Path: rel})
	}
	got, err := ChangedTests(changes,
		func(p string) ([]byte, error) { return os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(p))) },
		func(string) ([]byte, bool, error) { return nil, false, nil },
	)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("expected 0 targets on Linux for darwin/tagged repo files, got %#v", got)
	}
}

func TestStressChanged_PackageFailureAfterPasses(t *testing.T) {
	passes := strings.Repeat(`{"Action":"pass","Test":"TestOne"}`+"\n", 3)
	for _, tc := range []struct {
		name, event string
		err         error
	}{
		{"package", `{"Action":"fail","Package":"example.com/x"}`, nil},
		{"runner", "", fmt.Errorf("exit status 1")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rep := StressChanged([]Target{{Pkg: "./x", Tests: []string{"TestOne"}}}, 3, "30m", func(string, ...string) ([]byte, error) {
				return []byte(passes + tc.event), tc.err
			})
			lines := strings.Join(rep.Lines, "\n")
			if rep.OK || !strings.Contains(lines, "./x: package failed") || (tc.err != nil && !strings.Contains(lines, tc.err.Error())) {
				t.Fatalf("want package failure with diagnostics, got %v", rep)
			}
		})
	}
}

func TestChangedTests_SelectsRaceBuild(t *testing.T) {
	files := map[string]string{
		"x/a_test.go": "//go:build race\n\npackage x\nfunc TestRace(t *testing.T){}",
		"x/b_test.go": "//go:build !race\n\npackage x\nfunc TestPlain(t *testing.T){}",
	}
	got, err := ChangedTests([]Change{{"A", "x/a_test.go"}, {"A", "x/b_test.go"}},
		func(p string) ([]byte, error) { return []byte(files[p]), nil },
		func(string) ([]byte, bool, error) { return nil, false, nil })
	want := []Target{{Pkg: "./x", Tests: []string{"TestRace"}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("want %v, got %v, err %v", want, got, err)
	}
}

func TestStressRange_NonASCIIPath(t *testing.T) {
	t.Chdir(t.TempDir())
	const path = "café_test.go"
	if err := os.WriteFile(path, []byte("package x\nfunc TestCafe(t *testing.T){}"), 0600); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	ok, err := stressRangeMode(func(name string, args ...string) ([]byte, error) {
		switch name + " " + args[0] {
		case "git diff":
			if strings.Contains(" "+strings.Join(args, " ")+" ", " -z ") {
				return []byte("M\x00README.md\x00A\x00" + path + "\x00"), nil
			}
			return []byte("M\tREADME.md\nA\t\"caf\\303\\251_test.go\"\n"), nil
		case "git show":
			return nil, fmt.Errorf("new file")
		case "go test":
			return []byte(`{"Action":"pass","Test":"TestCafe"}`), nil
		}
		return nil, fmt.Errorf("unexpected call %s %v", name, args)
	}, "base", 1, "30m", &output)
	if err != nil || !ok || !strings.Contains(output.String(), "TestCafe: pass=1/1") {
		t.Fatalf("missing changed test: %v, %s", err, output.String())
	}
}
