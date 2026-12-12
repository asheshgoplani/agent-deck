package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/printer"
	"go/scanner"
	"go/token"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Change is one changed file between base and head (git diff --name-status, renames off).
type Change struct {
	Status string // A, M, or D
	Path   string
}

// Target is a Go package and the top-level tests added or modified in it.
type Target struct {
	Pkg   string // e.g. ./internal/session
	Tests []string
}

// TestCounts summarizes go test -json results across N iterations of one top-level test.
type TestCounts struct {
	Pass    int
	Fail    int
	Skip    int
	NoBuild bool
}

// StressReport is the verdict of running every changed Go test under -race -count=N.
type StressReport struct {
	Lines []string
	OK    bool
}

// testFuncs returns the top-level TestXxx(t *testing.T) functions of a Go file,
// mapping name to its comment- and layout-insensitive token stream.
// TestMain is excluded because go test never runs it as a test case.
func testFuncs(src []byte) (map[string]string, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x_test.go", src, 0)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Body == nil || fn.Name.Name == "TestMain" || !isTestName(fn.Name.Name) || fn.Type.Params.NumFields() != 1 {
			continue
		}
		var b bytes.Buffer
		if err := printer.Fprint(&b, fset, fn.Body); err != nil {
			return nil, err
		}
		out[fn.Name.Name] = tokenString(b.Bytes())
	}
	return out, nil
}

func tokenString(src []byte) string {
	fset := token.NewFileSet()
	var s scanner.Scanner
	s.Init(fset.AddFile("", fset.Base(), len(src)), src, nil, 0)
	var b strings.Builder
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		if tok == token.SEMICOLON {
			lit = ";"
		}
		if lit != "" {
			b.WriteString(lit)
		} else {
			b.WriteString(tok.String())
		}
		b.WriteByte(0)
	}
	return b.String()
}

func isTestName(n string) bool {
	if !strings.HasPrefix(n, "Test") {
		return false
	}
	rest := n[len("Test"):]
	return rest == "" || !(rest[0] >= 'a' && rest[0] <= 'z')
}

// ignoredTestPath reports whether rel sits inside a directory or filename
// ignored by the Go toolchain (testdata, vendor, or any leading "." / "_"
// path segment).
func ignoredTestPath(rel string) bool {
	clean := path.Clean(strings.TrimPrefix(rel, "./"))
	for _, seg := range strings.Split(clean, "/") {
		if seg == "" || seg == "." {
			continue
		}
		if seg == "testdata" || seg == "vendor" || strings.HasPrefix(seg, ".") || strings.HasPrefix(seg, "_") {
			return true
		}
	}
	return false
}

// matchesBuildContext evaluates Go's filename GOOS/GOARCH suffixes and
// //go:build (plus legacy // +build) constraints against ctx using src in memory.
func matchesBuildContext(ctx build.Context, rel string, src []byte) (bool, error) {
	c := ctx
	c.JoinPath = path.Join
	c.OpenFile = func(string) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(src)), nil
	}
	return c.MatchFile(path.Dir(rel), path.Base(rel))
}

// ChangedTests returns per-package targets for every Go test function added or
// modified in changes that matches the race build used by StressChanged.
// Non-matching platform/tagged test files and ignored directories (testdata,
// vendor, leading "." or "_") are skipped. When a matching *_test.go file
// changed without changing any test body (e.g. a helper or table changed),
// every test in that file is included.
func ChangedTests(changes []Change, head func(string) ([]byte, error), base func(string) ([]byte, bool, error)) ([]Target, error) {
	ctx := build.Default
	ctx.BuildTags = append(ctx.BuildTags[:len(ctx.BuildTags):len(ctx.BuildTags)], "race")
	return ChangedTestsForContext(ctx, changes, head, base)
}

// ChangedTestsForContext is ChangedTests parameterized by a Go build.Context.
func ChangedTestsForContext(ctx build.Context, changes []Change, head func(string) ([]byte, error), base func(string) ([]byte, bool, error)) ([]Target, error) {
	byPkg := map[string]map[string]bool{}
	for _, c := range changes {
		if c.Status == "D" || !strings.HasSuffix(c.Path, "_test.go") || ignoredTestPath(c.Path) {
			continue
		}
		hsrc, err := head(c.Path)
		if err != nil {
			return nil, err
		}
		okBuild, err := matchesBuildContext(ctx, c.Path, hsrc)
		if err != nil {
			return nil, fmt.Errorf("build constraints %s: %w", c.Path, err)
		}
		if !okBuild {
			continue
		}
		hf, err := testFuncs(hsrc)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", c.Path, err)
		}
		bf := map[string]string{}
		if bsrc, ok, err := base(c.Path); err != nil {
			return nil, err
		} else if ok {
			if bf, err = testFuncs(bsrc); err != nil {
				bf = map[string]string{}
			}
		}
		var picked []string
		for name, body := range hf {
			if old, ok := bf[name]; !ok || old != body {
				picked = append(picked, name)
			}
		}
		if len(picked) == 0 {
			for name := range hf {
				picked = append(picked, name)
			}
		}
		pkg := "./" + path.Dir(c.Path)
		if path.Dir(c.Path) == "." {
			pkg = "."
		}
		if byPkg[pkg] == nil {
			byPkg[pkg] = map[string]bool{}
		}
		for _, n := range picked {
			byPkg[pkg][n] = true
		}
	}
	var out []Target
	for pkg, set := range byPkg {
		if len(set) == 0 {
			continue
		}
		t := Target{Pkg: pkg}
		for n := range set {
			t.Tests = append(t.Tests, n)
		}
		sort.Strings(t.Tests)
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Pkg < out[j].Pkg })
	return out, nil
}

