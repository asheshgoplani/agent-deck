package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3617, review round 3. Ownership is one structural rule: count the
// agent processes on the path from the hook to the pane's root process. The
// hook is the instance's own when exactly one agent is on that path, it is
// the process agent-deck launched (the launch receipt), and it ran the hook
// command as a hook. No list of process names is involved, and missing
// evidence leaves a hook unknown (no drain, no turn-origin change).

const ownPrompt3617 = `,"prompt":"hello"`

func requireDrained3617(t *testing.T, out, record, what string) {
	t.Helper()
	if !strings.Contains(out, record) {
		t.Fatalf("%s must drain the inbox, got:\n%s", what, out)
	}
	if session.InboxHasPending(p3617Instance) {
		t.Fatalf("%s left the record pending", what)
	}
}

func requireKept3617(t *testing.T, out, record, what string) {
	t.Helper()
	if strings.Contains(out, record) {
		t.Fatalf("%s drained the parent's inbox:\n%s", what, out)
	}
	if !session.InboxHasPending(p3617Instance) {
		t.Fatalf("%s consumed the parent's inbox", what)
	}
}

// Round 3, claude F1 and fable 2: the pane's own Claude runs its hook command
// through any shell or launcher (bash, zsh, fish, dash, sh, busybox sh, an
// npx, bun or node shim, tcsh, nu, python, direnv, env -S, or two of them).
// Its hooks are its own: the prompt and the Stop drain, and the status is
// written. On cc933ee0 every launcher outside its wrapper list made the
// pane's own Claude its own descendant, for good.
func TestIssue3617_OwnHookThroughAnyLauncherDrains(t *testing.T) {
	launchers := [][]string{
		{"bash"}, {"zsh"}, {"fish"}, {"dash"}, {"sh"}, {"busybox"},
		{"npx"}, {"bun"}, {"node"}, {"tcsh"}, {"csh"}, {"nu"}, {"xonsh"},
		{"pwsh"}, {"python3"}, {"direnv"}, {"sh", "node"}, {"node", "sh"}, {"bash", "npx", "node"},
	}
	for _, l := range launchers {
		for _, ev := range []string{"UserPromptSubmit", "Stop"} {
			t.Run(strings.Join(l, "+")+"/"+ev, func(t *testing.T) {
				home := setupPane3617(t)
				bindStored3617(t, p3617Own)
				queue3617(t, "own-via-launcher", true)
				chain := []paneProc{{entrypoint: "cli", sessionID: p3617Own}}
				for i, c := range l {
					p := paneProc{comm: c, noRecord: true}
					if i == 0 {
						p.spawn = "hook"
					}
					chain = append(chain, p)
				}
				extra := ownPrompt3617
				if ev == "Stop" {
					extra = `,"stop_hook_active":false`
				}
				out := hookInPaneChain(t, home, chain, "", paneHook3617(ev, p3617Own, extra))
				requireDrained3617(t, out, "own-via-launcher", "the pane's own Claude's "+ev+" through "+strings.Join(l, ", "))
				if !status3617Written(t) {
					t.Fatal("the pane's own Claude's hook was dropped whole: no status written")
				}
			})
		}
	}
	// env -S in the hook command, directly and behind a shell.
	for _, chain := range [][]paneProc{
		{{entrypoint: "cli", sessionID: p3617Own}},
		{{entrypoint: "cli", sessionID: p3617Own}, {comm: "bash", noRecord: true, spawn: "hook"}},
	} {
		t.Run("env-S", func(t *testing.T) {
			home := setupPane3617(t)
			bindStored3617(t, p3617Own)
			queue3617(t, "own-via-env-S", true)
			out := hookInPane(t, home, paneOpts{chain: chain, hookVia: "env-S",
				payload: paneHook3617("UserPromptSubmit", p3617Own, ownPrompt3617)})
			requireDrained3617(t, out, "own-via-env-S", "the pane's own Claude's prompt through env -S")
		})
	}
}

