// Command docsgen keeps the docs in step with the code.
//
// It generates the parts of the docs that the code already knows:
//
//   - docs/reference/cli.md: every command's --help, crawled from the binary
//   - docs/reference/config-keys.md: every config.toml key, from UserConfig
//
// and checks the hand-written parts against the same sources:
//
//   - every `agent-deck ...` command and flag in the user docs and the
//     agent-deck skill exists in the binary
//   - every config key is mentioned in the config reference
//   - every built-in tool has a row in the docs/guide/tools.md table
//
// Usage:
//
//	go run ./tools/docsgen            # regenerate (what `make docs` runs)
//	go run ./tools/docsgen -check     # fail on drift (what CI runs)
//	go run ./tools/docsgen -site DIR  # stage the website's content into DIR
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// generated lists the files docsgen owns, relative to the repo root.
const (
	cliRefPath    = "docs/reference/cli.md"
	configRefPath = "docs/reference/config-keys.md"
	configDocPath = "skills/agent-deck/references/config-reference.md"
	toolsDocPath  = "docs/guide/tools.md"
)

// referenceDocs are the hand-written docs whose commands are checked: the
// user guide, the assistant docs, the agent-deck skill and the README.
var referenceDocGlobs = []string{
	"README.md",
	"llms.txt",
	"llms-full.txt",
	"docs/*.md",
	"docs/guide/*.md",
	"docs/assistants/*.md",
	"skills/agent-deck/SKILL.md",
	"skills/agent-deck/references/*.md",
}

// configBaselinePath lists the config keys the reference did not mention
// when this check was introduced. It may only shrink.
const configBaselinePath = "tools/docsgen/undocumented-config-keys.txt"

func main() {
	check := flag.Bool("check", false, "compare generated files with the repo and run the drift checks; exit 1 on drift")
	site := flag.String("site", "", "stage the website content (Hugo) into this directory")
	bin := flag.String("bin", "", "agent-deck binary to crawl (default: go build ./cmd/agent-deck into a temp dir)")
	root := flag.String("root", ".", "repository root")
	baseBaseline := flag.String("baseline-base", "", "with -check: the PR base's "+configBaselinePath+"; fail if this branch added entries to it")
	flag.Parse()

	if err := run(os.Stdout, *root, *bin, *check, *site); err != nil {
		fmt.Fprintln(os.Stderr, "docsgen:", err)
		os.Exit(1)
	}
	if *baseBaseline != "" {
		if err := checkBaselineGrowth(filepath.Join(*root, configBaselinePath), *baseBaseline); err != nil {
			fmt.Fprintln(os.Stderr, "docsgen:", err)
			os.Exit(1)
		}
	}
}

type generatedFile struct {
	path    string
	content string
}

