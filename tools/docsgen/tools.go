package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// toolsNotInTable are built-in tool names the supported-tools table leaves
// out on purpose. Every entry needs a reason.
var toolsNotInTable = map[string]string{
	"shell": "the plain-shell fallback, not an agent",
	"aider": "a reserved legacy name with no detection (internal/session/builtins.go)",
}

// builtinToolNames reads the Name of every entry builtinTools() returns in
// internal/session/builtins.go, the single source of truth for built-ins.
func builtinToolNames(root string) ([]string, error) {
	path := filepath.Join(root, "internal", "session", "builtins.go")
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return nil, fmt.Errorf("parsing builtins.go: %w", err)
	}
	var names []string
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Name.Name != "builtinTools" {
			continue
		}
		ast.Inspect(fd, func(n ast.Node) bool {
			kv, ok := n.(*ast.KeyValueExpr)
			if !ok {
				return true
			}
			if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Name" {
				if lit, ok := kv.Value.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if s, err := strconv.Unquote(lit.Value); err == nil {
						names = append(names, s)
					}
				}
			}
			return true
		})
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("no builtinTools() entries found in %s", path)
	}
	return names, nil
}

var backtickRe = regexp.MustCompile("`([^`]+)`")

// toolsTableIDs returns the backticked ids in the "| Tool | `-c` name |..."
// table of docs/guide/tools.md (the first table whose header has "-c").
func toolsTableIDs(md string) (map[string]bool, error) {
	ids := map[string]bool{}
	inTable := false
	found := false
	for _, line := range strings.Split(md, "\n") {
		t := strings.TrimSpace(line)
		if !strings.HasPrefix(t, "|") {
			if inTable {
				break
			}
			continue
		}
		if !inTable {
			if strings.Contains(t, "`-c`") {
				inTable, found = true, true
			}
			continue
		}
		cells := strings.Split(t, "|")
		if len(cells) < 3 {
			continue
		}
		for _, m := range backtickRe.FindAllStringSubmatch(cells[2], -1) {
			if id := strings.TrimSpace(m[1]); !isPlaceholder(id) {
				ids[id] = true
			}
		}
	}
	if !found {
		return nil, fmt.Errorf("no supported-tools table with a `-c` column")
	}
	return ids, nil
}

// checkToolsTable reports built-ins missing from the table and table ids
// that are not built-ins.
func checkToolsTable(builtins []string, ids map[string]bool) []string {
	var problems []string
	known := map[string]bool{}
	for _, n := range builtins {
		known[n] = true
		if _, skip := toolsNotInTable[n]; skip {
			continue
		}
		if !ids[n] {
			problems = append(problems, fmt.Sprintf("built-in tool %q has no row in the docs/guide/tools.md table (add `%s` to the `-c` column)", n, n))
		}
	}
	extra := make([]string, 0, len(ids))
	for id := range ids {
		extra = append(extra, id)
	}
	sort.Strings(extra)
	for _, id := range extra {
		if !known[id] && id != "opencode2" {
			problems = append(problems, fmt.Sprintf("docs/guide/tools.md lists `-c %s`, which is not a built-in tool", id))
		}
	}
	return problems
}

// dispatchedCommands reads the keys of commandRegistry in
// cmd/agent-deck/main.go: every top-level word main() dispatches, including
// the ones the root help leaves out.
func dispatchedCommands(root string) ([]string, error) {
	path := filepath.Join(root, "cmd", "agent-deck", "main.go")
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return nil, fmt.Errorf("parsing main.go: %w", err)
	}
	var names []string
	ast.Inspect(f, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok || len(vs.Names) != 1 || vs.Names[0].Name != "commandRegistry" || len(vs.Values) != 1 {
			return true
		}
		cl, ok := vs.Values[0].(*ast.CompositeLit)
		if !ok {
			return false
		}
		for _, e := range cl.Elts {
			if kv, ok := e.(*ast.KeyValueExpr); ok {
				if lit, ok := kv.Key.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if s, err := strconv.Unquote(lit.Value); err == nil {
						names = append(names, s)
					}
				}
			}
		}
		return false
	})
	if len(names) == 0 {
		return nil, fmt.Errorf("commandRegistry not found in %s", path)
	}
	sort.Strings(names)
	return names, nil
}

// globalFlags reads the flags main() strips before dispatching (the "--x"
// string literals in cmd/agent-deck/main.go's extract*Flag functions and the
// "-x" keys of commandRegistry). They are valid after any command.
func globalFlags(root string) (map[string]bool, error) {
	path := filepath.Join(root, "cmd", "agent-deck", "main.go")
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return nil, fmt.Errorf("parsing main.go: %w", err)
	}
	out := map[string]bool{}
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || !strings.HasPrefix(fd.Name.Name, "extract") || !strings.HasSuffix(fd.Name.Name, "Flag") {
			continue
		}
		ast.Inspect(fd, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if s, err := strconv.Unquote(lit.Value); err == nil && strings.HasPrefix(s, "-") {
					name := strings.TrimRight(strings.TrimLeft(s, "-"), "=")
					if cmdWordRe.MatchString(name) || len(name) == 1 {
						out[name] = true
					}
				}
			}
			return true
		})
	}
	cmds, err := dispatchedCommands(root)
	if err != nil {
		return nil, err
	}
	for _, c := range cmds {
		if strings.HasPrefix(c, "-") {
			out[strings.TrimLeft(c, "-")] = true
		}
	}
	return out, nil
}

// harnessDisplayNames reads the DisplayName of every entry in
// internal/harness/table.go, in table order (the early-access form lists them).
func harnessDisplayNames(root string) ([]string, error) {
	path := filepath.Join(root, "internal", "harness", "table.go")
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return nil, fmt.Errorf("parsing harness table: %w", err)
	}
	var names []string
	ast.Inspect(f, func(n ast.Node) bool {
		kv, ok := n.(*ast.KeyValueExpr)
		if !ok {
			return true
		}
		if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "DisplayName" {
			if lit, ok := kv.Value.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if s, err := strconv.Unquote(lit.Value); err == nil {
					names = append(names, s)
				}
			}
		}
		return true
	})
	if len(names) == 0 {
		return nil, fmt.Errorf("no DisplayName entries in %s", path)
	}
	return names, nil
}

// helpGaps reads the keys of subcommandHelpGaps in
// cmd/agent-deck/help_subcommand_readonly_test.go: subcommands known to run
// for real instead of printing usage when given --help. TestEverySubcommand-
// HelpIsReadOnly proves every other subcommand's --help is read-only; docsgen
// never runs the ones on this list.
func helpGaps(root string) (map[string]bool, error) {
	path := filepath.Join(root, "cmd", "agent-deck", "help_subcommand_readonly_test.go")
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return nil, fmt.Errorf("parsing help gap list: %w", err)
	}
	out := map[string]bool{}
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok || len(vs.Names) != 1 || vs.Names[0].Name != "subcommandHelpGaps" || len(vs.Values) != 1 {
			return true
		}
		found = true
		if cl, ok := vs.Values[0].(*ast.CompositeLit); ok {
			for _, e := range cl.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok {
					if lit, ok := kv.Key.(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if s, err := strconv.Unquote(lit.Value); err == nil {
							out[s] = true
						}
					}
				}
			}
		}
		return false
	})
	if !found {
		return nil, fmt.Errorf("subcommandHelpGaps not found in %s", path)
	}
	return out, nil
}
