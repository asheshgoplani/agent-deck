package main

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/telemetry"
	"github.com/asheshgoplani/agent-deck/internal/update"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// useTempInstallLog points appendInstallLogLine at a file under t.TempDir.
func useTempInstallLog(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "logs", "auto-update.log")
	prev := installLogPath
	installLogPath = func() (string, error) { return path, nil }
	t.Cleanup(func() { installLogPath = prev })
	return path
}

func readInstallLog(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return strings.Split(strings.TrimRight(string(b), "\n"), "\n")
}

// Every install path writes one line naming the path that replaced the
// binary. A Mac CLI swapped at 00:27:35 on 2026-10-19 left no line in
// auto-update.log because only the launchd timer's output went there.
func TestRecordUpdateAttempt_WritesOneInstallLogLine(t *testing.T) {
	path := useTempInstallLog(t)

	require.NoError(t, recordUpdateAttempt("1.16.29", "1.16.30", telemetry.UpdateManual, "manual", func(*update.FlipRecorder) error { return nil }))
	boom := errors.New("download\nfailed")
	require.ErrorIs(t, recordUpdateAttempt("1.16.29", "1.16.30", telemetry.UpdateManual, "manual-version", func(*update.FlipRecorder) error { return boom }), boom)

	lines := readInstallLog(t, path)
	require.Len(t, lines, 2)
	assert.Contains(t, lines[0], " install 1.16.29 -> 1.16.30 ok source=manual pid=")
	assert.Contains(t, lines[1], " install 1.16.29 -> 1.16.30 failed: download failed source=manual-version pid=")

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

// The unattended path (timer, web daemon, TUI auto install, nudge) names
// its trigger.
func TestRunUnattendedUpdate_InstallLogNamesTrigger(t *testing.T) {
	for _, trigger := range []string{"timer", "web", "tui", "nudge"} {
		t.Run(trigger, func(t *testing.T) {
			path := useTempInstallLog(t)
			h := newUnattendedHarness(t, availableInfo())
			h.deps.trigger = trigger
			require.Equal(t, exitUpdateOK, runUnattendedUpdate(h.deps))

			lines := readInstallLog(t, path)
			require.Len(t, lines, 1)
			assert.Contains(t, lines[0], " install 1.16.5 -> 1.17.0 ok source="+trigger+" ")
		})
	}
}

func TestAppendInstallLogLine_Format(t *testing.T) {
	path := useTempInstallLog(t)
	t.Setenv("XPC_SERVICE_NAME", "com.example.agent")
	at := time.Date(2026, 10, 19, 0, 27, 35, 0, time.FixedZone("CEST", 2*3600))
	appendInstallLogLine(at, "1.16.29", "1.16.30", "web", nil)

	lines := readInstallLog(t, path)
	require.Len(t, lines, 1)
	assert.True(t, strings.HasPrefix(lines[0], "2026-10-19T00:27:35+02:00 install 1.16.29 -> 1.16.30 ok source=web pid="), lines[0])
	assert.True(t, strings.HasSuffix(lines[0], " service=com.example.agent"), lines[0])
}

// A failed append is reported, not dropped: writeInstallLogLine returns the
// write or close error (the caller logs it and never fails the install).
func TestWriteInstallLogLineReportsWriteFailure(t *testing.T) {
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("/dev/full not available")
	}
	err := writeInstallLogLine("/dev/full", "install 1.0.0 -> 1.0.1 ok source=test")
	assert.Error(t, err, "a write to a full device must be reported")
}

// A good append succeeds and writes exactly the line.
func TestWriteInstallLogLineAppends(t *testing.T) {
	path := filepath.Join(t.TempDir(), "auto-update.log")
	assert.NoError(t, writeInstallLogLine(path, "first"))
	assert.NoError(t, writeInstallLogLine(path, "second"))
	data, err := os.ReadFile(path)
	assert.NoError(t, err)
	assert.Equal(t, "first\nsecond\n", string(data))
}

