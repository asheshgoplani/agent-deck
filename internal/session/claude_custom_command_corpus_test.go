package session

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// customCommandCase is one session shape built by main's builder and by this
// one. Every case that is not a one-word Claude wrapper must build exactly
// what main builds, on first launch, restart, restart fresh, fork and
// sandboxed fork.
type customCommandCase struct{ tool, command, wrapper string }

// customCommandCorpus holds every custom command shape from the five review
// rounds of #3575: wrappers with arguments and selectors, selector
// lookalikes, an option terminator, env/timeout/nice/exec launcher prefixes,
// sh -c and bash -c, lists, pipes, redirections, variables, globs, braces,
// quotes and a path with spaces.
var customCommandCorpus = func() []customCommandCase {
	const other = "aaaabbbb-cccc-4000-8000-111122223333"
	var cases []customCommandCase
	for _, c := range []string{
		"wrap-claude --gateway A",
		"wrap-claude --gateway 'team A'",
		"wrap-claude --session-id existing",
		"wrap-claude --resume parent --fork-session",
		"my-claude-wrapper --session-id abc-123 --dangerously-skip-permissions",
		"wrap-claude --gateway A --resume " + other,
		"wrap-claude --gateway A --resume=" + other,
		"wrap-claude --gateway A -r " + other,
		"wrap-claude --gateway A --session-id " + other,
		"wrap-claude --gateway A --session-id=" + other,
		"wrap-claude --gateway A -c",
		"wrap-claude --gateway A --continue --verbose",
		"wrap-claude --gateway A -r",
		"wrap-claude --gateway A --resume " + other + " --fork-session",
		"wrap-claude --fork-session --gateway B --resume 'Parent work'",
		"wrap-claude --gateway A --resume parent-work -- 'initial prompt'",
		"wrap-claude -read-only",
		"wrap-claude --gateway A -read-only",
		"wrap-claude -rc",
		"wrap-claude -r" + other,
		"wrap-claude -cx",
		"wrap-claude --gateway A -- --fork-session",
		"wrap-claude --gateway A -- --session-id " + other,
		"wrap-claude --gateway A --session-id X",
		"env FOO=1 wrap-claude --gateway A -- 'p q'",
		"env -- wrap-claude --gateway A",
		"env FOO=1 wrap-claude",
		"FOO=1 wrap-claude",
		"env -u FOO wrap-claude --gateway A",
		"/usr/bin/env wrap-claude",
		`bash -c 'wrap-claude --gateway A "$@"' wrap`,
		`sh -c 'wrap-claude --gateway A "$@"' wrap`,
		`bash -c 'exec wrap-claude remote-control --name X'`,
		`/usr/bin/env bash -c 'wrap-claude --gateway A "$@"' wrap`,
		`env -u FOO bash -c 'wrap-claude --gateway A "$@"' wrap`,
		`timeout 600 bash -c 'wrap-claude --gateway A "$@"' wrap`,
		`nice -n 5 bash -c 'wrap-claude --gateway A "$@"' wrap`,
		`exec bash -c 'wrap-claude --gateway A "$@"' wrap`,
		`command bash -c 'wrap-claude --gateway A "$@"' wrap`,
		"timeout 600 wrap-claude",
		"nice -n 5 wrap-claude",
		"$WRAPDIR/wrap-claude",
		"${WRAPDIR}/wrap-claude",
		`"$WRAPDIR"/wrap-claude`,
		"$HOME/w/wrap-claude-$WRAPSUFFIX",
		"wrap-claude-$WRAPSUFFIX",
		`$(printf %s "$WRAPDIR")/wrap-claude`,
		"`which wrap-claude`",
		"wrap-claude{,-backup}",
		"wrap-claude*",
		"~user/wrap-claude",
		"'wrap-claude'",
		`wrap\ claude`,
		"'/opt/team tools/wrap-claude'",
		"'/opt/team tools/wrap-claude' --session-id=abc-123",
		"wrap-claude team's $(echo injected)",
		"wrap-claude;date",
		"wrap-claude&&date",
		"wrap-claude|cat",
		"wrap-claude>out",
		"wrap-claude&",
		"wrap-claude --gateway A | tee log",
		"tail -f ~/.claude/log",
		"/opt/claude/tools/unrelated",
		"cd project && exec claude",
		"claude --model x",
		"cdw",
		"proxy --gateway A",
		// Relative paths, bare names and trailing-slash paths are never
		// managed wrappers: they too build as on main.
		"wrap-claude",
		"claude-gw",
		"My-Claude.sh",
		"./wrap-claude",
		"bin/wrap-claude",
		"../bin/claude-gw",
		"link/../wrap-claude",
		"claude/",
		"/opt/claude/",
		"/opt/bin/claude-gw/",
		"~/bin/claude-gw/",
	} {
		cases = append(cases, customCommandCase{tool: "claude", command: c})
	}
	// The CLI stores `-c "wrap-claude --gateway A"` as the word plus a
	// {command} wrapper (resolveSessionCommand); that stays main's too.
	return append(cases,
		customCommandCase{tool: "claude", command: "wrap-claude", wrapper: "{command} --gateway A"},
		customCommandCase{tool: "claude", command: "wrap-claude", wrapper: "nice {command}"},
		customCommandCase{tool: "gateway", command: "proxy"},
		customCommandCase{tool: "gateway", command: "proxy --gateway A"},
	)
}()

