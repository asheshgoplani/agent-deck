package main

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// cliTree indexes the crawled commands for reference checks.
type cliTree struct {
	byPath  map[string]*command
	aliases map[string]map[string]string // parent path -> alias -> name
	tools   map[string]bool
	global  map[string]bool // flags main() takes before dispatch, valid anywhere
	custom  map[string]bool // custom tool names the docs define as [tools.<name>]
	// probe asks the binary for `<path> --help` when a doc names a
	// subcommand the help listings do not show (aliases, unlisted verbs).
	// Nil in unit tests that need no binary.
	probe  func(path []string) (string, bool)
	probed map[string]*command
}

func newCLITree(cmds []*command, tools []string) *cliTree {
	t := &cliTree{byPath: map[string]*command{}, aliases: map[string]map[string]string{}, tools: map[string]bool{},
		global: map[string]bool{}, probed: map[string]*command{}}
	for _, c := range cmds {
		key := strings.Join(c.Path, " ")
		t.byPath[key] = c
		t.aliases[key] = aliasesIn(c.Help)
	}
	for _, n := range tools {
		t.tools[n] = true
	}
	t.tools["opencode2"] = true
	return t
}

// refProblem is one stale command or flag in the docs.
type refProblem struct {
	File string
	Line int
	Text string
	Why  string
}

func (p refProblem) String() string {
	return fmt.Sprintf("%s:%d: %s\n    in: %s", p.File, p.Line, p.Why, p.Text)
}

// invocation is one `agent-deck ...` command found in a doc.
type invocation struct {
	Line int
	Text string
	Args []string
}

var (
	invocationRe = regexp.MustCompile(`(^|[\s$(|;&"'=])agent-deck((?:\s+[^|;&()<>#` + "`" + `]*)?)`)
	customToolRe = regexp.MustCompile(`\[tools\.([a-z][a-z0-9_-]*)\]`)
	globalArgs   = map[string]bool{"p": true, "profile": true, "g": true, "group": true, "select": true}
)

