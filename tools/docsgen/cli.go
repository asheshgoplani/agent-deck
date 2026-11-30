package main

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// command is one node of the CLI tree discovered from --help output.
type command struct {
	Path  []string // e.g. ["session", "send"]; empty for the root
	Help  string   // scrubbed --help output
	Exit  int      // exit code of `<path> --help`
	Subs  []string // direct subcommand names listed in this command's help
	Flags map[string]bool
	// Skipped: on the repo's help gap list, so never run (see helpGaps).
	Skipped bool
}

func (c *command) name() string {
	if len(c.Path) == 0 {
		return "agent-deck"
	}
	return "agent-deck " + strings.Join(c.Path, " ")
}

// helpRunner runs the binary with an isolated environment.
type helpRunner struct {
	bin  string
	home string
	env  []string
}

// newHelpRunner runs the binary hermetically. A command that ignores a
// trailing --help would run for real, so the environment is built from
// scratch: a throwaway HOME (also the working directory), tmux sockets inside
// it, and a PATH holding only a tmux stub that always fails, so the binary
// cannot start git, ssh, the real tmux, a shell or an agent CLI (and does not
// widen PATH itself, which it does when it finds no tmux). The binary is run
// by absolute path.
func newHelpRunner(bin, home string) *helpRunner {
	env := []string{
		"HOME=" + home,
		"PATH=" + filepath.Join(home, "empty-path"),
		"LANG=C.UTF-8",
		"TERM=dumb",
		"NO_COLOR=1",
		// No update check, no telemetry, a profile nobody uses.
		"AGENTDECK_SKIP_UPDATE_CHECK=1",
		"AGENTDECK_TELEMETRY=0",
		"AGENTDECK_PROFILE=docsgen",
		"TMUX_TMPDIR=" + filepath.Join(home, "tmux"),
	}
	return &helpRunner{bin: bin, home: home, env: env}
}

func (r *helpRunner) run(args ...string) (string, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.bin, args...) // #nosec G204 -- the binary docsgen built or was given
	cmd.Cancel = func() error { killProcessGroup(cmd); return nil }
	cmd.Env = r.env
	cmd.Dir = r.home
	cmd.Stdin = nil
	setProcessGroup(cmd)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	// Anything the command left running (a daemon it forked) goes too.
	killProcessGroup(cmd)
	if ctx.Err() != nil {
		return out.String(), -1, fmt.Errorf("running %s %s: timed out", r.bin, strings.Join(args, " "))
	}
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			return "", -1, fmt.Errorf("running %s %s: %w", r.bin, strings.Join(args, " "), err)
		}
	}
	return out.String(), code, nil
}

var (
	versionRe   = regexp.MustCompile(`\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?`)
	cmdWordRe   = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	flagLineRe  = regexp.MustCompile(`^\s+(-{1,2}[a-zA-Z][a-zA-Z0-9-]*)`)
	flagInlineR = regexp.MustCompile(`(?:^|[\s\[(,|])(--?[a-zA-Z][a-zA-Z0-9-]*)`)
	sectionRe   = regexp.MustCompile(`^([A-Z][A-Za-z /-]*)?[Cc]ommands:\s*$`)
)

// scrubHelp removes machine-specific and release-specific text so the
// generated reference only changes when the CLI changes.
func scrubHelp(s, home, version string) string {
	if home != "" {
		s = strings.ReplaceAll(s, home, "~")
		if real, err := filepath.EvalSymlinks(home); err == nil && real != home {
			s = strings.ReplaceAll(s, real, "~")
		}
	}
	if version != "" {
		s = strings.ReplaceAll(s, "v"+version, "v<version>")
		s = strings.ReplaceAll(s, version, "<version>")
	}
	// Trailing spaces are invisible and only cause noisy diffs.
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t")
	}
	return strings.Join(lines, "\n") + "\n"
}