// The install line names the path the new binary was renamed onto and is
// stamped with the flip time, so the update log says when and where a Mac
// CLI was replaced instead of leaving it to the binary's mtime. The flip is
// the one recorded on the recorder recordUpdateAttempt hands the install
// (update.PerformVerifiedUpdate records it right after the rename).
func TestRecordUpdateAttempt_InstallLogNamesFlipPathAndTime(t *testing.T) {
	path := useTempInstallLog(t)
	t.Setenv("XPC_SERVICE_NAME", "")
	flipAt := time.Date(2026, 11, 29, 3, 14, 15, 0, time.FixedZone("CET", 3600))

	require.NoError(t, recordUpdateAttempt("1.16.29", "1.16.30", telemetry.UpdateTimer, "timer", func(rec *update.FlipRecorder) error {
		rec.Record("/Users/me/.local/bin/agent-deck", flipAt)
		return nil
	}))

	lines := readInstallLog(t, path)
	require.Len(t, lines, 1)
	assert.True(t, strings.HasPrefix(lines[0], "2026-11-29T03:14:15+01:00 install 1.16.29 -> 1.16.30 ok source=timer pid="), lines[0])
	assert.True(t, strings.HasSuffix(lines[0], " path=/Users/me/.local/bin/agent-deck"), lines[0])
}

// A path with spaces (~/Library/Application Support/...) stays one field.
func TestRecordUpdateAttempt_QuotesPathWithSpaces(t *testing.T) {
	path := useTempInstallLog(t)
	t.Setenv("XPC_SERVICE_NAME", "")

	require.NoError(t, recordUpdateAttempt("1.0.0", "1.0.1", telemetry.UpdateManual, "manual", func(rec *update.FlipRecorder) error {
		rec.Record("/Users/me/Application Support/agent-deck", time.Now())
		return nil
	}))

	lines := readInstallLog(t, path)
	require.Len(t, lines, 1)
	assert.True(t, strings.HasSuffix(lines[0], ` path="/Users/me/Application Support/agent-deck"`), lines[0])
}

// An install that never flipped (failed, or a Homebrew upgrade) writes no
// path, and a flip recorded by an earlier attempt is not reused.
func TestRecordUpdateAttempt_NoFlipNoPath(t *testing.T) {
	path := useTempInstallLog(t)
	t.Setenv("XPC_SERVICE_NAME", "")
	require.NoError(t, recordUpdateAttempt("1.0.0", "1.0.1", telemetry.UpdateManual, "manual", func(rec *update.FlipRecorder) error {
		rec.Record("/stale/agent-deck", time.Now())
		return nil
	}))

	boom := errors.New("boom")
	require.ErrorIs(t, recordUpdateAttempt("1.0.0", "1.0.1", telemetry.UpdateManual, "manual", func(*update.FlipRecorder) error { return boom }), boom)

	lines := readInstallLog(t, path)
	require.Len(t, lines, 2)
	assert.NotContains(t, lines[1], "path=", lines[1])
}