// extractInvocations finds agent-deck invocations in fenced code blocks and
// inline code spans. A line ending in <!-- docsgen:ignore --> is skipped, as is
// the line after a marker that stands on its own line, and everything between
// docsgen:ignore-start and docsgen:ignore-end.
func extractInvocations(md string) []invocation {
	var out []invocation
	lines := strings.Split(md, "\n")
	inFence := false
	fenceLang := ""
	ignoreNext := false
	ignoreBlock := false
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			if inFence {
				inFence = false
			} else {
				inFence = true
				fenceLang = strings.ToLower(strings.TrimLeft(t, "`~ "))
			}
			continue
		}
		if strings.Contains(line, "docsgen:ignore-start") {
			ignoreBlock = true
			continue
		}
		if strings.Contains(line, "docsgen:ignore-end") {
			ignoreBlock = false
			continue
		}
		if ignoreBlock {
			continue
		}
		if strings.Contains(line, "docsgen:ignore") {
			// A marker on its own line skips the next line; a marker at the
			// end of a line (inside a list item, say) skips that line.
			if strings.HasPrefix(strings.TrimSpace(line), "<!--") {
				ignoreNext = true
			}
			continue
		}
		if ignoreNext {
			ignoreNext = false
			continue
		}
		var candidates []string
		if inFence {
			if !shellish(fenceLang) {
				continue
			}
			// Join backslash continuations.
			full := line
			for strings.HasSuffix(strings.TrimRight(full, " "), `\`) && i+1 < len(lines) {
				full = strings.TrimSuffix(strings.TrimRight(full, " "), `\`) + " " + lines[i+1]
				i++
			}
			if strings.HasPrefix(strings.TrimSpace(full), "#") {
				continue
			}
			candidates = append(candidates, stripComment(full))
		} else {
			candidates = append(candidates, codeSpans(line)...)
		}
		for _, c := range candidates {
			for _, m := range invocationRe.FindAllStringSubmatch(c, -1) {
				args := splitArgs(m[2])
				out = append(out, invocation{Line: i + 1, Text: strings.TrimSpace("agent-deck" + m[2]), Args: args})
			}
		}
	}
	return out
}

// codeSpans returns the inline code spans of one Markdown line: the text
// between each pair of single backticks, in order.
func codeSpans(line string) []string {
	parts := strings.Split(line, "`")
	var out []string
	for i := 1; i+1 < len(parts); i += 2 {
		if strings.Contains(parts[i], "agent-deck") {
			out = append(out, parts[i])
		}
	}
	return out
}

func shellish(lang string) bool {
	switch strings.Fields(lang + " x")[0] {
	case "bash", "sh", "shell", "console", "zsh", "fish", "x":
		return true
	}
	return false
}

// stripComment drops a trailing " # comment" outside quotes.
func stripComment(s string) string {
	inS, inD := false, false
	for i, r := range s {
		switch {
		case r == '\'' && !inD:
			inS = !inS
		case r == '"' && !inS:
			inD = !inD
		case r == '#' && !inS && !inD && (i == 0 || s[i-1] == ' ' || s[i-1] == '\t'):
			return s[:i]
		}
	}
	return s
}

// splitArgs splits like a shell would for our purposes: whitespace outside
// quotes, quotes removed.
func splitArgs(s string) []string {
	var out []string
	var cur strings.Builder
	inS, inD, have := false, false, false
	for _, r := range s {
		switch {
		case r == '\'' && !inD:
			inS = !inS
			have = true
		case r == '"' && !inS:
			inD = !inD
			have = true
		case (r == ' ' || r == '\t') && !inS && !inD:
			if have {
				out = append(out, cur.String())
				cur.Reset()
				have = false
			}
		default:
			cur.WriteRune(r)
			have = true
		}
	}
	if have {
		out = append(out, cur.String())
	}
	return out
}

func isPlaceholder(s string) bool {
	return s == "" || strings.ContainsAny(s, "<>[]{}$*…") || strings.Contains(s, "...") || strings.Contains(s, "|")
}

// check validates one invocation against the tree.
func (t *cliTree) check(inv invocation) []string {
	args := inv.Args
	root := t.byPath[""]
	// Global options come first.
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		name := strings.TrimLeft(strings.SplitN(args[0], "=", 2)[0], "-")
		if globalArgs[name] {
			if !strings.Contains(args[0], "=") && len(args) > 1 {
				args = args[1:]
			}
			args = args[1:]
			continue
		}
		break
	}
	if len(args) == 0 {
		return nil
	}
	if isPlaceholder(args[0]) {
		return nil
	}
	cur := root
	path := []string{}
	for len(args) > 0 {
		w := args[0]
		// "agent-deck remote <name> <command>": a word that is not one of the
		// command's own verbs is a remote's name (NAME, lab, my-box) and the
		// rest is a command for that remote, checked from the top. The binary
		// is never asked about it (that would dial the remote).
		if forwardsToNamed(cur) && !strings.HasPrefix(w, "-") && !namesVerb(cur, w) {
			if len(args) == 1 {
				// Nothing follows, so it is not a remote's name: a verb the
				// help does not spell out (an alias such as "rm"), or a typo.
				// `remote <word> --help` alone never dials a remote.
				if c := t.probeSub(cur, w); c != nil {
					return nil
				}
				return []string{fmt.Sprintf("%q has no subcommand %q", cur.name(), w)}
			}
			return t.check(invocation{Line: inv.Line, Text: inv.Text, Args: args[1:]})
		}
		if !cmdWordRe.MatchString(w) {
			break
		}
		key := strings.Join(path, " ")
		name := w
		if a, ok := t.aliases[key][w]; ok {
			name = a
		}
		next := strings.TrimSpace(key + " " + name)
		if c, ok := t.byPath[next]; ok {
			cur, path, args = c, append(path, name), args[1:]
			continue
		}
		if len(path) == 0 {
			if contains(cur.Subs, name) {
				return nil // dispatched, but no help of its own
			}
			return []string{fmt.Sprintf("unknown command %q", w)}
		}
		// Ask the binary only under a command that has subcommands; under a
		// leaf the word is an argument, and `<leaf> <arg> --help` could run
		// the command for real (e.g. `profile create <name>`).
		if len(cur.Subs) == 0 && !requiresSubcommand(cur) {
			break
		}
		if c := t.probeSub(cur, name); c != nil {
			cur, path, args = c, append(path, name), args[1:]
			continue
		}
		if contains(cur.Subs, name) {
			return nil // listed without help of its own: accept the rest
		}
		if requiresSubcommand(cur) {
			return []string{fmt.Sprintf("%q has no subcommand %q", cur.name(), w)}
		}
		break
	}
	var problems []string
	if len(cur.Flags) == 0 {
		return nil
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" || isPlaceholder(a) || regexp.MustCompile(`^-\d`).MatchString(a) {
			continue
		}
		name := strings.TrimLeft(strings.SplitN(a, "=", 2)[0], "-")
		if name == "h" || name == "help" || t.global[name] || cur.Flags[name] || t.hasFlag(path, name) {
			if (name == "c" || name == "cmd") && i+1 < len(args) && (contains(path, "launch") || contains(path, "add")) {
				if v := args[i+1]; cmdWordRe.MatchString(v) && !t.tools[v] && !t.custom[v] {
					problems = append(problems, fmt.Sprintf("-c %s is not a built-in tool (see docs/guide/tools.md)", v))
				}
			}
			continue
		}
		problems = append(problems, fmt.Sprintf("%q has no flag %q", cur.name(), a))
	}
	return problems
}

