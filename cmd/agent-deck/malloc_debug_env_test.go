package main

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"runtime"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/childenv"
	"github.com/asheshgoplani/agent-deck/internal/forkstderr"
)

// Issue #3412: most of agent-deck's children (every tmux poll, the tmux
// server and so every pane) inherit the process environment as is
// (exec.Cmd.Env == nil), so the MallocStackLogging* variables must be removed
// from the process environment at startup.
//
// t.Setenv records each variable's value from before the test (or that it
// was unset) and puts exactly that back in cleanup, whatever the scrub did in
// between, so the test leaves the process environment as it found it.
func TestStartupScrubMallocStackLoggingEnv_UnsetsProcessEnv(t *testing.T) {
	vars := []string{
		"MallocStackLogging",
		"MallocStackLoggingNoCompact",
		"MallocStackLoggingDirectory",
		"MallocStackLoggingLite",
	}
	for _, v := range vars {
		t.Setenv(v, "1")
	}
	t.Setenv("MallocNanoZone", "0")
	t.Setenv("PATH_KEEP_3412", "yes")

	childenv.ScrubMallocStackLoggingEnv()

	for _, v := range vars {
		_, ok := os.LookupEnv(v)
		assert.False(t, ok, "%s still set after ScrubMallocStackLoggingEnv", v)
	}
	assert.Equal(t, "0", os.Getenv("MallocNanoZone"))
	assert.Equal(t, "yes", os.Getenv("PATH_KEEP_3412"))
}