// parseSubcommands returns the subcommand names a help text lists, relative to
// parent. It reads every "...Commands:" section: an entry is an indented line
// whose usage part (before the first run of two spaces) starts with command
// words. Entries that repeat the parent path ("session send" under the root's
// "Session Commands:") are reduced to the first word below parent.
func parseSubcommands(help string, parent []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(w string) {
		w = strings.TrimSuffix(w, ",")
		if cmdWordRe.MatchString(w) && w != "help" && !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	// "Usage: agent-deck inbox drain [--json]" and its continuation lines
	// name subcommands too.
	usage := false
	for _, line := range strings.Split(help, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "Usage:") {
			usage = true
			t = strings.TrimSpace(strings.TrimPrefix(t, "Usage:"))
		} else if !usage || !strings.HasPrefix(t, "agent-deck ") {
			usage = false
			continue
		}
		words := strings.Fields(t)
		if len(words) == 0 || words[0] != "agent-deck" {
			continue
		}
		words = words[1:]
		k := 0
		for k < len(parent) && k < len(words) && words[k] == parent[k] {
			k++
		}
		if k == len(parent) && k < len(words) {
			add(words[k])
		}
	}
	in := false
	for _, line := range strings.Split(help, "\n") {
		trimmed := strings.TrimSpace(line)
		if sectionRe.MatchString(trimmed) && !strings.HasPrefix(line, " ") {
			in = true
			continue
		}
		if trimmed == "" {
			continue
		}
		if !strings.HasPrefix(line, " ") {
			in = false
			continue
		}
		if !in {
			continue
		}
		// Entries are indented by exactly two spaces; deeper lines are
		// continuation text or option lists.
		if !strings.HasPrefix(line, "  ") || strings.HasPrefix(line, "   ") {
			continue
		}
		usage := trimmed
		if i := strings.Index(usage, "  "); i >= 0 {
			usage = usage[:i]
		}
		words := strings.Fields(usage)
		if len(words) > 0 && words[0] == "agent-deck" {
			words = words[1:]
		}
		// Strip the parent path when the entry repeats it.
		k := 0
		for k < len(parent) && k < len(words) && strings.TrimSuffix(words[k], ",") == parent[k] {
			k++
		}
		if k > 0 && k < len(parent) {
			continue // an entry for a sibling tree
		}
		words = words[k:]
		if len(words) == 0 {
			continue
		}
		add(words[0])
	}
	return out
}

// aliasesIn returns "alias -> name" pairs from entries such as
// "list, ls   List all sessions".
func aliasesIn(help string) map[string]string {
	out := map[string]string{}
	re := regexp.MustCompile(`^  ([a-z][a-z0-9-]*),\s+([a-z][a-z0-9-]*)(\s{2,}|$)`)
	for _, line := range strings.Split(help, "\n") {
		if m := re.FindStringSubmatch(line); m != nil {
			out[m[2]] = m[1]
		}
	}
	return out
}

// parseFlags returns every flag name a help text documents, without dashes.
func parseFlags(help string) map[string]bool {
	out := map[string]bool{}
	for _, line := range strings.Split(help, "\n") {
		if m := flagLineRe.FindStringSubmatch(line); m != nil {
			out[strings.TrimLeft(m[1], "-")] = true
		}
		for _, m := range flagInlineR.FindAllStringSubmatch(line, -1) {
			out[strings.TrimLeft(m[1], "-")] = true
		}
	}
	return out
}

// looksLikeHelp reports whether output is a usage text, not the command
// running for real (a command that ignores --help).
func looksLikeHelp(out string) bool {
	return strings.Contains(out, "Usage") || strings.Contains(out, "usage:")
}