// probeSub returns the command for parent+name when the binary prints a help
// text for it that differs from the parent's (so name is a real subcommand,
// not a positional argument the parent swallows).
func (t *cliTree) probeSub(parent *command, name string) *command {
	if t.probe == nil {
		return nil
	}
	path := append(append([]string{}, parent.Path...), name)
	key := strings.Join(path, " ")
	if c, ok := t.probed[key]; ok {
		return c
	}
	var c *command
	if help, ok := t.probe(path); ok && help != parent.Help {
		c = &command{Path: path, Help: help, Flags: parseFlags(help), Subs: parseSubcommands(help, path)}
	}
	t.probed[key] = c
	return c
}

// hasFlag looks the flag up on the command and its ancestors.
func (t *cliTree) hasFlag(path []string, name string) bool {
	for i := len(path); i >= 0; i-- {
		if c, ok := t.byPath[strings.Join(path[:i], " ")]; ok && c.Flags[name] {
			return true
		}
	}
	return false
}

// forwardsToNamed reports a command of the form "<cmd> <name> <command>",
// which runs <command> on the named target (agent-deck remote).
func forwardsToNamed(c *command) bool {
	return len(c.Path) > 0 && strings.Contains(c.Help, c.name()+" <name> <command>")
}

// namesVerb reports whether w is one of c's own subcommands: listed, or named
// in its help as "<path> w ..." (unlisted verbs such as "remote exec").
func namesVerb(c *command, w string) bool {
	return contains(c.Subs, w) || strings.Contains(c.Help, strings.Join(c.Path, " ")+" "+w+" ")
}

func requiresSubcommand(c *command) bool {
	if forwardsToNamed(c) {
		return false
	}
	for _, line := range strings.Split(c.Help, "\n") {
		if strings.HasPrefix(line, "Usage:") {
			return strings.Contains(line, "<command>") || strings.Contains(line, "<subcommand>")
		}
	}
	return false
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// checkDocs runs the reference check over every given doc.
func (t *cliTree) checkDocs(docs map[string]string) []refProblem {
	var out []refProblem
	// A custom tool a doc defines ([tools.my-agy]) is a valid -c value.
	t.custom = map[string]bool{}
	for _, d := range docs {
		for _, m := range customToolRe.FindAllStringSubmatch(d, -1) {
			t.custom[m[1]] = true
		}
	}
	names := make([]string, 0, len(docs))
	for n := range docs {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		for _, inv := range extractInvocations(docs[n]) {
			for _, why := range t.check(inv) {
				out = append(out, refProblem{File: n, Line: inv.Line, Text: inv.Text, Why: why})
			}
		}
	}
	return out
}
