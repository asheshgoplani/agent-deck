package main

import (
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3617, review round 2. Ownership is decided from the process that
// fired the hook, not from whichever Claude record is nearest, and a record
// counts only for the live process that wrote it.

// Round 2, claude F1: a stale record (a crashed Claude whose pid the pane's
// shell, or the hook's own shell, now holds) never makes the pane's own
// Claude look nested or headless. Its hooks are not dropped: the bound
// prompt drains and the pane's status is written.
func TestIssue3617_StaleRecordNeverDropsPaneClaude(t *testing.T) {
	cases := []struct {
		name  string
		chain []paneProc
	}{
		{"stale cli record on the pane shell", []paneProc{
			{comm: "sh", entrypoint: "cli", sessionID: "dead0000-0000-4000-8000-00000000000b", staleRecord: true},
			{entrypoint: "cli", sessionID: p3617Own},
		}},
		{"stale sdk record on the pane shell", []paneProc{
			{comm: "sh", entrypoint: "sdk-cli", sessionID: "dead0000-0000-4000-8000-00000000000a", staleRecord: true},
			{entrypoint: "cli", sessionID: p3617Own},
		}},
		{"stale sdk record on the hook's shell", []paneProc{
			{entrypoint: "cli", sessionID: p3617Own},
			{comm: "sh", entrypoint: "sdk-cli", sessionID: "dead0000-0000-4000-8000-00000000000c", staleRecord: true},
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home := setupPane3617(t)
			bindStored3617(t, p3617Own)
			queue3617(t, "own-record", true)
			out := hookInPaneChain(t, home, c.chain, "", paneHook3617("UserPromptSubmit", p3617Own, `,"prompt":"hello"`))
			if !strings.Contains(out, "own-record") {
				t.Fatalf("the pane's own Claude (bound id) was refused because of a stale record:\n%s", out)
			}
			if !status3617Written(t) {
				t.Fatal("the pane's own Claude's hook was dropped whole: no status written")
			}
		})
	}
}

// Round 2, claude F2: a child Claude whose own record is not on disk when
// its hook fires is not credited with its parent's record. The firer is the
// child (the process that ran the hook command), and a live Claude record
// above it proves it nested: dropped, whatever id it carries.
func TestIssue3617_ChildWithoutRecordDoesNotDrain(t *testing.T) {
	for _, sid := range []string{p3617Child, p3617Own} {
		t.Run(sid, func(t *testing.T) {
			home := setupPane3617(t)
			bindStored3617(t, p3617Own)
			queue3617(t, "parent-only", true)
			out := hookInPaneChain(t, home, []paneProc{
				{entrypoint: "cli", sessionID: p3617Own},
				{noRecord: true},
			}, "", paneHook3617("UserPromptSubmit", sid, `,"prompt":"hello"`))
			if strings.Contains(out, "parent-only") {
				t.Fatalf("a child Claude with no record of its own drained the parent's inbox:\n%s", out)
			}
			if !session.InboxHasPending(p3617Instance) {
				t.Fatal("the record-less child consumed the parent's inbox")
			}
		})
	}
}

// Round 2, claude F2 (any firer), under the round-4 rule: a hook reached
// through a process the pane's Claude started as a Bash tool call, not as a
// hook, was not fired by that Claude: something it started ran the hook
// command. It never consumes, even with the parent's own id. (A hook
// command routed through a launcher is covered by
// TestIssue3617_OwnHookThroughAnyLauncherDrains.) The MCP-server case is a
// pinned residual since round 4: TestIssue3617_ResidualMCPServerDescendant.
func TestIssue3617_NonHookDescendantNeverConsumes(t *testing.T) {
	for _, c := range []struct {
		name  string
		chain []paneProc
	}{
		{"bash tool", []paneProc{
			{entrypoint: "cli", sessionID: p3617Own},
			{comm: "bash", noRecord: true, spawn: "bash"},
			{comm: "node", noRecord: true},
			{comm: "sh", noRecord: true},
		}},
		{"node under a bash tool, own CLAUDE_PID only", []paneProc{
			{entrypoint: "cli", sessionID: p3617Own, oldAgent: true},
			{comm: "bash", noRecord: true, spawn: "bash"},
			{comm: "node", noRecord: true},
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := setupPane3617(t)
			bindStored3617(t, p3617Own)
			queue3617(t, "parent-only-node", true)
			out := hookInPaneChain(t, home, c.chain, "", paneHook3617("UserPromptSubmit", p3617Own, `,"prompt":"hello"`))
			if strings.Contains(out, "parent-only-node") || !session.InboxHasPending(p3617Instance) {
				t.Fatalf("a process the pane's Claude did not run as a hook consumed the inbox:\n%s", out)
			}
		})
	}
}

// Round 2, fable 1: a child Claude under ANOTHER Claude config dir (another
// account) still sees its parent's record: records are read from every
// Claude config dir. It is nested: no drain.
func TestIssue3617_ChildUnderOtherConfigDirDoesNotDrain(t *testing.T) {
	home := setupPane3617(t)
	bindStored3617(t, p3617Own)
	queue3617(t, "parent-only-A", true)
	out := hookInPaneChain(t, home, []paneProc{
		{entrypoint: "cli", sessionID: p3617Own, recDir: ".claude"},
		{entrypoint: "cli", sessionID: p3617Child, recDir: ".claude-b"},
	}, ".claude-b", paneHook3617("UserPromptSubmit", p3617Child, `,"prompt":"hello"`))
	if strings.Contains(out, "parent-only-A") || !session.InboxHasPending(p3617Instance) {
		t.Fatalf("a child Claude under another config dir drained the parent's inbox:\n%s", out)
	}
}

// Round 2, fable 1 (A2): that child's SessionStart or attended prompt does
// not clear the unattended origin the parent's heartbeat turn set: the
// parent's permission prompt is still denied, never allowed.
func TestIssue3617_ChildUnderOtherConfigDirKeepsDenial(t *testing.T) {
	for _, ev := range []string{"SessionStart", "UserPromptSubmit"} {
		t.Run(ev, func(t *testing.T) {
			home := setupPane3617(t)
			bindStored3617(t, p3617Own)
			parent := []paneProc{{entrypoint: "cli", sessionID: p3617Own}}
			_ = hookInPaneChain(t, home, parent, "", paneHook3617("UserPromptSubmit", p3617Own, heartbeat3617))
			if got := session.LoadTurnOrigin(p3617Instance); got != session.TurnOriginHeartbeat {
				t.Fatalf("setup: the parent's heartbeat turn origin is %q", got)
			}
			extra := `,"source":"startup"`
			if ev == "UserPromptSubmit" {
				extra = `,"prompt":"hello"`
			}
			_ = hookInPaneChain(t, home, []paneProc{
				{entrypoint: "cli", sessionID: p3617Own},
				{entrypoint: "cli", sessionID: p3617Child, recDir: ".claude-b"},
			}, ".claude-b", paneHook3617(ev, p3617Child, extra))
			if got := session.LoadTurnOrigin(p3617Instance); got != session.TurnOriginHeartbeat {
				t.Fatalf("the child's %s changed the parent's unattended origin to %q", ev, got)
			}
			out := hookInPaneChain(t, home, parent, "",
				paneHook3617("PermissionRequest", p3617Own, `,"tool_name":"Bash","tool_input":{"command":"git push origin main"}`))
			if !strings.Contains(out, `"behavior":"deny"`) || strings.Contains(out, `"permissionDecision":"allow"`) {
				t.Fatalf("the parent's unattended permission prompt was not denied after the child's %s: %q", ev, out)
			}
		})
	}
}

// Round 2, fable 2: the pane's own Claude changed its id (/clear) and has no
// session record (one too old to write records, or a record not written
// yet). The process itself (named "claude", right below the pane's tmux
// server) proves it the pane's own: its first prompt drains, without
// waiting for the daemon's rebind.
func TestIssue3617_PaneClaudeWithoutRecordDrainsAfterClear(t *testing.T) {
	home := setupPane3617(t)
	bindStored3617(t, p3617Own)
	queue3617(t, "after-clear", true)
	pane := []paneProc{{noRecord: true}}
	_ = hookInPaneChain(t, home, pane, "", paneHook3617("SessionStart", p3617Cleared, `,"source":"clear"`))
	out := hookInPaneChain(t, home, pane, "", paneHook3617("UserPromptSubmit", p3617Cleared, `,"prompt":"hello"`))
	if !strings.Contains(out, "after-clear") {
		t.Fatalf("the pane's own Claude after /clear (no record) must drain on its first prompt, got:\n%s", out)
	}
	if session.InboxHasPending(p3617Instance) {
		t.Fatal("the record is still pending after the pane's own first prompt")
	}
}

// Round 2, fable 3: a Codex-shaped prompt or Stop (turn_id) fired by a
// process inside the pane's Claude (`codex exec` from a Bash tool) is that
// Claude's child: dropped whole, no drain, no status for the pane.
func TestIssue3617_CodexInsideClaudeDroppedWhole(t *testing.T) {
	home := setupPane3617(t)
	bindStored3617(t, p3617Own)
	queue3617(t, "parent-only-codex", true)
	chain := []paneProc{
		{entrypoint: "cli", sessionID: p3617Own},
		{comm: "sh", noRecord: true},
		{comm: "codex", noRecord: true},
	}
	for _, ev := range []string{"UserPromptSubmit", "Stop"} {
		out := hookInPaneChain(t, home, chain, "", paneHook3617(ev, p3617Child, `,"prompt":"hello","turn_id":"turn-1"`))
		if strings.Contains(out, "parent-only-codex") {
			t.Fatalf("a Codex %s inside the pane's Claude drained the parent's inbox:\n%s", ev, out)
		}
	}
	if !session.InboxHasPending(p3617Instance) {
		t.Fatal("a Codex child consumed the parent's inbox")
	}
	if status3617Written(t) {
		t.Fatal("a Codex child's hooks published the pane's status")
	}
}

// Round 2, fable 3, without process evidence: a Claude instance's own Claude
// never sends a Codex (turn_id) or Cursor (conversation_id) payload, so such
// a prompt or Stop consumes nothing. The parent's own prompt still drains.
func TestIssue3617_OtherAgentPayloadUnderClaudeInstanceDoesNotDrain(t *testing.T) {
	setup3617(t)
	bindStored3617(t, p3617Own)
	queue3617(t, "parent-only-B", true)
	for _, extra := range []string{`,"prompt":"hello","turn_id":"turn-1"`, `,"prompt":"hello","conversation_id":"conv-1"`} {
		if out := hook3617(t, "UserPromptSubmit", p3617Child, extra); strings.Contains(out, "parent-only-B") {
			t.Fatalf("another agent's prompt payload (%s) drained the Claude parent's inbox:\n%s", extra, out)
		}
		if out := hook3617(t, "Stop", p3617Child, extra); strings.Contains(out, "parent-only-B") {
			t.Fatalf("another agent's Stop payload (%s) drained the Claude parent's inbox:\n%s", extra, out)
		}
	}
	if !session.InboxHasPending(p3617Instance) {
		t.Fatal("another agent's payload consumed the Claude parent's inbox")
	}
	if out := prompt3617(t, p3617Own); !strings.Contains(out, "parent-only-B") {
		t.Fatalf("the parent's own prompt must still drain, got:\n%s", out)
	}
}