// Round 3, claude F2 and fable 1 (probes A, B, D): a child Claude under the
// pane's Claude, a `claude -p` or an interactive one, never drains the
// parent's inbox, with the child's id or the parent's own, whatever records
// exist: the parent's record live, without procStart (an older Claude) or
// missing, and the child's likewise. Its hooks are dropped whole (no
// status). On cc933ee0 the child drained whenever no LIVE record sat above
// it.
func TestIssue3617_ChildClaudeNeverDrainsWhateverTheRecords(t *testing.T) {
	parents := map[string]paneProc{
		"parent live record":         {entrypoint: "cli", sessionID: p3617Own},
		"parent record no procStart": {entrypoint: "cli", sessionID: p3617Own, noProcStart: true},
		"parent no record":           {noRecord: true},
	}
	children := map[string]paneProc{
		"claude -p live record":         {entrypoint: "sdk-cli", sessionID: p3617Child},
		"claude -p record no procStart": {entrypoint: "sdk-cli", sessionID: p3617Child, noProcStart: true},
		"claude -p no record":           {noRecord: true},
		"interactive child":             {entrypoint: "cli", sessionID: p3617Child, noProcStart: true},
	}
	for pn, parent := range parents {
		for cn, child := range children {
			for _, sid := range []string{p3617Child, p3617Own} {
				t.Run(pn+"/"+cn+"/"+sid[:8], func(t *testing.T) {
					home := setupPane3617(t)
					bindStored3617(t, p3617Own)
					queue3617(t, "parent-only-r3", true)
					chain := []paneProc{parent, {comm: "bash", noRecord: true}, child}
					for _, ev := range []string{"UserPromptSubmit", "Stop"} {
						extra := ownPrompt3617
						if ev == "Stop" {
							extra = `,"stop_hook_active":false`
						}
						out := hookInPaneChain(t, home, chain, "", paneHook3617(ev, sid, extra))
						requireKept3617(t, out, "parent-only-r3", "a child Claude's "+ev)
					}
					if status3617Written(t) {
						t.Fatal("a child Claude's hooks published the pane's status")
					}
				})
			}
		}
	}
}

// Round 3, fable 1 (probe B2) and fable 3 (probe C2): the child's
// SessionStart, attended prompt or Stop never clears the unattended turn
// origin the parent's heartbeat turn set, so the parent's permission prompt
// is still denied, never allowed. The parent is an older Claude (record
// without procStart) or lives under a custom config dir outside ~/.claude*.
func TestIssue3617_ChildKeepsParentDenialMarker(t *testing.T) {
	for name, parent := range map[string]paneProc{
		"parent record no procStart": {entrypoint: "cli", sessionID: p3617Own, noProcStart: true},
		"parent custom config dir":   {entrypoint: "cli", sessionID: p3617Own, recDir: filepath.Join(".cfg", "parent")},
	} {
		for _, ev := range []string{"SessionStart", "UserPromptSubmit", "Stop"} {
			t.Run(name+"/"+ev, func(t *testing.T) {
				home := setupPane3617(t)
				bindStored3617(t, p3617Own)
				hookDir := parent.recDir
				_ = hookInPaneChain(t, home, []paneProc{parent}, hookDir, paneHook3617("UserPromptSubmit", p3617Own, heartbeat3617))
				if got := session.LoadTurnOrigin(p3617Instance); got != session.TurnOriginHeartbeat {
					t.Fatalf("setup: the parent's heartbeat turn origin is %q", got)
				}
				extra := map[string]string{"SessionStart": `,"source":"startup"`, "UserPromptSubmit": ownPrompt3617, "Stop": `,"stop_hook_active":false`}[ev]
				child := paneProc{entrypoint: "cli", sessionID: p3617Child, recDir: filepath.Join(".cfg", "child")}
				_ = hookInPaneChain(t, home, []paneProc{parent, {comm: "bash", noRecord: true}, child},
					filepath.Join(".cfg", "child"), paneHook3617(ev, p3617Child, extra))
				if got := session.LoadTurnOrigin(p3617Instance); got != session.TurnOriginHeartbeat {
					t.Fatalf("the child's %s changed the parent's unattended origin to %q", ev, got)
				}
				out := hookInPaneChain(t, home, []paneProc{parent}, hookDir,
					paneHook3617("PermissionRequest", p3617Own, `,"tool_name":"Bash","tool_input":{"command":"git push origin main"}`))
				if !strings.Contains(out, `"behavior":"deny"`) || strings.Contains(out, `"permissionDecision":"allow"`) {
					t.Fatalf("the parent's unattended permission prompt was not denied after the child's %s: %q", ev, out)
				}
			})
		}
	}
}