// Issue #3412: the helpers above only help if main uses them. The checks
// look only at main's top-level statements, which run unconditionally and in
// source order (main's body has no labels or gotos), so source order there is
// execution order:
//   - prepareForkChildStderr is a top-level call before the first statement
//     that starts a goroutine (it reassigns os.Stderr);
//   - childenv.ScrubMallocStackLoggingEnv is a top-level call before the
//     first config load (configurePermissionWarnings);
//   - Bubble Tea's Run is only ever called through
//     runWithForkChildStderrDiverted, whose lifecycle the tests below cover,
//     and that call is a top-level statement before reportTUIRunError.
func TestMainWiresMallocStackLoggingGuards(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "main.go", nil, 0)
	require.NoError(t, err)
	var mainFn *ast.FuncDecl
	for _, d := range file.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Name.Name == "main" {
			mainFn = fd
		}
	}
	require.NotNil(t, mainFn, "main() not found")

	callName := func(c *ast.CallExpr) string {
		switch f := c.Fun.(type) {
		case *ast.Ident:
			return f.Name
		case *ast.SelectorExpr:
			if x, ok := f.X.(*ast.Ident); ok {
				return x.Name + "." + f.Sel.Name
			}
		}
		return ""
	}
	// stmtCalls reports whether stmt contains a call to name anywhere.
	stmtCalls := func(stmt ast.Stmt, name string) bool {
		found := false
		ast.Inspect(stmt, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok && callName(c) == name {
				found = true
			}
			return !found
		})
		return found
	}
	startsGoroutine := func(stmt ast.Stmt) bool {
		found := false
		ast.Inspect(stmt, func(n ast.Node) bool {
			switch n.(type) {
			case *ast.GoStmt:
				found = true
			case *ast.FuncLit:
				return false // a closure's body runs later, if at all
			}
			return !found
		})
		return found
	}
	// topLevelCall is the index of the top-level statement that is exactly
	// a call to name (an expression statement, or an assignment whose right
	// side is that call), or -1.
	topLevelCall := func(name string) int {
		for i, stmt := range mainFn.Body.List {
			var expr ast.Expr
			switch s := stmt.(type) {
			case *ast.ExprStmt:
				expr = s.X
			case *ast.AssignStmt:
				if len(s.Rhs) == 1 {
					expr = s.Rhs[0]
				}
			}
			if c, ok := expr.(*ast.CallExpr); ok && callName(c) == name {
				return i
			}
		}
		return -1
	}
	firstTopLevel := func(pred func(ast.Stmt) bool) int {
		for i, stmt := range mainFn.Body.List {
			if pred(stmt) {
				return i
			}
		}
		return len(mainFn.Body.List)
	}

	prepare := topLevelCall("prepareForkChildStderr")
	require.GreaterOrEqual(t, prepare, 0, "main() must call prepareForkChildStderr as a top-level statement")
	assert.Less(t, prepare, firstTopLevel(startsGoroutine),
		"main() must call prepareForkChildStderr before it starts any goroutine")

	scrub := topLevelCall("childenv.ScrubMallocStackLoggingEnv")
	require.GreaterOrEqual(t, scrub, 0, "main() must call childenv.ScrubMallocStackLoggingEnv as a top-level statement")
	assert.Less(t, scrub, firstTopLevel(func(s ast.Stmt) bool { return stmtCalls(s, "configurePermissionWarnings") }),
		"main() must scrub MallocStackLogging* before the first config load")

	run := topLevelCall("runWithForkChildStderrDiverted")
	require.GreaterOrEqual(t, run, 0, "main() must run the TUI through runWithForkChildStderrDiverted as a top-level statement")
	runCall := mainFn.Body.List[run].(*ast.AssignStmt).Rhs[0].(*ast.CallExpr)
	require.Len(t, runCall.Args, 2)
	arg, ok := runCall.Args[1].(*ast.SelectorExpr)
	require.True(t, ok, "runWithForkChildStderrDiverted must be passed p.Run")
	assert.Equal(t, "p.Run", arg.X.(*ast.Ident).Name+"."+arg.Sel.Name)
	ast.Inspect(mainFn, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			assert.NotEqual(t, "p.Run", callName(c), "main() calls p.Run directly, outside runWithForkChildStderrDiverted")
		}
		return true
	})
	// The maintenance worker forks (#3412 review): it must start inside the
	// diverted window, i.e. only in the start func passed to
	// runWithForkChildStderrDiverted.
	assert.True(t, stmtCalls(&ast.ExprStmt{X: runCall.Args[0]}, "session.StartMaintenanceWorker"),
		"the maintenance worker must start in runWithForkChildStderrDiverted's start func")
	workerCalls := 0
	ast.Inspect(mainFn, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && callName(c) == "session.StartMaintenanceWorker" {
			workerCalls++
		}
		return true
	})
	assert.Equal(t, 1, workerCalls, "main() starts the maintenance worker outside the diverted window")
	// A failed restore must block the in-place restart.
	assert.Greater(t, firstTopLevel(func(s ast.Stmt) bool { return stmtCalls(s, "reportStderrRestoreError") }), run,
		"main() must report a failed fd 2 restore after the TUI run")
	assert.Less(t, run, firstTopLevel(func(s ast.Stmt) bool { return stmtCalls(s, "reportTUIRunError") }),
		"main() must run (and so restore fd 2) before it reports a run error")
}

// fakeDivert replaces divertStderrForTUI for one test and records whether
// fd 2 is diverted. restoreErr is what restore returns.
func fakeDivert(t *testing.T, restoreErr error) *bool {
	t.Helper()
	diverted := new(bool)
	orig := divertStderrForTUI
	divertStderrForTUI = func() func() error {
		*diverted = true
		return func() error { *diverted = false; return restoreErr }
	}
	t.Cleanup(func() { divertStderrForTUI = orig })
	return diverted
}

func TestRunWithForkChildStderrDiverted_DivertsDuringRunAndRestoresAfter(t *testing.T) {
	diverted := fakeDivert(t, nil)
	runErr := errors.New("tui failed")
	var duringStart, duringRun bool
	_, err, restoreErr := runWithForkChildStderrDiverted(func() {
		duringStart = *diverted
	}, func() (tea.Model, error) {
		duringRun = *diverted
		return nil, runErr
	})
	assert.ErrorIs(t, err, runErr, "the run error must reach the caller")
	assert.NoError(t, restoreErr)
	assert.True(t, duringStart, "fd 2 was not diverted while the background workers started")
	assert.True(t, duringRun, "fd 2 was not diverted while the TUI ran")
	assert.False(t, *diverted, "fd 2 not restored after the TUI returned an error")
}

