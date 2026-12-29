package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// The web daemon replaces itself after an update. Its control clients must
// have left tmux by then: the exec closes all their stdins at once, which can
// abort the tmux server and every session on it (#3783).
func TestRestartHeadless_ControlClientsLeaveBeforeTheExec(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	socket := fmt.Sprintf("rh%d", os.Getpid())
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("tmux", append([]string{"-L", socket}, args...)...).CombinedOutput()
		require.NoError(t, err, "tmux %v: %s", args, out)
		return strings.TrimSpace(string(out))
	}
	run("new-session", "-d", "-s", "a", "sleep 600")
	t.Cleanup(func() { _ = exec.Command("tmux", "-L", socket, "kill-session", "-t", "=a").Run() })
	for range 3 {
		cp, err := tmux.NewControlPipe("a", socket)
		require.NoError(t, err)
		t.Cleanup(cp.Close)
	}
	require.Len(t, strings.Fields(run("list-clients", "-F", "#{client_name}")), 3)

	exe, err := os.Executable()
	require.NoError(t, err)
	prev := headlessExecSelf
	t.Cleanup(func() { headlessExecSelf = prev })
	calls, atExec := 0, "not called"
	headlessExecSelf = func(string, []string) error {
		calls++
		atExec = run("list-clients", "-F", "#{client_name}")
		return errors.New("exec failed")
	}

	require.EqualError(t, restartHeadless(exe), "exec failed")
	assert.Equal(t, 1, calls)
	assert.Empty(t, atExec, "control clients still attached at the exec")

	// The exec failed and the daemon runs on: it may open pipes again.
	cp, err := tmux.NewControlPipe("a", socket)
	require.NoError(t, err)

	// A file that cannot be executed costs no pipe at all.
	require.Error(t, restartHeadless(t.TempDir()))
	assert.Equal(t, 1, calls)
	assert.True(t, cp.IsAlive())
	cp.Close()
}

// Every way out of a process that may hold control clients closes them first.
func TestControlClientsAreClosedOnEveryExit(t *testing.T) {
	const closeCall = "tmux.CloseControlClients()"
	fset := token.NewFileSet()
	parse := func(name string) *ast.File {
		f, err := parser.ParseFile(fset, name, nil, 0)
		require.NoError(t, err)
		return f
	}
	var signal, afterRun, webEnd, webRestart, exitCLIEnd bool
	ast.Inspect(parse("main.go"), func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.GoStmt:
			if src := nodeSource(t, fset, x); strings.Contains(src, "<-sigChan") {
				signal = strings.Contains(src, closeCall)
			}
		case *ast.BlockStmt:
			for i, st := range x.List {
				src := nodeSource(t, fset, st)
				if _, isAssign := st.(*ast.AssignStmt); !isAssign {
					continue
				}
				if strings.Contains(src, "p.Run)") {
					// Before anything that can return, exit or exec.
					for _, next := range x.List[i+1:] {
						if _, ok := next.(*ast.IfStmt); ok {
							break
						}
						afterRun = afterRun || strings.TrimSpace(nodeSource(t, fset, next)) == closeCall
					}
				}
				if src == "err := server.Start()" && i+1 < len(x.List) {
					webEnd = webEnd || nodeSource(t, fset, x.List[i+1]) == closeCall
				}
			}
		case *ast.KeyValueExpr:
			webRestart = webRestart || nodeSource(t, fset, x.Key)+nodeSource(t, fset, x.Value) == "RestartrestartHeadless"
		}
		return true
	})
	for _, d := range parse("telemetry_features.go").Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == "exitCLI" {
			l := fd.Body.List
			exitCLIEnd = nodeSource(t, fset, l[len(l)-2]) == closeCall
		}
	}
	assert.True(t, signal, "signal handler")
	assert.True(t, afterRun, "after p.Run")
	assert.True(t, webEnd, "web --no-tui after server.Start")
	assert.True(t, webRestart, "web --no-tui self-restart")
	assert.True(t, exitCLIEnd, "exitCLI")
}