// EvalRun reads `go test -json` output from a `-count=N` run and counts pass,
// fail, skip, and package build failures for each wanted top-level test.
// The second result includes package failures after all tests passed (e.g. TestMain).
func EvalRun(out []byte, tests []string, _ int) (map[string]TestCounts, bool) {
	res := map[string]TestCounts{}
	for _, t := range tests {
		res[t] = TestCounts{}
	}
	pkgFailed, anyTestEvent := false, false
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 1024*1024), 16*1024*1024)
	for sc.Scan() {
		var ev struct {
			Action string `json:"Action"`
			Test   string `json:"Test"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		if ev.Test == "" {
			if ev.Action == "fail" || ev.Action == "build-fail" {
				pkgFailed = true
			}
			continue
		}
		anyTestEvent = true
		top, _, _ := strings.Cut(ev.Test, "/")
		if _, want := res[top]; !want || top != ev.Test {
			continue
		}
		c := res[top]
		switch ev.Action {
		case "pass":
			c.Pass++
		case "fail":
			c.Fail++
		case "skip":
			c.Skip++
		}
		res[top] = c
	}
	if pkgFailed && !anyTestEvent {
		for _, t := range tests {
			c := res[t]
			c.NoBuild = true
			res[t] = c
		}
	}
	return res, pkgFailed
}

func runPattern(tests []string) string {
	return "^(" + strings.Join(tests, "|") + ")$"
}

// StressChanged runs each target package's changed tests with -race -count=N
// and zero retries. Any failing iteration or build failure fails the gate.
func StressChanged(targets []Target, count int, timeout string, run Runner) StressReport {
	var rep StressReport
	if count < 1 {
		count = 1
	}
	if timeout == "" {
		timeout = "10m"
	}
	failed, total, failedPkgs := 0, 0, 0
	for _, t := range targets {
		args := []string{"test", "-race", "-count=" + strconv.Itoa(count), "-timeout", timeout, "-json", "-run", runPattern(t.Tests), t.Pkg}
		out, err := run("go", args...)
		counts, pkgFailed := EvalRun(out, t.Tests, count)
		if pkgFailed || err != nil {
			failedPkgs++
			line := t.Pkg + ": package failed"
			if err != nil {
				line += ": " + err.Error()
			}
			rep.Lines = append(rep.Lines, line)
		}
		for _, name := range t.Tests {
			total++
			c := counts[name]
			switch {
			case c.NoBuild:
				failed++
				rep.Lines = append(rep.Lines, fmt.Sprintf("%s %s: no-build (package failed to build under -race)", t.Pkg, name))
			case c.Fail > 0:
				failed++
				rep.Lines = append(rep.Lines, fmt.Sprintf("%s %s: pass=%d fail=%d skip=%d/%d: flaky-or-failing", t.Pkg, name, c.Pass, c.Fail, c.Skip, count))
			case c.Pass+c.Skip < count:
				failed++
				rep.Lines = append(rep.Lines, fmt.Sprintf("%s %s: pass=%d skip=%d/%d (cmd err=%v): incomplete-run", t.Pkg, name, c.Pass, c.Skip, count, err))
			case c.Skip == count:
				rep.Lines = append(rep.Lines, fmt.Sprintf("%s %s: skip=%d/%d: skipped", t.Pkg, name, c.Skip, count))
			default:
				rep.Lines = append(rep.Lines, fmt.Sprintf("%s %s: pass=%d/%d: ok", t.Pkg, name, c.Pass, count))
			}
		}
	}
	if failed > 0 || failedPkgs > 0 {
		rep.Lines = append(rep.Lines, fmt.Sprintf("flake-gate-failed: %d of %d changed Go test(s) failed, %d package error(s) under -race -count=%d (zero retries)", failed, total, failedPkgs, count))
		return rep
	}
	rep.OK = true
	rep.Lines = append(rep.Lines, fmt.Sprintf("ok: %d changed Go test(s) passed %d/%d under -race (zero retries)", total, count, count))
	return rep
}

func parseNameStatus(out []byte) []Change {
	var cs []Change
	// With --no-renames -z each record is exactly status NUL path NUL.
	fields := strings.Split(string(out), "\x00")
	for len(fields) >= 2 {
		cs = append(cs, Change{Status: fields[0], Path: fields[1]})
		fields = fields[2:]
	}
	return cs
}

func stressRangeMode(run Runner, baseSHA string, count int, timeout string, stdout io.Writer) (bool, error) {
	headDir, err := os.Getwd()
	if err != nil {
		return false, err
	}
	out, err := run("git", "diff", "--name-status", "-z", "--no-renames", baseSHA+"...HEAD")
	if err != nil {
		return false, fmt.Errorf("git diff: %w", err)
	}
	changes := parseNameStatus(out)
	head := func(p string) ([]byte, error) { return os.ReadFile(filepath.Join(headDir, p)) }
	base := func(p string) ([]byte, bool, error) {
		b, err := run("git", "show", baseSHA+":"+p)
		if err != nil {
			return nil, false, nil
		}
		return b, true, nil
	}
	targets, err := ChangedTests(changes, head, base)
	if err != nil {
		return false, err
	}
	if len(targets) == 0 {
		fmt.Fprintln(stdout, "ok: no Go test functions added or changed; nothing to stress")
		return true, nil
	}
	rep := StressChanged(targets, count, timeout, run)
	for _, l := range rep.Lines {
		fmt.Fprintln(stdout, l)
	}
	return rep.OK, nil
}