// #3412 review: a failed restore must reach the caller, which then reports
// it and must not restart in place.
func TestRunWithForkChildStderrDiverted_ReturnsRestoreError(t *testing.T) {
	failed := errors.New("restoring fd 2 to the original stderr: bad file descriptor")
	fakeDivert(t, failed)
	_, err, restoreErr := runWithForkChildStderrDiverted(func() {}, func() (tea.Model, error) { return nil, nil })
	assert.NoError(t, err)
	assert.ErrorIs(t, restoreErr, failed, "the restore error was dropped")

	var out bytes.Buffer
	assert.True(t, reportStderrRestoreError(&out, restoreErr))
	assert.Contains(t, out.String(), "bad file descriptor")
	out.Reset()
	assert.False(t, reportStderrRestoreError(&out, nil))
	assert.Empty(t, out.String())
}

func TestRunWithForkChildStderrDiverted_RestoresOnPanic(t *testing.T) {
	diverted := fakeDivert(t, nil)
	assert.Panics(t, func() {
		_, _, _ = runWithForkChildStderrDiverted(func() {}, func() (tea.Model, error) { panic("tui panic") })
	})
	assert.False(t, *diverted, "fd 2 left diverted after the TUI panicked")
}

func TestRunWithForkChildStderrDiverted_RestoresOnGoexit(t *testing.T) {
	diverted := fakeDivert(t, nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _, _ = runWithForkChildStderrDiverted(func() {}, func() (tea.Model, error) {
			runtime.Goexit()
			return nil, nil
		})
	}()
	<-done
	assert.False(t, *diverted, "fd 2 left diverted after runtime.Goexit in the TUI")
}

// #3412 review: when the stderr duplicate cannot be made, the guard is off
// for the run; that must be said on stderr, not dropped.
func TestPrepareForkChildStderr_ReportsFailure(t *testing.T) {
	origGuarded, origPrepare := forkChildStderrGuarded, prepareStderrDuplicate
	t.Cleanup(func() { forkChildStderrGuarded, prepareStderrDuplicate = origGuarded, origPrepare })
	forkChildStderrGuarded = true
	prepareStderrDuplicate = func() error { return errors.New("duplicating stderr: too many open files") }

	var out bytes.Buffer
	prepareForkChildStderr(&out)
	assert.Contains(t, out.String(), "too many open files")
	assert.Contains(t, out.String(), "MallocStackLogging")

	out.Reset()
	prepareStderrDuplicate = func() error { return nil }
	prepareForkChildStderr(&out)
	assert.Empty(t, out.String(), "a successful prepare must print nothing")
}

// #3412 review: a failed divert (fd or crash-output setup, or a failed sink
// close) leaves fd 2 on the terminal; that must be said once on stderr, not
// dropped. ErrNotPrepared stays quiet: not a terminal, or prepare warned.
func TestDivertForkChildStderr_ReportsFailureOnce(t *testing.T) {
	var out bytes.Buffer
	restoreCalled := false
	restore := divertForkChildStderr(&out, func() (func() error, error) {
		return func() error { restoreCalled = true; return nil },
			errors.New("opening /dev/null for fd 2: too many open files")
	})
	require.NotNil(t, restore)
	assert.NoError(t, restore())
	assert.True(t, restoreCalled, "the restore func from a failed divert must still be returned")
	assert.Equal(t, 1, strings.Count(out.String(), "too many open files"), "the failure must be reported exactly once")
	assert.Contains(t, out.String(), "MallocStackLogging")

	out.Reset()
	restore = divertForkChildStderr(&out, func() (func() error, error) {
		return func() error { return nil }, forkstderr.ErrNotPrepared
	})
	assert.NoError(t, restore())
	assert.Empty(t, out.String(), "ErrNotPrepared must not warn again")

	out.Reset()
	restore = divertForkChildStderr(&out, func() (func() error, error) {
		return func() error { return nil }, nil
	})
	assert.NoError(t, restore())
	assert.Empty(t, out.String(), "a successful divert must print nothing")
}
