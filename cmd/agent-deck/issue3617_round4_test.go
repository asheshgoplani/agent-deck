package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3617, review round 4. The ownership rule is unchanged in shape
// (count the agents on the path; the owner is the launched agent, proven by
// pid + start identity; unknown never drains synchronously), and:
//
//   - A: "unknown" is a visible, lossless delay: the records are never swept,
//     the parent's wake line names the drain, session show / status report
//     inbox_deferred_<reason> with the cure;
//   - B: the pane's own Claude is proven in the real setups: restarted by
//     hand in the pane's shell (round 6: no longer; the refresh that did
//     it was removed, and a hand restart is a visible deferral), too old to
//     set CLAUDE_PID (its live record, when it is the only agent), and under
//     a tmux server whose environment carries CLAUDE_PROJECT_DIR;
//   - C: the unattended guards fail safe: an unknown hook may set an
//     unattended turn origin and clear only the one its own session id set;
//   - D: a child that marks nothing, started from the parent's hook
//     command, is still taken for the parent (pinned residual).

var own3617r4 = paneProc{entrypoint: "cli", sessionID: p3617Own}

func prompt3617r4(sid string) string { return paneHook3617("UserPromptSubmit", sid, ownPrompt3617) }

// runCLI3617 runs the real binary with the fake pane's state.
func runCLI3617(t *testing.T, home string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command(channelsCLIBinary(t), args...)
	cmd.Env = agentDeckTestEnv(home, []string{"AGENTDECK_NO_CHILDREN_CONTEXT=1"})
	out, err := cmd.Output()
	if err != nil {
		stderr := ""
		if ee, ok := err.(*exec.ExitError); ok {
			stderr = string(ee.Stderr)
		}
		t.Fatalf("agent-deck %v: %v\n%s\n%s", args, err, out, stderr)
	}
	return out
}

// deferredReason3617 is the reason in the instance's inbox-deferred marker
// (the hook handler's file in the hooks dir), or "".
func deferredReason3617(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(getHooksDir(), p3617Instance+".inbox-deferred"))
	if err != nil {
		return ""
	}
	first, _, _ := strings.Cut(string(data), "\n")
	return strings.TrimSpace(first)
}

// showDeferred3617 is session show --json's inbox_deferred object (nil when
// absent).
func showDeferred3617(t *testing.T, home string) map[string]any {
	t.Helper()
	var show map[string]any
	out := runCLI3617(t, home, "session", "show", "--json", p3617Instance)
	if err := json.Unmarshal(out, &show); err != nil {
		t.Fatalf("session show --json: %v\n%s", err, out)
	}
	d, _ := show["inbox_deferred"].(map[string]any)
	return d
}

// statusDeferred3617 is status -v --json's inbox_deferred for the instance.
func statusDeferred3617(t *testing.T, home string) string {
	t.Helper()
	var st struct {
		Sessions []struct {
			ID            string `json:"id"`
			InboxDeferred string `json:"inbox_deferred"`
		} `json:"sessions"`
	}
	out := runCLI3617(t, home, "status", "-v", "--json")
	if err := json.Unmarshal(out, &st); err != nil {
		t.Fatalf("status -v --json: %v\n%s", err, out)
	}
	for _, s := range st.Sessions {
		if s.ID == p3617Instance {
			return s.InboxDeferred
		}
	}
	t.Fatalf("status -v --json lists no row for the instance:\n%s", out)
	return ""
}