// Round 3, fable 3 (probe C): custom CLAUDE_CONFIG_DIRs on both sides, both
// outside ~/.claude*. The child never drains; the parent's own hooks do.
func TestIssue3617_CustomConfigDirsBothSides(t *testing.T) {
	parent := paneProc{entrypoint: "cli", sessionID: p3617Own, recDir: filepath.Join(".cfg", "parent")}
	for _, c := range []struct{ entrypoint, sid string }{
		{"cli", p3617Child}, {"cli", p3617Own}, {"sdk-cli", p3617Child}, {"sdk-cli", p3617Own},
	} {
		sid := c.sid
		t.Run(c.entrypoint+"/"+sid[:8], func(t *testing.T) {
			home := setupPane3617(t)
			bindStored3617(t, p3617Own)
			queue3617(t, "parent-only-cfg", true)
			child := paneProc{entrypoint: c.entrypoint, sessionID: sid, recDir: filepath.Join("work", "child-cfg")}
			out := hookInPaneChain(t, home, []paneProc{parent, {comm: "bash", noRecord: true}, child},
				filepath.Join("work", "child-cfg"), paneHook3617("UserPromptSubmit", sid, ownPrompt3617))
			requireKept3617(t, out, "parent-only-cfg", "a child Claude under its own config dir")
			out = hookInPaneChain(t, home, []paneProc{parent}, filepath.Join(".cfg", "parent"),
				paneHook3617("UserPromptSubmit", p3617Own, ownPrompt3617))
			requireDrained3617(t, out, "parent-only-cfg", "the parent's own prompt under its custom config dir")
		})
	}
}

// Round 3, fable 4 (probe E): a headless child whose hook command runs behind
// three wrappers, carrying the parent's own id, is still a child: the whole
// path is walked, not three hops. On cc933ee0 no firer was found within
// three hops and the parent's id drained.
func TestIssue3617_HeadlessChildBehindThreeWrappersDropped(t *testing.T) {
	home := setupPane3617(t)
	bindStored3617(t, p3617Own)
	queue3617(t, "parent-only-deep", true)
	out := hookInPaneChain(t, home, []paneProc{
		{entrypoint: "cli", sessionID: p3617Own},
		{comm: "bash", noRecord: true},
		{entrypoint: "sdk-cli", sessionID: p3617Child},
		{comm: "sh", noRecord: true},
		{comm: "env", noRecord: true},
		{comm: "timeout", noRecord: true},
	}, "", paneHook3617("UserPromptSubmit", p3617Own, ownPrompt3617))
	requireKept3617(t, out, "parent-only-deep", "a headless child behind three wrappers")
	if status3617Written(t) {
		t.Fatal("the headless child's hook published the pane's status")
	}
}