// buildCustomCommandCorpus builds every corpus case in every launch state
// and returns the commands with run-specific paths and ids normalized.
func buildCustomCommandCorpus(t *testing.T) map[string]string {
	t.Helper()
	home := withIsolatedHomeAndConfig(t, `
[tools.gateway]
compatible_with = "claude"
command = "proxy"
`)
	const (
		ownID    = "aaaabbbb-cccc-4000-8000-444455556666"
		parentID = "aaaabbbb-cccc-4000-8000-777788889999"
	)
	out := map[string]string{}
	host := regexp.MustCompile(`- host: [^\\']*`)
	uuid := regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	for n, tc := range customCommandCorpus {
		dir := t.TempDir()
		newInst := func() *Instance {
			inst := NewInstance("worker", dir)
			inst.ID = "corpus-instance"
			inst.Tool, inst.Command, inst.Wrapper = tc.tool, tc.command, tc.wrapper
			require.NoError(t, inst.SetClaudeOptions(&ClaudeOptions{Model: "managed-model", SkipPermissions: true}))
			return inst
		}
		norm := func(cmd string) string {
			cmd = strings.ReplaceAll(cmd, dir, "<DIR>")
			cmd = strings.ReplaceAll(cmd, home, "<HOME>")
			// The default group is named after the test's temp root.
			cmd = strings.ReplaceAll(cmd, filepath.Base(filepath.Dir(home)), "<GROUP>")
			cmd = strings.ReplaceAll(cmd, ownID, "<OWN>")
			cmd = strings.ReplaceAll(cmd, parentID, "<PARENT>")
			cmd = uuid.ReplaceAllString(cmd, "<NEW>")
			// The sandboxed identity text names the container's host.
			cmd = host.ReplaceAllString(cmd, "- host: <HOST>")
			// Two fixed preludes every case shares, shortened losslessly.
			cmd = strings.ReplaceAll(cmd, "export COLORFGBG='15;0' && unset TELEGRAM_STATE_DIR TELEGRAM_BOT_TOKEN && unset CLAUDE_JOB_DIR && ", "<ENV>")
			return strings.ReplaceAll(cmd, "export AGENTDECK_PROFILE=default; export AGENTDECK_RESOLVED_CONFIG_DIR=<HOME>/.claude; export AGENTDECK_RESOLVED_GROUP=<GROUP>; export AGENTDECK_RESOLVED_SOURCE=default; ", "<EXPORTS>")
		}
		key := func(state string) string {
			return fmt.Sprintf("%03d %s %q wrapper=%q: %s", n, tc.tool, tc.command, tc.wrapper, state)
		}

		inst := newInst()
		out[key("first-launch")] = norm(inst.buildClaudeCommand(inst.Command)) + "\nCommand=" + norm(inst.Command) + "\nName=" + inst.ClaudeLaunchName()

		for _, state := range []string{"verified-with-data", "verified-no-data", "refused", "empty"} {
			inst := newInst()
			switch state {
			case "verified-with-data":
				inst.ClaudeSessionID = ownID
				inst.markClaudeSessionIDVerified()
				writeCorpusTranscript(t, inst, ownID)
			case "verified-no-data":
				inst.ClaudeSessionID = ownID
				inst.markClaudeSessionIDVerified()
			case "refused":
				inst.markClaudeSessionIDFromDiskScan(ownID)
			}
			out[key("restart/"+state)] = norm(inst.buildClaudeResumeCommand()) + "\nCommand=" + norm(inst.Command)
		}

		inst = newInst()
		inst.ClaudeSessionID = ownID
		inst.markClaudeSessionIDVerified()
		out[key("restart-fresh")] = norm(inst.buildClaudeLaunchCommand(inst.Command, "", true)) + "\nCommand=" + norm(inst.Command)

		inst = newInst()
		inst.ClaudeSessionID = parentID
		inst.markClaudeSessionIDVerified()
		inst.ClaudeDetectedAt = time.Now()
		child, fork, err := inst.CreateForkedInstanceWithOptions("child", "", nil)
		if err != nil {
			out[key("fork")] = "error: " + err.Error()
			continue
		}
		childID := child.ID
		child.ID = "corpus-child"
		normChild := func(cmd string) string { return norm(strings.ReplaceAll(cmd, childID, "corpus-child")) }
		out[key("fork")] = normChild(fork) + "\nCommand=" + normChild(child.Command) + "\nStart=" + normChild(child.consumeForkStartCommand())
		out[key("fork/restart")] = normChild(child.buildClaudeResumeCommand()) + "\nCommand=" + normChild(child.Command)

		// session fork --sandbox (and the TUI) on main: build the fork with
		// nil options, then give it the sandbox.
		inst = newInst()
		inst.ClaudeSessionID = parentID
		inst.markClaudeSessionIDVerified()
		inst.ClaudeDetectedAt = time.Now()
		child, fork, err = inst.CreateForkedInstanceWithOptions("child", "", nil)
		if err != nil {
			out[key("sandbox-fork")] = "error: " + err.Error()
			continue
		}
		child.Sandbox = NewSandboxConfig("")
		childID = child.ID
		child.ID = "corpus-child"
		opts := "nil"
		if o := child.GetClaudeOptions(); o != nil {
			opts = string(child.ToolOptionsJSON)
		}
		out[key("sandbox-fork")] = normChild(fork) + "\nCommand=" + normChild(child.Command) + "\nStart=" + normChild(child.consumeForkStartCommand()) + "\nOptions=" + opts
		out[key("sandbox-fork/restart")] = normChild(child.buildClaudeResumeCommand()) + "\nCommand=" + normChild(child.Command)
	}
	return out
}

