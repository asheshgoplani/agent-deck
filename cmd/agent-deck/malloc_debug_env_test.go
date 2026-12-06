package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/asheshgoplani/agent-deck/internal/childenv"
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

// Issue #3412: the helpers above only help if main uses them. main() must
// scrub MallocStackLogging* before the first config load (nothing has forked
// yet), and must divert fork children's fd 2 around Bubble Tea's Run and
// restore it right after, before anything prints the run error or restarts
// in place.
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

	first := map[string]token.Pos{}
	ast.Inspect(mainFn, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		var name string
		switch f := c.Fun.(type) {
		case *ast.Ident:
			name = f.Name
		case *ast.SelectorExpr:
			if x, ok := f.X.(*ast.Ident); ok {
				name = x.Name + "." + f.Sel.Name
			}
		}
		if _, seen := first[name]; name != "" && !seen {
			first[name] = c.Pos()
		}
		return true
	})
	pos := func(name string) token.Pos {
		p, ok := first[name]
		require.True(t, ok, "main() does not call %s", name)
		return p
	}

	assert.Less(t, pos("childenv.ScrubMallocStackLoggingEnv"), pos("configurePermissionWarnings"),
		"main() must scrub MallocStackLogging* before the first config load")
	assert.Less(t, pos("divertForkChildStderr"), pos("p.Run"),
		"main() must divert fork children's fd 2 before Bubble Tea's Run")
	assert.Less(t, pos("p.Run"), pos("restoreStderr"),
		"main() must restore fd 2 after Bubble Tea's Run")
	assert.Less(t, pos("restoreStderr"), pos("reportTUIRunError"),
		"main() must restore fd 2 before it reports a run error")
}