func run(w io.Writer, root, bin string, check bool, site string) error {
	tmp, err := os.MkdirTemp("", "docsgen-")
	if err != nil {
		return fmt.Errorf("creating temp dir: %w", err)
	}
	defer os.RemoveAll(tmp)

	if site != "" {
		return stageSite(root, site)
	}

	if bin == "" {
		bin = filepath.Join(tmp, "agent-deck")
		build := exec.Command("go", "build", "-o", bin, "./cmd/agent-deck") // #nosec G204 -- fixed arguments
		build.Dir = root
		build.Stdout, build.Stderr = os.Stderr, os.Stderr
		if err := build.Run(); err != nil {
			return fmt.Errorf("building agent-deck: %w", err)
		}
	}
	if abs, err := filepath.Abs(bin); err == nil {
		bin = abs
	}
	home := filepath.Join(tmp, "home")
	for _, d := range []string{"tmux", "empty-path"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			return fmt.Errorf("creating sandbox home: %w", err)
		}
	}
	// The binary appends the system directories to PATH when it finds no
	// tmux (ensureTmuxOnPath); a tmux that always fails keeps PATH empty.
	if err := os.WriteFile(filepath.Join(home, "empty-path", "tmux"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil { // #nosec G306 -- sandbox stub
		return fmt.Errorf("writing tmux stub: %w", err)
	}
	r := newHelpRunner(bin, home)
	vout, _, err := r.run("version")
	if err != nil {
		return err
	}
	version := versionRe.FindString(vout)

	hidden, err := dispatchedCommands(root)
	if err != nil {
		return err
	}
	gaps, err := helpGaps(root)
	if err != nil {
		return err
	}
	cmds, err := crawl(r, version, 3, hidden, gaps)
	if err != nil {
		return err
	}
	keys, err := collectConfigKeys(root)
	if err != nil {
		return err
	}
	tools, err := builtinToolNames(root)
	if err != nil {
		return err
	}

	files := []generatedFile{
		{cliRefPath, renderCLI(cmds)},
		{configRefPath, renderConfigKeys(keys)},
	}

	var problems []string
	for _, f := range files {
		p := filepath.Join(root, f.path)
		if check {
			have, err := os.ReadFile(p)
			if err != nil || string(have) != f.content {
				problems = append(problems, fmt.Sprintf("%s is out of date with the code:\n%s", f.path, diffSummary(string(have), f.content)))
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return fmt.Errorf("creating %s: %w", filepath.Dir(f.path), err)
		}
		if err := os.WriteFile(p, []byte(f.content), 0o644); err != nil { // #nosec G306 -- docs are public
			return fmt.Errorf("writing %s: %w", f.path, err)
		}
		fmt.Fprintf(w, "wrote %s\n", f.path)
	}

	// Hand-written docs: checked, never rewritten.
	docs, err := readDocs(root, referenceDocGlobs)
	if err != nil {
		return err
	}
	tree := newCLITree(cmds, tools)
	if tree.global, err = globalFlags(root); err != nil {
		return err
	}
	tree.probe = func(path []string) (string, bool) {
		out, code, err := r.run(append(append([]string{}, path...), "--help")...)
		if err != nil || code != 0 || !looksLikeHelp(out) {
			return "", false
		}
		return scrubHelp(out, r.home, version), true
	}
	for _, p := range tree.checkDocs(docs) {
		problems = append(problems, p.String())
	}
	ref, err := os.ReadFile(filepath.Join(root, configDocPath))
	if err != nil {
		return fmt.Errorf("reading %s: %w", configDocPath, err)
	}
	baseline, err := readBaseline(filepath.Join(root, configBaselinePath))
	if err != nil {
		return err
	}
	newGaps, stale := checkConfigBaseline(keys, string(ref), baseline)
	for _, k := range newGaps {
		problems = append(problems, fmt.Sprintf("config key %q (internal/session) is not mentioned in %s: document it there", k, configDocPath))
	}
	if len(stale) > 0 {
		if check {
			for _, k := range stale {
				problems = append(problems, fmt.Sprintf("%s lists %q, which is now documented or gone: run `make docs` to drop it", configBaselinePath, k))
			}
		} else {
			if err := writeBaseline(filepath.Join(root, configBaselinePath), baseline, stale); err != nil {
				return err
			}
			fmt.Fprintf(w, "dropped %d fixed entr(ies) from %s\n", len(stale), configBaselinePath)
		}
	}
	if md, err := os.ReadFile(filepath.Join(root, toolsDocPath)); err != nil {
		return fmt.Errorf("reading %s: %w", toolsDocPath, err)
	} else {
		ids, err := toolsTableIDs(string(md))
		if err != nil {
			problems = append(problems, toolsDocPath+": "+err.Error())
		} else {
			problems = append(problems, checkToolsTable(tools, ids)...)
		}
	}

	if len(problems) > 0 {
		fmt.Fprintf(w, "docs drift: %d problem(s)\n\n", len(problems))
		for _, p := range problems {
			fmt.Fprintf(w, "- %s\n", p)
		}
		fmt.Fprintln(w, "\nFix: run `make docs` for generated files; edit the named doc for the rest (CONTRIBUTING.md, \"Docs stay in sync\").")
		return fmt.Errorf("%d docs drift problem(s)", len(problems))
	}
	fmt.Fprintf(w, "docs in sync: %d commands, %d config keys, %d built-in tools\n", len(cmds), len(keys), len(tools))
	return nil
}

// checkBaselineGrowth fails when the baseline lists a key the base branch's
// baseline did not: the list may only shrink.
func checkBaselineGrowth(headPath, basePath string) error {
	head, err := readBaseline(headPath)
	if err != nil {
		return err
	}
	base, err := readBaseline(basePath)
	if err != nil {
		return err
	}
	inBase := map[string]bool{}
	for _, k := range base {
		inBase[k] = true
	}
	var added []string
	for _, k := range head {
		if !inBase[k] {
			added = append(added, k)
		}
	}
	if len(added) > 0 {
		return fmt.Errorf("%s gained %d entr(ies) (%s): it may only shrink; document the key in %s instead",
			configBaselinePath, len(added), strings.Join(added, ", "), configDocPath)
	}
	return nil
}

func readDocs(root string, globs []string) (map[string]string, error) {
	out := map[string]string{}
	for _, g := range globs {
		matches, err := filepath.Glob(filepath.Join(root, g))
		if err != nil {
			return nil, fmt.Errorf("globbing %s: %w", g, err)
		}
		sort.Strings(matches)
		for _, m := range matches {
			b, err := os.ReadFile(m)
			if err != nil {
				return nil, fmt.Errorf("reading %s: %w", m, err)
			}
			rel, _ := filepath.Rel(root, m)
			out[filepath.ToSlash(rel)] = string(b)
		}
	}
	return out, nil
}

// diffSummary shows the first lines that differ, enough to see what drifted.
func diffSummary(have, want string) string {
	a := strings.Split(have, "\n")
	b := strings.Split(want, "\n")
	var out []string
	inA := map[string]int{}
	for _, l := range a {
		inA[l]++
	}
	inB := map[string]int{}
	for _, l := range b {
		inB[l]++
	}
	for _, l := range b {
		if inA[l] == 0 {
			out = append(out, "    + "+l)
		}
	}
	for _, l := range a {
		if inB[l] == 0 {
			out = append(out, "    - "+l)
		}
	}
	if len(out) > 20 {
		out = append(out[:20], fmt.Sprintf("    ... and %d more lines", len(out)-20))
	}
	if len(out) == 0 {
		out = append(out, "    (line order or whitespace changed)")
	}
	return strings.Join(out, "\n")
}