// Round 4, fable 1 / claude F3 (decision A). An unknown turn edge of the
// pane (no launch receipt) drains nothing; the deferral is reported with its
// reason and cure, the records survive the TTL sweep, and the owner's next
// proven prompt delivers them and ends the deferral.
func TestIssue3617_DeferredInboxIsVisibleAndKept(t *testing.T) {
	home := setupPane3617(t)
	bindStored3617(t, p3617Own)
	queue3617(t, "waits-visibly", true)
	out := hookInPane(t, home, paneOpts{chain: []paneProc{own3617r4}, receipt: "none", payload: prompt3617r4(p3617Own)})
	requireKept3617(t, out, "waits-visibly", "an unknown prompt (no launch receipt)")

	d := showDeferred3617(t, home)
	if d == nil {
		t.Fatal("session show --json does not report the deferred inbox")
	}
	if d["state"] != "inbox_deferred_no_launch_receipt" {
		t.Fatalf("session show inbox_deferred.state = %v, want inbox_deferred_no_launch_receipt", d["state"])
	}
	if cure, _ := d["cure"].(string); !strings.Contains(cure, "restart this session through Agent Deck") {
		t.Fatalf("session show inbox_deferred.cure = %q", cure)
	}
	if d["drain"] != "agent-deck inbox drain --json "+p3617Instance {
		t.Fatalf("session show inbox_deferred.drain = %v", d["drain"])
	}
	if got := statusDeferred3617(t, home); got != "inbox_deferred_no_launch_receipt" {
		t.Fatalf("status -v --json inbox_deferred = %q", got)
	}

	time.Sleep(20 * time.Millisecond)
	if _, err := session.SweepInboxByTTL(time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if !session.InboxHasPending(p3617Instance) {
		t.Fatal("the TTL sweep deleted the records of a deferred instance")
	}

	out = hookInPaneChain(t, home, []paneProc{own3617r4}, "", prompt3617r4(p3617Own))
	requireDrained3617(t, out, "waits-visibly", "the owner's next proven prompt")
	if d := showDeferred3617(t, home); d != nil {
		t.Fatalf("the owner's proven prompt must end the deferral, session show still has %v", d)
	}
	// Control: without a deferral the sweep applies again.
	queue3617(t, "swept-normally", false)
	time.Sleep(20 * time.Millisecond)
	if _, err := session.SweepInboxByTTL(time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if session.InboxHasPending(p3617Instance) {
		t.Fatal("control: an instance that is not deferred is swept as before")
	}
}

// Round 4, fable probe E / claude P4 (decision B). A CLAUDE_PROJECT_DIR in
// the pane's environment (a tmux server started from a Claude hook or MCP
// server, or a user's export) is inherited, not evidence either way: the
// pane's own Claude, whose hook command gets its own CLAUDE_PROJECT_DIR,
// drains; a child the inherited value would otherwise vouch for does not.
func TestIssue3617_LeakedProjectDirInPaneEnv(t *testing.T) {
	const leaked = "/tmp/outer-project-3617"
	t.Run("own Claude drains", func(t *testing.T) {
		home := setupPane3617(t)
		bindStored3617(t, p3617Own)
		queue3617(t, "own-despite-pd", true)
		out := hookInPane(t, home, paneOpts{chain: []paneProc{own3617r4}, leakProjectDir: leaked, payload: prompt3617r4(p3617Own)})
		requireDrained3617(t, out, "own-despite-pd", "the pane's own Claude under a leaked CLAUDE_PROJECT_DIR")
	})
	t.Run("own Claude Stop drains", func(t *testing.T) {
		home := setupPane3617(t)
		bindStored3617(t, p3617Own)
		queue3617(t, "own-stop-despite-pd", true)
		out := hookInPane(t, home, paneOpts{chain: []paneProc{own3617r4}, leakProjectDir: leaked,
			payload: paneHook3617("Stop", p3617Own, `,"stop_hook_active":false`)})
		requireDrained3617(t, out, "own-stop-despite-pd", "the pane's own Claude's Stop under a leaked CLAUDE_PROJECT_DIR")
	})
	for name, chain := range map[string][]paneProc{
		"marker-less child from a Bash tool": {own3617r4, {comm: "bash", noRecord: true, spawn: "bash"}, {comm: "claude", oldAgent: true, noRecord: true}},
		"headless child from a Bash tool":    {own3617r4, {comm: "bash", noRecord: true, spawn: "bash"}, {entrypoint: "sdk-cli", sessionID: p3617Child}},
	} {
		t.Run(name, func(t *testing.T) {
			home := setupPane3617(t)
			bindStored3617(t, p3617Own)
			queue3617(t, "parent-only-pd", true)
			for _, sid := range []string{p3617Child, p3617Own} {
				out := hookInPane(t, home, paneOpts{chain: chain, leakProjectDir: leaked, payload: prompt3617r4(sid)})
				requireKept3617(t, out, "parent-only-pd", name+" under a leaked CLAUDE_PROJECT_DIR")
			}
		})
	}
	// Residual: when the leaked value IS the project dir Claude gives its
	// hooks, nothing tells a hook command from a Bash tool call. The owner
	// is then unknown: visible, with the cure, never drained by guess.
	t.Run("leaked value equal to the hook's stays unknown and visible", func(t *testing.T) {
		home := setupPane3617(t)
		bindStored3617(t, p3617Own)
		queue3617(t, "own-same-pd", true)
		out := hookInPane(t, home, paneOpts{chain: []paneProc{own3617r4}, leakProjectDir: "/tmp/project-3617", payload: prompt3617r4(p3617Own)})
		requireKept3617(t, out, "own-same-pd", "the own Claude when the leaked CLAUDE_PROJECT_DIR equals its hooks'")
		if got := deferredReason3617(t); got != "not_spawned_as_hook" {
			t.Fatalf("the deferral must be recorded as not_spawned_as_hook, got %q", got)
		}
	})
}

// Round 4, fable probe F / claude "started after the spawn window"
// (decision B), revised in round 6: the receipt refresh is removed. A
// Claude restarted by hand in the pane's shell (the receipt names only the
// shell), also after the Claude proven earlier in this receipt generation
// exited, is unknown: it drains nothing, is not added to the receipt, and
// its wait is a visible deferral whose cure is a restart through Agent
// Deck. A process that is not the pane root's direct child is not added
// either, and a child Claude under the restarted one is still foreign.
func TestIssue3617_OwnClaudeRestartedByHandInPane(t *testing.T) {
	shell := paneProc{comm: "bash", noRecord: true}
	t.Run("visible deferral with its cure", func(t *testing.T) {
		home := setupPane3617(t)
		bindStored3617(t, p3617Own)
		queue3617(t, "own-relaunch", true)
		// The Claude proven earlier in this receipt generation exited (its
		// pid now names another process).
		gone := func([]int) { writeOwnerProven3617(t, os.Getpid(), "1") }
		out := hookInPane(t, home, paneOpts{chain: []paneProc{shell, own3617r4}, receipt: "leader-only", payload: prompt3617r4(p3617Own), beforeGo: gone})
		requireKept3617(t, out, "own-relaunch", "the pane's Claude restarted by hand")
		if n := receiptMembers3617(t); n != 0 {
			t.Fatalf("the restarted Claude was added to the receipt (%d members): a refresh ran", n)
		}
		requireVisibleDeferral3617r6(t, "the pane's Claude restarted by hand")
		out = hookInPane(t, home, paneOpts{chain: []paneProc{shell, own3617r4}, receipt: "leader-only", beforeGo: gone,
			payload: paneHook3617("Stop", p3617Own, `,"stop_hook_active":false`)})
		requireKept3617(t, out, "own-relaunch", "the restarted Claude's Stop")
		requireVisibleDeferral3617r6(t, "the restarted Claude's Stop")
	})
	t.Run("not the pane root's direct child", func(t *testing.T) {
		home := setupPane3617(t)
		bindStored3617(t, p3617Own)
		queue3617(t, "not-direct", true)
		out := hookInPane(t, home, paneOpts{chain: []paneProc{shell, {comm: "sh", noRecord: true}, own3617r4}, receipt: "leader-only", payload: prompt3617r4(p3617Own)})
		requireKept3617(t, out, "not-direct", "a Claude two processes below the pane root, never attributed")
		if n := receiptMembers3617(t); n != 0 {
			t.Fatalf("a process that is not the pane root's direct child was added to the receipt (%d members)", n)
		}
	})
	t.Run("child under the restarted Claude", func(t *testing.T) {
		home := setupPane3617(t)
		bindStored3617(t, p3617Own)
		queue3617(t, "parent-only-relaunch", true)
		for _, sid := range []string{p3617Child, p3617Own} {
			out := hookInPane(t, home, paneOpts{chain: []paneProc{shell, own3617r4, {comm: "bash", noRecord: true}, {entrypoint: "sdk-cli", sessionID: sid}},
				receipt: "leader-only", payload: prompt3617r4(sid)})
			requireKept3617(t, out, "parent-only-relaunch", "a headless child of the restarted Claude")
		}
		if n := receiptMembers3617(t); n != 0 {
			t.Fatalf("a foreign hook refreshed the receipt (%d members)", n)
		}
	})
}

// receiptMembers3617 counts the members of the instance's launch receipt.
func receiptMembers3617(t *testing.T) int {
	t.Helper()
	path, err := session.LaunchReceiptPathForTest(p3617Instance)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var r struct {
		Members []json.RawMessage `json:"members"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatal(err)
	}
	return len(r.Members)
}

// Round 4, fable probe G / claude "Claude older than 2.1.335" (decision B).
// A Claude too old to set CLAUDE_PID is the owner when its live record names
// the receipt's process and it is the only agent on the path. Without a live
// record, or when it is not the launched process, it is unknown; children of
// it are never the owner.
func TestIssue3617_OlderClaudeProvenByItsLiveRecord(t *testing.T) {
	old := paneProc{entrypoint: "cli", sessionID: p3617Own, oldAgent: true}
	for name, o := range map[string]paneOpts{
		"pane root":         {chain: []paneProc{old}},
		"wrapped launch":    {chain: []paneProc{{comm: "bash", noRecord: true}, old}},
		"through a shell":   {chain: []paneProc{old, {comm: "sh", noRecord: true, spawn: "hook"}}},
		"leaked CLAUDE_PID": {chain: []paneProc{old}, leakPID: true},
	} {
		for _, ev := range []string{"UserPromptSubmit", "Stop"} {
			t.Run("owner/"+name+"/"+ev, func(t *testing.T) {
				home := setupPane3617(t)
				bindStored3617(t, p3617Own)
				queue3617(t, "old-own", true)
				extra := map[string]string{"UserPromptSubmit": ownPrompt3617, "Stop": `,"stop_hook_active":false`}[ev]
				o.payload = paneHook3617(ev, p3617Own, extra)
				out := hookInPane(t, home, o)
				requireDrained3617(t, out, "old-own", "the pane's own older Claude ("+name+")")
			})
		}
	}
	for name, o := range map[string]paneOpts{
		"no record":                          {chain: []paneProc{{oldAgent: true, noRecord: true}}},
		"record without procStart":           {chain: []paneProc{{entrypoint: "cli", sessionID: p3617Own, oldAgent: true, noProcStart: true}}},
		"not the launched process":           {chain: []paneProc{old}, receipt: "other"},
		"marker-less child from a Bash tool": {chain: []paneProc{old, {comm: "bash", noRecord: true, spawn: "bash"}, {comm: "claude", oldAgent: true, noRecord: true}}},
		"older child with a record":          {chain: []paneProc{old, {comm: "bash", noRecord: true, spawn: "bash"}, {entrypoint: "sdk-cli", sessionID: p3617Child, oldAgent: true}}},
		"modern child with no record":        {chain: []paneProc{old, {comm: "bash", noRecord: true, spawn: "bash"}, {comm: "claude", noRecord: true}}},
	} {
		t.Run("not owner/"+name, func(t *testing.T) {
			home := setupPane3617(t)
			bindStored3617(t, p3617Own)
			queue3617(t, "old-kept", true)
			for _, sid := range []string{p3617Child, p3617Own} {
				o.payload = prompt3617r4(sid)
				out := hookInPane(t, home, o)
				requireKept3617(t, out, "old-kept", name)
			}
		})
	}
}

// Round 4, claude F3 (a) (decision C). The unattended guards fail safe: an
// unknown hook's heartbeat or order prompt SETS the turn origin (so the
// permission prompt is denied and "jobs can't make jobs" holds), and an
// unknown hook clears only an origin its own session id set, never one
// another conversation set. It still never gets the DSP allow.
func TestIssue3617_UnknownHookSetsUnattendedOriginFailSafe(t *testing.T) {
	setup3617(t)
	bindStored3617(t, p3617Own)
	t.Setenv("AGENTDECK_DSP_MODE", "1")
	const other = "dddddddd-3617-4000-8000-0000000000d1"

	_ = hook3617(t, "UserPromptSubmit", p3617Child, heartbeat3617)
	if got := session.LoadTurnOrigin(p3617Instance); got != session.TurnOriginHeartbeat {
		t.Fatalf("an unknown heartbeat prompt must set the unattended origin, got %q", got)
	}
	if out := permission3617(t, p3617Child); !strings.Contains(out, `"behavior":"deny"`) || strings.Contains(out, `"permissionDecision":"allow"`) {
		t.Fatalf("an unknown unattended turn's permission prompt must be denied, hook printed %q", out)
	}
	_ = hook3617(t, "UserPromptSubmit", other, `,"prompt":"attended"`)
	_ = hook3617(t, "SessionStart", other, `,"source":"startup"`)
	_ = hook3617(t, "Stop", other, `,"stop_hook_active":false`)
	if got := session.LoadTurnOrigin(p3617Instance); got != session.TurnOriginHeartbeat {
		t.Fatalf("an unknown hook of another conversation cleared the origin (now %q)", got)
	}
	_ = stop3617(t, p3617Child)
	if got := session.LoadTurnOrigin(p3617Instance); got != "" {
		t.Fatalf("an unknown hook's Stop must clear the origin its own session id set, got %q", got)
	}

	_ = hook3617(t, "UserPromptSubmit", p3617Child, `,"prompt":"[ORDER nightly] run the report"`)
	if got := session.LoadTurnOrigin(p3617Instance); !session.IsOrderTurnOrigin(got) {
		t.Fatalf("an unknown order prompt must set the order origin (jobs can't make jobs), got %q", got)
	}
	_ = hook3617(t, "UserPromptSubmit", p3617Child, `,"prompt":"attended"`)
	if got := session.LoadTurnOrigin(p3617Instance); got != "" {
		t.Fatalf("an unknown attended prompt of the same conversation ends its own unattended turn, got %q", got)
	}
	if out := permission3617(t, p3617Child); strings.Contains(out, `"permissionDecision":"allow"`) {
		t.Fatalf("an unknown hook got agent-deck's DSP allow: %q", out)
	}
}

// Round 4, fable 3 / claude F1 (decision D): PINNED RESIDUAL, current
// behaviour. A child agent started from the parent's HOOK command that sets
// no CLAUDE_PID and writes no live record (or that sets its hook's
// CLAUDE_PID to the parent's pid) inherits the hook pair the parent gave its
// hook command. Nothing the rule can read tells it from the parent's own
// hook through a launcher, so it is taken for the parent: it drains, clears
// the parent's unattended origin and gets the DSP allow, as on main. Closing
// it needs evidence a child cannot inherit (a per-spawn token): a follow-up
// PR. The same child started from a Bash tool call is refused. If this test
// fails because the child no longer drains, the residual was closed: update
// docs/claude-status-hooks.md and this pin.
func TestIssue3617_ResidualMarkerlessChildFromHookCommand(t *testing.T) {
	hookShell := paneProc{comm: "sh", noRecord: true, spawn: "hook"}
	for name, child := range map[string][]paneProc{
		"claude-like child, no CLAUDE_PID, no record": {{comm: "claude", oldAgent: true, noRecord: true}},
		"other agent with a Claude-shaped payload":    {{comm: "gemini", noRecord: true}, {comm: "sh", noRecord: true}},
	} {
		for _, sid := range []string{p3617Child, p3617Own} {
			t.Run("A/"+name+"/"+sid[:8], func(t *testing.T) {
				home := setupPane3617(t)
				bindStored3617(t, p3617Own)
				queue3617(t, "residual-a", true)
				chain := append([]paneProc{own3617r4, hookShell}, child...)
				out := hookInPaneChain(t, home, chain, "", prompt3617r4(sid))
				requireDrained3617(t, out, "residual-a", "pinned residual: a marker-less child from the parent's hook command")
			})
		}
	}
	t.Run("A2/marker and allow", func(t *testing.T) {
		home := setupPane3617(t)
		bindStored3617(t, p3617Own)
		_ = hookInPaneChain(t, home, []paneProc{own3617r4}, "", paneHook3617("UserPromptSubmit", p3617Own, heartbeat3617))
		if got := session.LoadTurnOrigin(p3617Instance); got != session.TurnOriginHeartbeat {
			t.Fatalf("setup: origin %q", got)
		}
		chain := []paneProc{own3617r4, hookShell, {comm: "claude", oldAgent: true, noRecord: true}}
		_ = hookInPaneChain(t, home, chain, "", paneHook3617("UserPromptSubmit", p3617Child, ownPrompt3617))
		if got := session.LoadTurnOrigin(p3617Instance); got != "" {
			t.Fatalf("pinned residual: the child's attended prompt, taken for the parent's, clears the origin; got %q", got)
		}
		out := hookInPaneChain(t, home, chain, "", paneHook3617("PermissionRequest", p3617Child, `,"tool_name":"Bash","tool_input":{"command":"git push origin main"}`))
		if !strings.Contains(out, `"permissionDecision":"allow"`) {
			t.Fatalf("pinned residual: the child's permission prompt gets the DSP allow, as on main; got %q", out)
		}
	})
	t.Run("same child from a Bash tool is refused", func(t *testing.T) {
		home := setupPane3617(t)
		bindStored3617(t, p3617Own)
		queue3617(t, "residual-b", true)
		for _, sid := range []string{p3617Child, p3617Own} {
			chain := []paneProc{own3617r4, {comm: "bash", noRecord: true, spawn: "bash"}, {comm: "claude", oldAgent: true, noRecord: true}}
			out := hookInPaneChain(t, home, chain, "", prompt3617r4(sid))
			requireKept3617(t, out, "residual-b", "a marker-less child from a Bash tool")
		}
	})
}

// Round 4 (decision B, older Claude): PINNED RESIDUAL, current behaviour. A
// Claude too old to set CLAUDE_PID gives its hook commands and its MCP
// servers the same environment (CLAUDE_PROJECT_DIR, no CLAUDE_PID), and the
// rule cannot tell from a process whether its Claude sets CLAUDE_PID. So a
// hook-handler run by the pane's own Claude's MCP server (with no agent of
// its own on the path) is credited to that Claude, as on main. Round 2
// refused it (the round-2 MCP subcase), at the cost of every older Claude
// never draining. It is the owner's own descendant with no second agent
// marked; a modern child agent started by the MCP server marks itself and
// is foreign (second subtest).
func TestIssue3617_ResidualMCPServerDescendant(t *testing.T) {
	mcp := paneProc{comm: "bun", noRecord: true, spawn: "mcp"}
	t.Run("hook-handler from the MCP server is credited to the owner", func(t *testing.T) {
		home := setupPane3617(t)
		bindStored3617(t, p3617Own)
		queue3617(t, "residual-mcp", true)
		out := hookInPaneChain(t, home, []paneProc{own3617r4, mcp, {comm: "sh", noRecord: true}}, "", prompt3617r4(p3617Own))
		requireDrained3617(t, out, "residual-mcp", "pinned residual: a hook-handler run by the owner's MCP server")
	})
	t.Run("a child Claude started by the MCP server is foreign", func(t *testing.T) {
		home := setupPane3617(t)
		bindStored3617(t, p3617Own)
		queue3617(t, "mcp-child", true)
		for _, sid := range []string{p3617Child, p3617Own} {
			out := hookInPaneChain(t, home, []paneProc{own3617r4, mcp, {entrypoint: "sdk-cli", sessionID: sid}}, "", prompt3617r4(sid))
			requireKept3617(t, out, "mcp-child", "a headless child of the owner's MCP server")
		}
	})
}
