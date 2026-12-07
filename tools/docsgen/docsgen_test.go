package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

const rootHelp = `Agent Deck v1.2.3

Usage: agent-deck [-p profile] [command]

Commands:
  (none)           Start the TUI
  add <path>       Add a new session
  list, ls         List all sessions
  session          Manage session lifecycle
  help             Show this help

Session Commands:
  session send <id> <msg>   Send a message
  session start <id>        Start a session
`

const sessionHelp = `Usage: agent-deck session <command> [options]

Commands:
  start <id>     Start a session
  send <id> <message>   Send a message (--wait)
  queue list <session>  List queued sends
`

const sendHelp = `Usage: agent-deck session send <id|title> <message> [options]

Options:
  -json
    	Output as JSON
  -no-wait
    	Don't wait
  -q	Quiet mode
`

func TestParseSubcommands(t *testing.T) {
	if got, want := parseSubcommands(rootHelp, nil), []string{"add", "list", "session"}; !reflect.DeepEqual(got, want) {
		t.Errorf("root: got %v, want %v", got, want)
	}
	if got, want := parseSubcommands(sessionHelp, []string{"session"}), []string{"start", "send", "queue"}; !reflect.DeepEqual(got, want) {
		t.Errorf("session: got %v, want %v", got, want)
	}
	usage := "Usage: agent-deck inbox <session-id>\n       agent-deck inbox drain [--json]\n       agent-deck inbox peek\n"
	if got, want := parseSubcommands(usage, []string{"inbox"}), []string{"drain", "peek"}; !reflect.DeepEqual(got, want) {
		t.Errorf("usage lines: got %v, want %v", got, want)
	}
}

func TestAliasesAndFlags(t *testing.T) {
	if got := aliasesIn(rootHelp); got["ls"] != "list" {
		t.Errorf("alias ls: got %v", got)
	}
	f := parseFlags(sendHelp)
	for _, want := range []string{"json", "no-wait", "q"} {
		if !f[want] {
			t.Errorf("flag %q not parsed from help (got %v)", want, f)
		}
	}
	if f["fake"] {
		t.Errorf("parsed a flag the help does not have")
	}
}