// crawl walks the command tree from the root help, breadth first.
//
// hidden are top-level commands the dispatcher accepts that the root help
// does not list; they are crawled too so the docs may mention them.
//
// skip lists paths known to run for real when given --help (the repo's help
// gap list); they are recorded as subcommands but never run.
func crawl(r *helpRunner, version string, maxDepth int, hidden []string, skip map[string]bool) ([]*command, error) {
	rootOut, code, err := r.run("--help")
	if err != nil {
		return nil, err
	}
	root := &command{Help: scrubHelp(rootOut, r.home, version), Exit: code}
	root.Subs = parseSubcommands(rootOut, nil)
	for _, h := range hidden {
		if !contains(root.Subs, h) && cmdWordRe.MatchString(h) {
			root.Subs = append(root.Subs, h)
		}
	}
	root.Flags = parseFlags(rootOut)
	all := []*command{root}
	queue := []*command{root}
	seen := map[string]bool{"": true}
	for len(queue) > 0 {
		parent := queue[0]
		queue = queue[1:]
		if len(parent.Path) >= maxDepth {
			parent.Subs = nil
			continue
		}
		var kept []string
		for _, sub := range parent.Subs {
			path := append(append([]string{}, parent.Path...), sub)
			key := strings.Join(path, " ")
			if seen[key] {
				continue
			}
			seen[key] = true
			if skip[key] {
				kept = append(kept, sub)
				all = append(all, &command{Path: path, Skipped: true})
				continue
			}
			out, code, err := r.run(append(append([]string{}, path...), "--help")...)
			if err != nil {
				return nil, err
			}
			if !looksLikeHelp(out) {
				// Listed but has no help of its own (e.g. a hidden
				// alias); keep it as a known subcommand only.
				kept = append(kept, sub)
				continue
			}
			c := &command{Path: path, Help: scrubHelp(out, r.home, version), Exit: code}
			c.Subs = parseSubcommands(out, path)
			c.Flags = parseFlags(out)
			// A subcommand whose help is byte-identical to its parent's
			// is a parent that prints its own help for unknown words.
			if c.Help == parent.Help {
				kept = append(kept, sub)
				continue
			}
			kept = append(kept, sub)
			all = append(all, c)
			queue = append(queue, c)
		}
		parent.Subs = kept
	}
	sort.SliceStable(all, func(i, j int) bool {
		return strings.Join(all[i].Path, " ") < strings.Join(all[j].Path, " ")
	})
	return all, nil
}

// renderCLI renders the generated CLI reference page.
func renderCLI(cmds []*command) string {
	var b strings.Builder
	b.WriteString(generatedHeader("CLI reference", "every `agent-deck` command's `--help` output"))
	b.WriteString("Every command and subcommand below is the binary's own `--help` text.\n")
	b.WriteString("For task-oriented examples see the [CLI guide](../../skills/agent-deck/references/cli-reference.md).\n\n")
	b.WriteString("## Commands\n\n")
	for _, c := range cmds {
		if len(c.Path) == 0 {
			continue
		}
		indent := strings.Repeat("  ", len(c.Path)-1)
		fmt.Fprintf(&b, "%s- [`%s`](#%s)\n", indent, strings.Join(c.Path, " "), anchor(c))
	}
	b.WriteString("\n")
	for _, c := range cmds {
		fmt.Fprintf(&b, "## %s\n\n", c.name())
		if c.Skipped {
			b.WriteString("This subcommand does not answer `--help` with usage yet, so it is not run here; it is on the\n")
			b.WriteString("gap list in `cmd/agent-deck/help_subcommand_readonly_test.go`. See its parent's help above.\n\n")
			continue
		}
		if c.Exit != 0 {
			fmt.Fprintf(&b, "`--help` exits %d.\n\n", c.Exit)
		}
		b.WriteString("```text\n")
		b.WriteString(strings.ReplaceAll(c.Help, "```", "'''"))
		b.WriteString("```\n\n")
	}
	return b.String()
}

func anchor(c *command) string {
	return "agent-deck-" + strings.Join(c.Path, "-")
}

func generatedHeader(title, what string) string {
	return fmt.Sprintf("<!-- GENERATED by tools/docsgen from %s. Do not edit; run `make docs`. -->\n\n# %s\n\n", what, title)
}