// The rule's UNKNOWN cases: the evidence is missing or does not verify. The
// hook drains nothing, never clears a turn origin another conversation set
// (round 4, decision C: it may set an unattended one, failing safe), and it
// gets no DSP allow. Its status is still written: it may be the instance's
// own Claude. The records wait, visibly (issue3617_round4_test.go).
func TestIssue3617_MissingEvidenceIsUnknown(t *testing.T) {
	own := paneProc{entrypoint: "cli", sessionID: p3617Own}
	cases := []struct {
		name string
		o    paneOpts
	}{
		{"a Claude that sets no CLAUDE_PID and has no live record", paneOpts{chain: []paneProc{{oldAgent: true, noRecord: true}}}},
		{"no launch receipt", paneOpts{chain: []paneProc{own}, receipt: "none"}},
		{"the launched pid reused", paneOpts{chain: []paneProc{own}, receipt: "reused"}},
		{"a record without procStart on the path", paneOpts{chain: []paneProc{own, {comm: "sh", spawn: "hook", entrypoint: "cli", sessionID: p3617Child, noProcStart: true}}}},
		{"a CLAUDE_PID leaked from outside the pane", paneOpts{chain: []paneProc{{oldAgent: true, noRecord: true}}, leakPID: true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home := setupPane3617(t)
			bindStored3617(t, p3617Own)
			o := c.o
			// The owner's heartbeat turn, proven, sets the marker.
			_ = hookInPaneChain(t, home, []paneProc{own}, "", paneHook3617("UserPromptSubmit", p3617Own, heartbeat3617))
			if got := session.LoadTurnOrigin(p3617Instance); got != session.TurnOriginHeartbeat {
				t.Fatalf("setup: the owner's heartbeat turn origin is %q", got)
			}
			queue3617(t, "waits-for-proof", true)
			for _, ev := range []string{"UserPromptSubmit", "Stop", "SessionStart"} {
				extra := map[string]string{"SessionStart": `,"source":"startup"`, "UserPromptSubmit": ownPrompt3617, "Stop": `,"stop_hook_active":false`}[ev]
				o.payload = paneHook3617(ev, p3617Cleared, extra)
				out := hookInPane(t, home, o)
				requireKept3617(t, out, "waits-for-proof", "an unknown "+ev)
			}
			if got := session.LoadTurnOrigin(p3617Instance); got != session.TurnOriginHeartbeat {
				t.Fatalf("an unknown hook changed the unattended origin to %q", got)
			}
			if !status3617Written(t) {
				t.Fatal("an unknown hook was dropped whole: no status written")
			}
			// The owner's Stop delivers the records that waited (it blocks
			// with them, so the turn goes on); its next Stop ends the turn.
			// Then an unknown heartbeat sets the origin (fail safe) and an
			// unknown permission prompt is denied, never allowed.
			_ = hookInPaneChain(t, home, []paneProc{own}, "", paneHook3617("Stop", p3617Own, `,"stop_hook_active":false`))
			if session.InboxHasPending(p3617Instance) {
				t.Fatal("the owner's Stop must deliver the records that waited")
			}
			_ = hookInPaneChain(t, home, []paneProc{own}, "", paneHook3617("Stop", p3617Own, `,"stop_hook_active":true`))
			if got := session.LoadTurnOrigin(p3617Instance); got != "" {
				t.Fatalf("setup: the owner's Stop must end its turn, origin %q", got)
			}
			o.payload = paneHook3617("UserPromptSubmit", p3617Cleared, heartbeat3617)
			_ = hookInPane(t, home, o)
			if got := session.LoadTurnOrigin(p3617Instance); got != session.TurnOriginHeartbeat {
				t.Fatalf("an unknown heartbeat must set the unattended origin, got %q", got)
			}
			o.payload = paneHook3617("PermissionRequest", p3617Cleared, `,"tool_name":"Bash","tool_input":{"command":"ls"}`)
			if out := hookInPane(t, home, o); strings.Contains(out, `"permissionDecision":"allow"`) {
				t.Fatalf("an unknown hook got agent-deck's allow: %q", out)
			}
		})
	}
}

// The leaked CLAUDE_PID is ignored, not trusted: the pane's own Claude,
// which sets its own, still drains.
func TestIssue3617_LeakedClaudePIDDoesNotHideOwner(t *testing.T) {
	home := setupPane3617(t)
	bindStored3617(t, p3617Own)
	queue3617(t, "own-despite-leak", true)
	out := hookInPane(t, home, paneOpts{chain: []paneProc{{entrypoint: "cli", sessionID: p3617Own}}, leakPID: true,
		payload: paneHook3617("UserPromptSubmit", p3617Own, ownPrompt3617)})
	requireDrained3617(t, out, "own-despite-leak", "the pane's own Claude under a tmux server with a leaked CLAUDE_PID")
}