func writeCorpusTranscript(t *testing.T, inst *Instance, id string) {
	t.Helper()
	resolved := inst.ProjectPath
	if r, err := filepath.EvalSymlinks(resolved); err == nil {
		resolved = r
	}
	dir := filepath.Join(GetClaudeConfigDir(), "projects", ConvertToClaudeDirName(resolved))
	require.NoError(t, os.MkdirAll(dir, 0o755))
	line := `{"type":"user","sessionId":"` + id + `","cwd":"` + resolved + `","message":{"role":"user","content":"hi"}}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte(line+"\n"), 0o644))
}

// execStrips are newer than the golden: every exec of the plain claude binary, never of a
// custom command, carries the env strips, so they are left out on both sides.
var execStrips = regexp.MustCompile(`([ >])env (-u [A-Z_]+ )+claude `)

// Every custom command that is not a one-word Claude wrapper builds exactly
// what main (aa270d34) builds. testdata/claude_custom_command_main.golden.json
// is the output of buildCustomCommandCorpus on main.
func TestCustomClaudeCommandsBuildAsOnMain(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "claude_custom_command_main.golden.json"))
	require.NoError(t, err)
	var want map[string]string
	require.NoError(t, json.Unmarshal(data, &want))
	got := buildCustomCommandCorpus(t)
	require.Len(t, got, len(want), "corpus and main golden differ in size")
	keys := make([]string, 0, len(want))
	for k := range want {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		g, ok := got[k]
		require.True(t, ok, "missing %s", k)
		if g, w := execStrips.ReplaceAllString(g, "${1}claude "), execStrips.ReplaceAllString(want[k], "${1}claude "); g != w {
			t.Errorf("%s\n main: %s\n head: %s", k, want[k], g)
		}
	}
}
