package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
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
		got := EvalRun([]byte(stream), []string{"TestFlaky", "TestSolid"}, 3)
		if got["TestFlaky"].Fail != 1 || got["TestFlaky"].Pass != 2 {
			t.Fatalf("TestFlaky = %+v, want pass=2 fail=1", got["TestFlaky"])
		}
		if got["TestSolid"].Pass != 3 || got["TestSolid"].Fail != 0 {
			t.Fatalf("TestSolid = %+v, want pass=3 fail=0", got["TestSolid"])
		}
	})

	t.Run("build fail with no test events marks no-build", func(t *testing.T) {
		stream := `{"Action":"build-fail","Package":"example.com/p"}` + "\n" + `{"Action":"fail","Package":"example.com/p"}` + "\n"
		got := EvalRun([]byte(stream), []string{"TestA"}, 3)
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
		got := EvalRun([]byte(stream), []string{"TestMacOnly"}, 3)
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
			return []byte("M\tREADME.md\n"), nil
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