// A wrapped launch: agent-deck launched a shell that started Claude (the
// receipt's leader is the shell, Claude an attributed member). Claude's own
// hooks drain; a child Claude under it does not.
func TestIssue3617_WrappedLaunchOwnerAndChild(t *testing.T) {
	home := setupPane3617(t)
	bindStored3617(t, p3617Own)
	queue3617(t, "wrapped-own", true)
	wrapped := []paneProc{{comm: "bash", noRecord: true}, {entrypoint: "cli", sessionID: p3617Own}}
	out := hookInPaneChain(t, home, append(wrapped, paneProc{comm: "bash", noRecord: true}, paneProc{entrypoint: "sdk-cli", sessionID: p3617Child}),
		"", paneHook3617("UserPromptSubmit", p3617Child, ownPrompt3617))
	requireKept3617(t, out, "wrapped-own", "a child Claude under a wrapped launch")
	out = hookInPaneChain(t, home, wrapped, "", paneHook3617("UserPromptSubmit", p3617Own, ownPrompt3617))
	requireDrained3617(t, out, "wrapped-own", "the wrapped launch's own Claude")
}

// A non-Claude agent with a Claude-like payload (no turn_id), started from
// the pane's Claude's Bash tool, fires a SessionStart and a prompt: it was
// not spawned by the pane's Claude as a hook, so it is unknown and never
// clears the parent's unattended origin.
func TestIssue3617_OtherAgentFromBashToolKeepsDenial(t *testing.T) {
	home := setupPane3617(t)
	bindStored3617(t, p3617Own)
	own := []paneProc{{entrypoint: "cli", sessionID: p3617Own}}
	_ = hookInPaneChain(t, home, own, "", paneHook3617("UserPromptSubmit", p3617Own, heartbeat3617))
	queue3617(t, "parent-only-gemini", true)
	chain := []paneProc{own[0], {comm: "bash", noRecord: true, spawn: "bash"}, {comm: "gemini", noRecord: true}, {comm: "sh", noRecord: true}}
	for _, ev := range []string{"SessionStart", "UserPromptSubmit"} {
		extra := `,"source":"startup"`
		if ev == "UserPromptSubmit" {
			extra = ownPrompt3617
		}
		out := hookInPaneChain(t, home, chain, "", paneHook3617(ev, "gemini-session-3617", extra))
		requireKept3617(t, out, "parent-only-gemini", "another agent's "+ev+" from a Bash tool")
	}
	if got := session.LoadTurnOrigin(p3617Instance); got != session.TurnOriginHeartbeat {
		t.Fatalf("another agent's hooks changed the parent's unattended origin to %q", got)
	}
}

// Round 3, claude nit 4: otherAgentShapedPayload assumes Claude sends no
// turn_id or conversation_id. Pin it on the recorded Claude payloads: if a
// Claude release adds either field, this fails instead of every own prompt
// silently consuming nothing.
func TestIssue3617_ClaudePayloadFixturesAreClaudeShaped(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join("testdata", "comms", "*.json"))
	if len(files) == 0 {
		t.Skip("no recorded payloads")
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var p hookPayload
		if err := json.Unmarshal(data, &p); err != nil || p.HookEventName == "" {
			continue // not a hook payload (Codex notify)
		}
		base := filepath.Base(f)
		switch {
		case strings.HasPrefix(base, "claude_") && otherAgentShapedPayload(p):
			t.Errorf("%s: a recorded Claude payload reads as another agent's shape", base)
		case strings.HasPrefix(base, "codex_") && !otherAgentShapedPayload(p):
			t.Errorf("%s: a recorded Codex payload reads as Claude's shape", base)
		}
	}
}