func TestScrubHelp(t *testing.T) {
	got := scrubHelp("Agent Deck v1.2.3   \nconfig at /tmp/h/.config\n", "/tmp/h", "1.2.3")
	want := "Agent Deck v<version>\nconfig at ~/.config\n"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestExtractInvocations(t *testing.T) {
	md := strings.Join([]string{
		"Run `agent-deck session send x hi` or `agent-deck list`.",
		"",
		"```bash",
		"agent-deck -p work session start x   # start it",
		"agent-deck launch . \\",
		"   -c claude",
		"# agent-deck not-a-command in a comment",
		"```",
		"",
		"```json",
		`{"cmd": "agent-deck bogus"}`,
		"```",
		"<!-- docsgen:ignore -->",
		"`agent-deck is already running` is an error message",
		"<!-- docsgen:ignore-start -->",
		"`agent-deck goal list`",
		"<!-- docsgen:ignore-end -->",
		"`.agent-deck/worktree-setup.sh` is a path and `x` agent-deck reads prose",
	}, "\n")
	var got []string
	for _, inv := range extractInvocations(md) {
		got = append(got, strings.Join(inv.Args, " "))
	}
	want := []string{"session send x hi", "list", "-p work session start x", "launch . -c claude"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

func testTree() *cliTree {
	cmds := []*command{
		{Path: nil, Help: rootHelp, Subs: []string{"add", "list", "session"}, Flags: parseFlags(rootHelp)},
		{Path: []string{"add"}, Help: "Usage: agent-deck add <path>\n  -c string\n    \ttool\n", Flags: map[string]bool{"c": true}},
		{Path: []string{"list"}, Help: "Usage: agent-deck list\n  -json\n", Flags: map[string]bool{"json": true}},
		{Path: []string{"session"}, Help: sessionHelp, Subs: []string{"start", "send", "queue"}, Flags: parseFlags(sessionHelp)},
		{Path: []string{"session", "send"}, Help: sendHelp, Flags: parseFlags(sendHelp)},
	}
	tr := newCLITree(cmds, []string{"claude", "codex"})
	tr.global = map[string]bool{"run-hooks": true}
	return tr
}

func TestCheckInvocation(t *testing.T) {
	tr := testTree()
	cases := []struct {
		args string
		want string // substring of the single problem, "" for none
	}{
		{"session send x hi --json", ""},
		{"-p work session send x hi --no-wait", ""},
		{"ls --json", ""},
		{"add . -c claude --run-hooks", ""},
		{"", ""},
		{"<command>", ""},
		{"session send x hi --fake", `has no flag "--fake"`},
		{"sesion list", `unknown command "sesion"`},
		{"session bogus x", `has no subcommand "bogus"`},
		{"session start x", ""}, // listed, no help node: accepted
		{"add . -c clade", "-c clade is not a built-in tool"},
	}
	for _, c := range cases {
		probs := tr.check(invocation{Args: strings.Fields(c.args)})
		switch {
		case c.want == "" && len(probs) != 0:
			t.Errorf("%q: unexpected problems %v", c.args, probs)
		case c.want != "" && (len(probs) != 1 || !strings.Contains(probs[0], c.want)):
			t.Errorf("%q: got %v, want one problem containing %q", c.args, probs, c.want)
		}
	}
}

func TestToolsTable(t *testing.T) {
	md := "intro\n\n| Tool | `-c` name | Level |\n|---|---|---|\n| **Claude** | `claude` | full |\n| **Custom** | your `[tools.<name>]` | x |\n| **Gone** | `gone` | x |\n\nafter\n"
	ids, err := toolsTableIDs(md)
	if err != nil {
		t.Fatal(err)
	}
	got := checkToolsTable([]string{"claude", "codex", "shell"}, ids)
	if len(got) != 2 || !strings.Contains(strings.Join(got, "\n"), `"codex" has no row`) || !strings.Contains(strings.Join(got, "\n"), "`-c gone`") {
		t.Errorf("got %v", got)
	}
}

func TestConfigBaseline(t *testing.T) {
	keys := []configKey{{Key: "theme"}, {Key: "ui.new_knob"}, {Key: "tools.<name>.command"}, {Key: "old.gap"}}
	ref := "| Key |\n|---|\n| `theme` |\n\n```toml\n[tools.x]\ncommand = \"y\"\n```\n"
	newGaps, stale := checkConfigBaseline(keys, ref, []string{"old.gap", "theme", "removed.key"})
	if !reflect.DeepEqual(newGaps, []string{"ui.new_knob"}) {
		t.Errorf("new gaps: got %v", newGaps)
	}
	if !reflect.DeepEqual(stale, []string{"theme", "removed.key"}) {
		t.Errorf("stale: got %v", stale)
	}
}

// fixture writes a minimal repo docsgen can run against.
func fixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	write := func(rel, content string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("internal/session/userconfig.go", `package session

import "example.com/x/internal/other"

type UserConfig struct {
	// Theme sets the color scheme.
	Theme string `+"`toml:\"theme,omitempty\"`"+`
	Tools map[string]ToolDef `+"`toml:\"tools,omitempty\"`"+`
	UI    *UISettings `+"`toml:\"ui\"`"+`
	Skip  string `+"`toml:\"-\"`"+`
	plain string
	_     other.T
}

type ToolDef struct {
	// Command runs the tool.
	Command string `+"`toml:\"command\"`"+`
}

type UISettings struct {
	Compact bool `+"`toml:\"compact\"`"+`
}
`)
	write("internal/session/builtins.go", `package session

func builtinTools() []builtinTool {
	return []builtinTool{{Name: "claude"}, {Name: "shell"}}
}
`)
	write("cmd/agent-deck/help_subcommand_readonly_test.go", `package main

var subcommandHelpGaps = map[string]string{"session danger": "runs for real"}
`)
	write("cmd/agent-deck/main.go", `package main

var commandRegistry = map[string]bool{"list": true, "session": true, "--version": true}

func extractProfileFlag(args []string) { _ = "--profile" }
`)
	write("docs/guide/tools.md", "| Tool | `-c` name | Level |\n|---|---|---|\n| Claude | `claude` | full |\n")
	write("skills/agent-deck/references/config-reference.md", "| Key | Description |\n|---|---|\n| `theme` | x |\n| `tools.<name>.command` | x |\n| `ui.compact` | x |\n")
	write("tools/docsgen/undocumented-config-keys.txt", "# baseline\n")
	write("README.md", "```bash\nagent-deck session send x hi --json\n```\n")
	// A fake agent-deck: a shell script that prints fixed help texts.
	write("bin/agent-deck", `#!/bin/sh
case "$*" in
  "version") echo "Agent Deck v9.9.9" ;;
  "--help") printf 'Agent Deck v9.9.9\n\nUsage: agent-deck [command]\n\nCommands:\n  list             List sessions\n  session          Manage sessions\n' ;;
  "list --help") printf 'Usage: agent-deck list\n  -json\n    \tJSON\n' ;;
  "session --help") printf 'Usage: agent-deck session <command>\n\nCommands:\n  send <id> <msg>  Send\n  danger           Ignores --help\n' ;;
  "session danger --help") : > "${0%/*}/danger-ran" ;;
  "session send --help") printf 'Usage: agent-deck session send <id> <msg>\n  -json\n    \tJSON\n'
    # PATH is empty under docsgen: shell builtins only.
    if [ -f "${0%/*}/extra-help" ]; then while IFS= read -r l; do printf '%s\n' "$l"; done < "${0%/*}/extra-help"; fi ;;
  *) echo "unknown" >&2; exit 2 ;;
esac
`)
	if err := os.Chmod(filepath.Join(root, "bin/agent-deck"), 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestCollectConfigKeys(t *testing.T) {
	root := fixture(t)
	keys, err := collectConfigKeys(root)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, k := range keys {
		got = append(got, k.Key)
	}
	want := []string{"theme", "tools", "tools.<name>.command", "ui", "ui.compact"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if keys[0].Doc != "sets the color scheme." {
		t.Errorf("doc: got %q", keys[0].Doc)
	}
}

// TestRunCatchesDrift is the end-to-end proof: generate, then a doc that
// uses a flag the binary lacks fails -check, a CLI change makes the
// generated reference stale, and regenerating turns it green again.
func TestRunCatchesDrift(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake binary is a shell script")
	}
	root := fixture(t)
	bin := filepath.Join(root, "bin/agent-deck")
	var out bytes.Buffer
	if err := run(&out, root, bin, false, ""); err != nil {
		t.Fatalf("generate: %v\n%s", err, out.String())
	}
	out.Reset()
	if err := run(&out, root, bin, true, ""); err != nil {
		t.Fatalf("check right after generate: %v\n%s", err, out.String())
	}

	// 1. A doc names a flag the binary does not have.
	readme := filepath.Join(root, "README.md")
	if err := os.WriteFile(readme, []byte("```bash\nagent-deck session send x hi --fake\n```\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := run(&out, root, bin, true, ""); err == nil || !strings.Contains(out.String(), `has no flag "--fake"`) {
		t.Fatalf("check missed a stale flag: err=%v\n%s", err, out.String())
	}

	// 2. The CLI gains the flag: now the generated reference is stale.
	// (docsgen runs the binary with a scrubbed environment, so the fake reads
	// its extra help text from a file next to it.)
	if err := os.WriteFile(filepath.Join(root, "bin/extra-help"), []byte("  -fake\n    \tnew flag\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := run(&out, root, bin, true, ""); err == nil || !strings.Contains(out.String(), "docs/reference/cli.md is out of date") {
		t.Fatalf("check missed a stale CLI reference: err=%v\n%s", err, out.String())
	}

	// 3. One command fixes it.
	out.Reset()
	if err := run(&out, root, bin, false, ""); err != nil {
		t.Fatalf("regenerate: %v\n%s", err, out.String())
	}
	out.Reset()
	if err := run(&out, root, bin, true, ""); err != nil {
		t.Fatalf("check after regenerate: %v\n%s", err, out.String())
	}
	if _, err := os.Stat(filepath.Join(root, "bin/danger-ran")); err == nil {
		t.Errorf("a command on the help gap list was run")
	}
	ref, _ := os.ReadFile(filepath.Join(root, cliRefPath))
	if !strings.Contains(string(ref), "-fake") || strings.Contains(string(ref), "9.9.9") {
		t.Errorf("reference should carry the new flag and no version:\n%s", ref)
	}
}

func TestConfigKeyAddedWithoutDocsFails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake binary is a shell script")
	}
	root := fixture(t)
	bin := filepath.Join(root, "bin/agent-deck")
	var out bytes.Buffer
	if err := run(&out, root, bin, false, ""); err != nil {
		t.Fatalf("generate: %v\n%s", err, out.String())
	}
	p := filepath.Join(root, "internal/session/userconfig.go")
	src, _ := os.ReadFile(p)
	src = bytes.Replace(src, []byte("type UISettings struct {\n"), []byte("type UISettings struct {\n\tNewKnob int `toml:\"new_knob\"`\n"), 1)
	if err := os.WriteFile(p, src, 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := run(&out, root, bin, false, ""); err == nil || !strings.Contains(out.String(), `config key "ui.new_knob"`) {
		t.Fatalf("an undocumented new key must fail even `make docs`: err=%v\n%s", err, out.String())
	}
}

func TestSiteLinks(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "docs/images"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "docs/images/tui.png"), []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}
	repo, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	l := &siteLinker{repo: repo, root: root, assets: map[string]bool{}, byPath: map[string]string{
		"docs/guide/install.md": "/guide/install/", "docs/guide/README.md": "/guide/", "README.md": "/",
	}}
	p := sitePage{src: "docs/guide/sessions.md"}
	in := strings.Join([]string{
		"# Sessions",
		"",
		"[Back to the README](../../README.md) . [Guide index](README.md)",
		"",
		"See [install](install.md#homebrew), [the plan](../plans/x.md), [site](https://example.com) and [top](#top).",
		"![tui](../images/tui.png) <img src=\"../images/tui.png\" width=\"9\">",
		"https://github.com/user-attachments/assets/0123abcd-0000-1111-2222-333344445555",
		"```bash",
		"[not a link](install.md)",
		"```",
	}, "\n")
	title, out := l.transformDoc(p, in)
	if title != "Sessions" {
		t.Errorf("title: %q", title)
	}
	for _, want := range []string{
		"(/guide/install/#homebrew)",
		"(" + repoBlob + "docs/plans/x.md)",
		"(https://example.com)", "(#top)",
		"![tui](/repo/docs/images/tui.png)", `<img src="/repo/docs/images/tui.png"`,
		`<video src="https://github.com/user-attachments/assets/0123abcd-0000-1111-2222-333344445555"`,
		"[not a link](install.md)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Back to the README") || strings.Contains(out, "# Sessions") {
		t.Errorf("back link or H1 not removed:\n%s", out)
	}
	if !l.assets["docs/images/tui.png"] {
		t.Errorf("image not queued for copying: %v", l.assets)
	}
}

func TestReadmeHero(t *testing.T) {
	in := "<div align=\"center\">\n\n# Agent Deck\n\n**One terminal for all your agents.**\n\n[badge](x)\n\n</div>\n\nBody text.\n"
	tag, rest := readmeHero(in)
	if tag != "One terminal for all your agents." || rest != "Body text.\n" {
		t.Errorf("got %q / %q", tag, rest)
	}
	if tag, rest := readmeHero("No header.\n"); tag != "" || rest != "No header.\n" {
		t.Errorf("no header: got %q / %q", tag, rest)
	}
}

// TestProbeNeverRunsLeafArguments: a word after a leaf command is an argument;
// the checker must not run `<leaf> <word> --help`, which could execute the
// command for real (review F2: `profile create fresh --help` created a profile).
func TestProbeNeverRunsLeafArguments(t *testing.T) {
	tr := testTree()
	var probed []string
	tr.probe = func(path []string) (string, bool) {
		probed = append(probed, strings.Join(path, " "))
		return "", false
	}
	tr.check(invocation{Args: strings.Fields("add fresh --json")})
	tr.check(invocation{Args: strings.Fields("session send fresh hi")})
	if len(probed) != 0 {
		t.Errorf("probed under a leaf: %v", probed)
	}
	tr.check(invocation{Args: strings.Fields("session exec x")})
	if !reflect.DeepEqual(probed, []string{"session exec"}) {
		t.Errorf("want one probe under a command with subcommands, got %v", probed)
	}
}

func TestRemoteForwarding(t *testing.T) {
	remoteHelp := "Usage: agent-deck remote <command> [options]\nRun commands: agent-deck remote <name> <command> [arguments]\n  Use remote exec <name> <command> when a name matches.\n\nCommands:\n  list   List remotes\n"
	cmds := []*command{
		{Path: nil, Help: rootHelp, Subs: []string{"session", "remote"}, Flags: parseFlags(rootHelp)},
		{Path: []string{"remote"}, Help: remoteHelp, Subs: []string{"list"}, Flags: map[string]bool{}},
		{Path: []string{"session"}, Help: sessionHelp, Subs: []string{"send"}, Flags: parseFlags(sessionHelp)},
		{Path: []string{"session", "send"}, Help: sendHelp, Flags: parseFlags(sendHelp)},
	}
	tr := newCLITree(cmds, nil)
	probed := 0
	tr.probe = func(path []string) (string, bool) { probed++; return "", false }
	if p := tr.check(invocation{Args: strings.Fields("remote NAME session send x hi --json")}); len(p) != 0 {
		t.Errorf("forwarded command flagged: %v", p)
	}
	if p := tr.check(invocation{Args: strings.Fields("remote lab session send x hi --fake")}); len(p) != 1 || !strings.Contains(p[0], `"agent-deck session send" has no flag "--fake"`) {
		t.Errorf("forwarded command not checked from the top: %v", p)
	}
	if probed != 0 {
		t.Errorf("a remote name was probed (would dial the remote)")
	}
	// A bare word after remote is asked about (aliases like "rm"); unknown
	// to the binary, it is a typo.
	if p := tr.check(invocation{Args: strings.Fields("remote lisst")}); len(p) != 1 || !strings.Contains(p[0], `no subcommand "lisst"`) {
		t.Errorf("bare typo after remote not caught: %v", p)
	}
}

func TestInlineIgnoreMarker(t *testing.T) {
	md := "- **tmux:** the `# agent-deck configuration` block <!-- docsgen:ignore -->\n- run `agent-deck list`\n"
	inv := extractInvocations(md)
	if len(inv) != 1 || strings.Join(inv[0].Args, " ") != "list" {
		t.Errorf("got %+v", inv)
	}
}

func TestCustomToolIsValidDashC(t *testing.T) {
	tr := testTree()
	docs := map[string]string{"a.md": "```toml\n[tools.my-agy]\n```\n```bash\nagent-deck add . -c my-agy\nagent-deck add . -c clade\n```\n"}
	got := tr.checkDocs(docs)
	if len(got) != 1 || !strings.Contains(got[0].Why, "-c clade") {
		t.Errorf("got %v", got)
	}
}

func TestSiteStagingStaysInRepo(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.png"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A linked file, and a linked parent directory (review round 2).
	if err := os.Symlink(filepath.Join(outside, "secret.png"), filepath.Join(root, "docs", "link.png")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "docs", "images")); err != nil {
		t.Fatal(err)
	}
	repo, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer repo.Close()
	l := &siteLinker{repo: repo, root: root, assets: map[string]bool{}, byPath: map[string]string{}}
	for _, target := range []string{"/x/../../secret.png", "../../secret.png", "link.png", "images/secret.png", "/docs/images/secret.png"} {
		if got := l.rewrite("docs/page.md", target, true); strings.HasPrefix(got, "/repo/") {
			t.Errorf("%s staged as %s", target, got)
		}
	}
	if len(l.assets) != 0 {
		t.Errorf("assets queued: %v", l.assets)
	}
	for _, rel := range []string{"docs/link.png", "docs/images/secret.png"} {
		if _, err := readRepoFile(repo, rel); err == nil {
			t.Errorf("readRepoFile(%s) read outside the repository", rel)
		}
	}
}

func TestHeadingPlaceholdersStayText(t *testing.T) {
	for in, want := range map[string]string{
		"## [remotes.<name>] Talkback":               "## [remotes.&lt;name&gt;] Talkback",
		"### `-c \"claude <subcommand>\"` rewritten": "### `-c \"claude <subcommand>\"` rewritten",
		"## Plain heading":                           "## Plain heading",
	} {
		if got := escapeHeadingPlaceholders(in); got != want {
			t.Errorf("escapeHeadingPlaceholders(%q) = %q, want %q", in, got, want)
		}
	}
	l := &siteLinker{byPath: map[string]string{}, assets: map[string]bool{}}
	_, out := l.transformDoc(sitePage{src: "x.md", title: "X"}, "## [a.<name>] B\n\n```\n# <keep> in fence\n```\n")
	if !strings.Contains(out, "## [a.&lt;name&gt;] B") || !strings.Contains(out, "# <keep> in fence") {
		t.Errorf("got %q", out)
	}
}

func TestLatestRelease(t *testing.T) {
	cl := "# Changelog\n\n## [Unreleased]\n\n- wip\n\n## [1.16.42] - 2026-11-29\n\n### Highlights\n\n## [1.16.41] - 2026-11-28\n"
	v, d, ok := latestRelease(cl)
	if !ok || v != "1.16.42" || d != "2026-11-29" {
		t.Errorf("got %q %q %v", v, d, ok)
	}
	if _, _, ok := latestRelease("# Changelog\n\n## [Unreleased]\n"); ok {
		t.Error("found a release in a changelog without one")
	}
}

func TestStageSiteRefusesNonEmptyDir(t *testing.T) {
	out := t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "stale.html"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := stageSite(t.TempDir(), out); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Errorf("got %v", err)
	}
}

func TestBaselineMayOnlyShrink(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "base.txt")
	head := filepath.Join(dir, "head.txt")
	if err := os.WriteFile(base, []byte("# header\na.b\nc.d\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(head, []byte("# header\nc.d\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkBaselineGrowth(head, base); err != nil {
		t.Errorf("shrinking failed: %v", err)
	}
	if err := os.WriteFile(head, []byte("# header\nc.d\nnew.key\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkBaselineGrowth(head, base); err == nil || !strings.Contains(err.Error(), "new.key") {
		t.Errorf("growth not caught: %v", err)
	}
}

// TestConfigKeyNeedsRowOrAssignment: a key is documented only by a table row
// naming it or an uncommented "key =" line under its TOML header; prose and
// commented-out lines do not count (review round 3, medium).
func TestConfigKeyNeedsRowOrAssignment(t *testing.T) {
	ref := strings.Join([]string{
		"## [claude] Section",
		"",
		"The default model is set elsewhere, and so is the wrapper command.", // prose: model, command
		"",
		"```toml",
		"[claude]",
		"config_dir = \"~/.claude\"",
		"# vim_mode = true", // commented out
		"```",
		"",
		"| Key | Type |",
		"|-----|------|",
		"| `env_file` | string |",
		"",
		"## [tools.*] Section",
		"",
		"| `<name>.command` | string |",
		"",
		"## Notes",
		"",
		"| `<x>` | a placeholder row outside any key's section |",
		"",
		"## Top-Level",
		"",
		"| `theme` | string |",
		"",
		"Elsewhere a `command` row for another table:",
		"",
		"| `command` | string |",
		"",
		"```toml",
		"[mcps.exa]",
		"url = \"https://x\"",
		"```",
	}, "\n")
	keys := []configKey{
		{Key: "claude.model"}, {Key: "claude.command"}, {Key: "claude.vim_mode"}, // prose / commented: missing
		{Key: "claude.config_dir"}, {Key: "claude.env_file"}, // TOML line / row: documented
		{Key: "tools.<name>.command"}, {Key: "theme"}, // placeholder row / top-level row
		{Key: "crush.command"},              // only a bare "command" row elsewhere: missing
		{Key: "mcps.<name>.url"},            // under its header [mcps.exa]: documented
		{Key: "mcps"}, {Key: "mcps.<name>"}, // tables: documented through a child
		{Key: "colour"}, // top-level: a "<x>" placeholder row does not name it
	}
	got := undocumentedKeys(keys, ref)
	want := []string{"claude.model", "claude.command", "claude.vim_mode", "crush.command", "colour"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