// Round 2 (codex MAJOR): each attempt gets its own recorder, so a flip made
// by another attempt running at the same time is never in this attempt's
// line. A flips, then B runs its whole attempt before A returns.
func TestRecordUpdateAttempt_ConcurrentAttemptsLogTheirOwnPath(t *testing.T) {
	path := useTempInstallLog(t)
	t.Setenv("XPC_SERVICE_NAME", "")

	aInside, bDone := make(chan struct{}), make(chan struct{})
	errA := make(chan error, 1)
	go func() {
		errA <- recordUpdateAttempt("1.0.0", "1.0.1", telemetry.UpdateManual, "attempt-a", func(rec *update.FlipRecorder) error {
			rec.Record("/a/agent-deck", time.Now())
			close(aInside)
			select {
			case <-bDone:
			case <-time.After(5 * time.Second):
				return errors.New("attempt B never finished")
			}
			return nil
		})
	}()
	select {
	case <-aInside:
	case <-time.After(5 * time.Second):
		t.Fatal("attempt A never started")
	}
	require.NoError(t, recordUpdateAttempt("1.0.0", "1.0.1", telemetry.UpdateManual, "attempt-b", func(rec *update.FlipRecorder) error {
		rec.Record("/b/agent-deck", time.Now())
		return nil
	}))
	close(bDone)
	select {
	case err := <-errA:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("attempt A never returned")
	}

	lines := readInstallLog(t, path)
	require.Len(t, lines, 2)
	assert.Contains(t, lines[0], "source=attempt-b ", lines[0])
	assert.True(t, strings.HasSuffix(lines[0], " path=/b/agent-deck"), lines[0])
	assert.Contains(t, lines[1], "source=attempt-a ", lines[1])
	assert.True(t, strings.HasSuffix(lines[1], " path=/a/agent-deck"), lines[1])
}

// The unattended path hands its recorder to d.install, so the timer's line
// names the installed path too.
func TestRunUnattendedUpdate_InstallLogNamesFlipPath(t *testing.T) {
	path := useTempInstallLog(t)
	t.Setenv("XPC_SERVICE_NAME", "")
	h := newUnattendedHarness(t, availableInfo())
	h.deps.trigger = "timer"
	h.deps.install = func(_ string, rec *update.FlipRecorder) error {
		rec.Record("/Users/me/.local/bin/agent-deck", time.Now())
		return nil
	}
	require.Equal(t, exitUpdateOK, runUnattendedUpdate(h.deps))

	lines := readInstallLog(t, path)
	require.Len(t, lines, 1)
	assert.True(t, strings.HasSuffix(lines[0], " path=/Users/me/.local/bin/agent-deck"), lines[0])
}

// Every update.PerformVerifiedUpdate call in this package passes on the
// recorder of the install closure it runs in, so no install path logs its
// line without the flip path (passing nil, or a recorder of its own, would
// compile and silently drop path=).
func TestEveryInstallPathPassesItsFlipRecorder(t *testing.T) {
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	require.NoError(t, err)
	calls := 0
	var bad []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		require.NoError(t, err)
		var stack []ast.Node
		ast.Inspect(f, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			stack = append(stack, n)
			if !isPkgFuncCall(n, "update", "PerformVerifiedUpdate") && !isPkgFuncCall(n, "update", "PerformVerifiedUnattendedUpdate") {
				return true
			}
			calls++
			call := n.(*ast.CallExpr)
			pos := fset.Position(call.Pos()).String()
			if len(call.Args) != 4 {
				bad = append(bad, pos+": want 4 args")
				return true
			}
			arg, ok := call.Args[3].(*ast.Ident)
			if !ok || arg.Name != innermostFlipRecorderParam(stack) || arg.Name == "" {
				bad = append(bad, pos+": recorder is not the install closure's *update.FlipRecorder parameter")
			}
			return true
		})
	}
	assert.Equal(t, 4, calls, "PerformVerifiedUpdate call sites (startup prompt, update, update <version>, unattended)")
	assert.Empty(t, bad)
}

// innermostFlipRecorderParam names the *update.FlipRecorder parameter of the
// innermost func literal on stack, or "" when it has none.
func innermostFlipRecorderParam(stack []ast.Node) string {
	for i := len(stack) - 1; i >= 0; i-- {
		lit, ok := stack[i].(*ast.FuncLit)
		if !ok {
			continue
		}
		for _, field := range lit.Type.Params.List {
			star, ok := field.Type.(*ast.StarExpr)
			if !ok || !isSelector(star.X, "update", "FlipRecorder") || len(field.Names) != 1 {
				continue
			}
			return field.Names[0].Name
		}
		return ""
	}
	return ""
}

func isSelector(e ast.Expr, pkg, name string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != name {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg
}
