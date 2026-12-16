package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3617, review round 5. On top of round 4:
//
//   - 1: a deferral is lifted only once the deferred backlog is fully
//     delivered, never before a budget-limited partial drain (or an async
//     Stop that drains nothing), so nothing deferred is ever TTL-swept;
//   - 2: an unknown hook sets an unattended turn origin only when none is
//     set, never overwrites one, and clears only one it set itself (its
//     session id + a per-set token);
//   - 3: an unknown hook while the agent proven in this receipt generation
//     is still alive is a child of a healthy session: no deferral mark;
//   - 4: the receipt's member refresh runs only when the agent proven in
//     this receipt generation is gone, so a direct child of a pane root
//     that is itself a marker-less agent never becomes the owner by it;
//   - 5: a marker-less agent below the owner's MCP server is a pinned
//     residual (it drains and gets the allow, as on main).
//
// The fake pane fires one hook per process tree, and every run writes a new
// receipt generation, so the state an earlier hook of the SAME pane left
// (the proven agent, owner_proven.go) is written by the test before the hook
// fires, by its path and format: the contract between hook runs.

// writeOwnerProven3617 writes the hook handler's proven-owner marker for the
// pane's current receipt, naming pid with start identity start ("" = its
// live one).
func writeOwnerProven3617(t *testing.T, pid int, start string) {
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
		Generation uint64 `json:"generation"`
		Leader     struct {
			PID     int    `json:"pid"`
			StartID string `json:"start_id"`
		} `json:"leader"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatal(err)
	}
	if start == "" {
		start = procStart3617(t, pid)
	}
	m, _ := json.Marshal(map[string]any{
		"generation": r.Generation,
		"leader":     fmt.Sprintf("%d/%s", r.Leader.PID, r.Leader.StartID),
		"pid":        pid,
		"start_id":   start,
	})
	if err := os.MkdirAll(getHooksDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(getHooksDir(), p3617Instance+".owner-proven"), m, 0o600); err != nil {
		t.Fatal(err)
	}
}

// ownerProvenPID3617 is the pid the proven-owner marker names (0: none).
func ownerProvenPID3617(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(getHooksDir(), p3617Instance+".owner-proven"))
	if err != nil {
		return 0
	}
	var m struct {
		PID int `json:"pid"`
	}
	_ = json.Unmarshal(data, &m)
	return m.PID
}

func pending3617(t *testing.T) int {
	t.Helper()
	evs, err := session.ReadInboxEventsForDisplay(p3617Instance)
	if err != nil {
		t.Fatal(err)
	}
	return len(evs)
}

// queueOld3617 queues n records 10 days old (past the 7-day TTL), each
// about 600 bytes, so 30 of them outgrow one prompt's drain budget.
func queueOld3617(t *testing.T, n int) {
	t.Helper()
	old := time.Now().Add(-10 * 24 * time.Hour)
	run := strconv.FormatInt(time.Now().UnixNano(), 10)
	for i := 0; i < n; i++ {
		ev := session.TransitionNotificationEvent{
			ChildSessionID: "child-worker-3617", ChildTitle: "worker", Profile: session.GetEffectiveProfile(""),
			FromStatus: "running", ToStatus: "waiting", Timestamp: old.Add(time.Duration(i) * time.Second),
			LastOutputHash: fmt.Sprintf("h-r5-%s-%d", run, i), Text: fmt.Sprintf("rec-%02d ", i) + strings.Repeat("x", 600),
		}
		if err := session.WriteInboxEvent(p3617Instance, ev); err != nil {
			t.Fatal(err)
		}
	}
}

func sweep3617(t *testing.T) {
	t.Helper()
	if _, err := session.SweepInboxByTTL(7 * 24 * time.Hour); err != nil {
		t.Fatal(err)
	}
}

// Round 5, review finding A1 (decision 1). A long deferral holds more
// records than one prompt's budget. The owner's first proven prompt delivers
// what fits; the rest, older than the TTL, must survive the sweep until a
// later turn delivers them, and only then is the deferral lifted.
func TestIssue3617_DeferredBacklogKeptUntilFullyDelivered(t *testing.T) {
	home := setupPane3617(t)
	bindStored3617(t, p3617Own)
	queueOld3617(t, 30)
	_ = hookInPane(t, home, paneOpts{chain: []paneProc{own3617r4}, receipt: "none", payload: prompt3617r4(p3617Own)})
	sweep3617(t)
	if n := pending3617(t); n != 30 {
		t.Fatalf("setup: a deferred instance keeps all 30 records, has %d", n)
	}

	_ = hookInPaneChain(t, home, []paneProc{own3617r4}, "", prompt3617r4(p3617Own))
	left := pending3617(t)
	if left == 0 || left == 30 {
		t.Fatalf("setup: expected a partial drain, %d left", left)
	}
	sweep3617(t)
	if n := pending3617(t); n != left {
		t.Fatalf("LOSS: %d records were left for the next turn, the TTL sweep then deleted %d of them", left, left-n)
	}
	if got := deferredReason3617(t); got != "owner_draining" {
		t.Fatalf("while the backlog drains the deferral stays, reason owner_draining; got %q", got)
	}
	d := showDeferred3617(t, home)
	if cure, _ := d["cure"].(string); strings.Contains(cure, "restart") {
		t.Fatalf("a proven session that is delivering its backlog must not be told to restart: %q", cure)
	}

	for i := 0; i < 10 && session.InboxHasPending(p3617Instance); i++ {
		_ = hookInPaneChain(t, home, []paneProc{own3617r4}, "", prompt3617r4(p3617Own))
		sweep3617(t)
		if session.InboxHasPending(p3617Instance) && deferredReason3617(t) == "" {
			t.Fatalf("the deferral was lifted with %d records still pending", pending3617(t))
		}
	}
	if session.InboxHasPending(p3617Instance) {
		t.Fatalf("the owner's prompts never delivered the backlog: %d left", pending3617(t))
	}
	if got := deferredReason3617(t); got != "" {
		t.Fatalf("the backlog is delivered: the deferral must be lifted, still %q", got)
	}
}

// Round 5, review finding A1 (Stop variant). Under an async-Stop install the owner's
// proven Stop drains nothing, so it must not lift the deferral either.
func TestIssue3617_AsyncOwnerStopKeepsDeferral(t *testing.T) {
	home := setupPane3617(t)
	bindStored3617(t, p3617Own)
	queueOld3617(t, 1)
	_ = hookInPane(t, home, paneOpts{chain: []paneProc{own3617r4}, receipt: "none", payload: prompt3617r4(p3617Own)})
	if deferredReason3617(t) == "" {
		t.Fatal("setup: the unknown prompt must defer")
	}
	_ = hookInPane(t, home, paneOpts{chain: []paneProc{own3617r4}, env: []string{"AGENTDECK_STOP_SYNC=0"},
		payload: paneHook3617("Stop", p3617Own, `,"stop_hook_active":false`)})
	if n := pending3617(t); n != 1 {
		t.Fatalf("setup: an async Stop drains nothing, %d pending", n)
	}
	sweep3617(t)
	if n := pending3617(t); n != 1 {
		t.Fatal("LOSS: an async owner Stop lifted the deferral and the TTL sweep deleted the waiting record")
	}
	if deferredReason3617(t) == "" {
		t.Fatal("an owner Stop that delivered nothing lifted the deferral")
	}
}

// Round 5, review findings A2 / B1 (decision 2). The owner's
// heartbeat turn set the unattended origin. An unknown hook (another
// conversation's) with an unattended-shaped prompt must not take it over,
// so its Stop cannot clear it either: the owner's next permission prompt is
// still denied.
func TestIssue3617_UnknownHookNeverOverwritesTheOrigin(t *testing.T) {
	unknown := map[string]paneOpts{
		"no launch receipt": {chain: []paneProc{own3617r4}, receipt: "none"},
		"child from a Bash tool": {chain: []paneProc{own3617r4, {comm: "bash", noRecord: true, spawn: "bash"},
			{comm: "claude", oldAgent: true, noRecord: true}}},
	}
	for name, o := range unknown {
		t.Run(name, func(t *testing.T) {
			home := setupPane3617(t)
			bindStored3617(t, p3617Own)
			_ = hookInPaneChain(t, home, []paneProc{own3617r4}, "", paneHook3617("UserPromptSubmit", p3617Own, heartbeat3617))
			if got := session.LoadTurnOrigin(p3617Instance); got != session.TurnOriginHeartbeat {
				t.Fatalf("setup: the owner's heartbeat origin, got %q", got)
			}
			o.payload = paneHook3617("UserPromptSubmit", p3617Child, `,"prompt":"[ORDER nightly] run the report"`)
			_ = hookInPane(t, home, o)
			if got := session.LoadTurnOrigin(p3617Instance); got != session.TurnOriginHeartbeat {
				t.Fatalf("an unknown hook overwrote the owner's origin: %q", got)
			}
			o.payload = paneHook3617("Stop", p3617Child, `,"stop_hook_active":false`)
			_ = hookInPane(t, home, o)
			o.payload = paneHook3617("UserPromptSubmit", p3617Child, ownPrompt3617)
			_ = hookInPane(t, home, o)
			if got := session.LoadTurnOrigin(p3617Instance); got == "" {
				t.Fatal("an unknown hook cleared the origin the owner's heartbeat turn set")
			}
			out := hookInPaneChain(t, home, []paneProc{own3617r4}, "", paneHook3617("PermissionRequest", p3617Own, `,"tool_name":"Bash","tool_input":{"command":"git push origin main"}`))
			if strings.Contains(out, `"permissionDecision":"allow"`) {
				t.Fatalf("the owner's unattended turn got the DSP allow after the unknown hook: %q", out)
			}
		})
	}
}

// Round 5, review findings A3 / B4 (decision 3). The owner
// (the pane root) is proven in this receipt generation and still running;
// an older Claude it started from a Bash tool fires a prompt (unknown,
// not_spawned_as_hook). The parent must not be reported deferred with
// "restart this session". Once the proven agent is gone (a hand restart),
// or when it was proven in another generation, an unknown hook defers as
// before, so a real deferral is never hidden.
func TestIssue3617_UnknownChildOfProvenOwnerMarksNothing(t *testing.T) {
	chain := []paneProc{own3617r4, {comm: "bash", noRecord: true, spawn: "bash"}, {comm: "claude", oldAgent: true, noRecord: true}}
	cases := []struct {
		name      string
		prove     func(t *testing.T, pids []int)
		wantDefer bool
	}{
		{"owner proven and alive", func(t *testing.T, pids []int) { writeOwnerProven3617(t, pids[0], "") }, false},
		{"proven owner gone", func(t *testing.T, pids []int) { writeOwnerProven3617(t, pids[0], "1") }, true},
		{"nothing proven", func(t *testing.T, pids []int) {}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home := setupPane3617(t)
			bindStored3617(t, p3617Own)
			queue3617(t, "r5-parent-only", true)
			out := hookInPane(t, home, paneOpts{chain: chain, payload: prompt3617r4(p3617Child),
				beforeGo: func(pids []int) { c.prove(t, pids) }})
			requireKept3617(t, out, "r5-parent-only", "an unknown child of the owner")
			got := deferredReason3617(t)
			if !c.wantDefer && got != "" {
				t.Fatalf("an unknown child's prompt marked the healthy, proven parent deferred (%q): status now says to restart it", got)
			}
			if c.wantDefer && got == "" {
				t.Fatal("with no live proven owner an unknown prompt must defer visibly")
			}
		})
	}
}

// Round 5 (decision 3, the other half): an owner hook records the agent it
// was credited to, in the pane's current receipt.
func TestIssue3617_OwnerHookRecordsTheProvenAgent(t *testing.T) {
	home := setupPane3617(t)
	bindStored3617(t, p3617Own)
	var pids []int
	_ = hookInPane(t, home, paneOpts{chain: []paneProc{own3617r4}, payload: prompt3617r4(p3617Own),
		beforeGo: func(p []int) { pids = p }})
	if got := ownerProvenPID3617(t); got != pids[0] {
		t.Fatalf("the owner's hook must record its agent (pid %d) as proven, marker names %d", pids[0], got)
	}
}

// Round 5, review finding B3 (decision 4). The pane root is the
// instance's own agent but carries no marker the rule can read. A child
// Claude that is its DIRECT child (exec'd by a tool call) must not become
// the owner through the member refresh: nothing proven in this generation
// is gone.
func TestIssue3617_RefreshNeverAdoptsChildOfMarkerlessRoot(t *testing.T) {
	root := paneProc{oldAgent: true, noRecord: true}
	for name, child := range map[string]paneProc{
		"modern child, no record":  {comm: "claude", noRecord: true, spawn: "bash"},
		"older child, live record": {entrypoint: "sdk-cli", sessionID: p3617Child, oldAgent: true, spawn: "bash"},
	} {
		t.Run(name, func(t *testing.T) {
			home := setupPane3617(t)
			bindStored3617(t, p3617Own)
			queue3617(t, "r5-root-only", true)
			out := hookInPane(t, home, paneOpts{chain: []paneProc{root, child}, payload: prompt3617r4(p3617Child)})
			requireKept3617(t, out, "r5-root-only", "a child directly under a marker-less pane root ("+name+")")
			if n := receiptMembers3617(t); n != 0 {
				t.Fatalf("the child was added to the receipt (%d members)", n)
			}
		})
	}
}

// Round 5 (decision 4): a Claude started by hand in the pane's shell is
// adopted only after the Claude proven earlier in this receipt generation
// is gone. With nothing proven, or the proven one still running, it stays
// unknown: a visible deferral with its cure.
func TestIssue3617_HandRestartAdoptedOnlyAfterProvenAgentIsGone(t *testing.T) {
	shell := paneProc{comm: "bash", noRecord: true}
	chain := []paneProc{shell, own3617r4}
	t.Run("nothing proven: unknown, visible", func(t *testing.T) {
		home := setupPane3617(t)
		bindStored3617(t, p3617Own)
		queue3617(t, "r5-relaunch-unproven", true)
		out := hookInPane(t, home, paneOpts{chain: chain, receipt: "leader-only", payload: prompt3617r4(p3617Own)})
		requireKept3617(t, out, "r5-relaunch-unproven", "a direct child of the shell with nothing proven before it")
		if n := receiptMembers3617(t); n != 0 {
			t.Fatalf("refresh added %d members with nothing proven gone", n)
		}
		if got := deferredReason3617(t); got != "not_the_launched_agent" {
			t.Fatalf("the deferral must be visible, reason %q", got)
		}
	})
	t.Run("proven agent still running", func(t *testing.T) {
		home := setupPane3617(t)
		bindStored3617(t, p3617Own)
		queue3617(t, "r5-relaunch-alive", true)
		out := hookInPane(t, home, paneOpts{chain: chain, receipt: "leader-only", payload: prompt3617r4(p3617Own),
			beforeGo: func([]int) { writeOwnerProven3617(t, os.Getpid(), "") }})
		requireKept3617(t, out, "r5-relaunch-alive", "a direct child of the shell while the proven Claude runs")
		if n := receiptMembers3617(t); n != 0 {
			t.Fatalf("refresh added %d members while the proven agent runs", n)
		}
	})
}

// Round 5, review findings A4 / B2 (decision 5), pinned: a
// MODERN owner's MCP server starts an agent that marks nothing (an older
// `claude -p`: no CLAUDE_PID, no record). Its hooks carry what an older
// Claude gives its hook commands, so the one agent on the path (the owner,
// by its live record) is credited: it drains and gets the DSP allow, as on
// main. Closing it needs evidence a child cannot inherit (the per-spawn
// token follow-up).
func TestIssue3617_ResidualMarkerlessAgentBelowMCPServer(t *testing.T) {
	mcp := paneProc{comm: "bun", noRecord: true, spawn: "mcp"}
	chain := []paneProc{own3617r4, mcp, {comm: "claude", oldAgent: true, noRecord: true}}
	t.Run("prompt drains (residual)", func(t *testing.T) {
		home := setupPane3617(t)
		bindStored3617(t, p3617Own)
		queue3617(t, "r5-residual-mcp", true)
		out := hookInPaneChain(t, home, chain, "", prompt3617r4(p3617Child))
		requireDrained3617(t, out, "r5-residual-mcp", "pinned residual: a marker-less agent below the owner's MCP server")
	})
	t.Run("permission allow (residual)", func(t *testing.T) {
		home := setupPane3617(t)
		bindStored3617(t, p3617Own)
		out := hookInPaneChain(t, home, chain, "", paneHook3617("PermissionRequest", p3617Child, `,"tool_name":"Bash","tool_input":{"command":"git push origin main"}`))
		if !strings.Contains(out, `"permissionDecision":"allow"`) {
			t.Fatalf("pinned residual: the agent below the MCP server gets the owner's DSP allow, got %q", out)
		}
	})
}

// Turn-origin and deferral units (decision 2, exact; they live in this
// package because the PR's internal/session tests must keep compiling on
// main, where these APIs do not exist): an unknown hook
// (owner=false) sets an unattended origin only when none is set, never
// overwrites one, and clears only an origin it set itself (its session id +
// the per-set token). Overwrite-then-clear is impossible.

const (
	heartbeatPrompt3617r5 = "[HEARTBEAT] [ops] Status: 1 waiting."
	orderPrompt3617r5     = "[ORDER nightly] run the report"
)

func originID3617r5(t *testing.T, name string) string {
	t.Helper()
	setupPane3617(t)
	id := "inst-r5-" + name
	t.Cleanup(func() { session.ClearTurnOrigin(id) })
	return id
}

func TestIssue3617_UnknownNeverOverwritesOwnersOrigin(t *testing.T) {
	id := originID3617r5(t, "overwrite")
	if err := session.RecordTurnOriginFor(id, "own", heartbeatPrompt3617r5, true); err != nil {
		t.Fatal(err)
	}
	if err := session.RecordTurnOriginFor(id, "other", orderPrompt3617r5, false); err != nil {
		t.Fatal(err)
	}
	if got := session.LoadTurnOrigin(id); got != session.TurnOriginHeartbeat {
		t.Fatalf("an unknown hook overwrote the owner's origin: %q", got)
	}
	session.EndTurnOrigin(id, "other", false)
	if err := session.RecordTurnOriginFor(id, "other", "hello", false); err != nil {
		t.Fatal(err)
	}
	if got := session.LoadTurnOrigin(id); got != session.TurnOriginHeartbeat {
		t.Fatalf("overwrite-then-clear: an unknown hook cleared the owner's origin, now %q", got)
	}
}

// The same session id is not enough: an origin the owner set is never
// cleared by an unknown hook, even one carrying the owner's session id.
func TestIssue3617_UnknownWithOwnersSessionIDCannotClear(t *testing.T) {
	id := originID3617r5(t, "same-sid")
	if err := session.RecordTurnOriginFor(id, "own", heartbeatPrompt3617r5, true); err != nil {
		t.Fatal(err)
	}
	session.EndTurnOrigin(id, "own", false)
	if got := session.LoadTurnOrigin(id); got != session.TurnOriginHeartbeat {
		t.Fatalf("an unknown hook with the owner's session id cleared the owner's origin: %q", got)
	}
	session.EndTurnOrigin(id, "own", true)
	if got := session.LoadTurnOrigin(id); got != "" {
		t.Fatalf("the owner clears its origin, still %q", got)
	}
}

// An unknown hook sets an origin when none is set; another session id
// cannot clear or replace it; its own Stop clears it.
func TestIssue3617_UnknownClearsOnlyTheOriginItSet(t *testing.T) {
	id := originID3617r5(t, "own-set")
	if err := session.RecordTurnOriginFor(id, "child", orderPrompt3617r5, false); err != nil {
		t.Fatal(err)
	}
	if got := session.LoadTurnOrigin(id); got != "order:nightly" {
		t.Fatalf("an unknown hook sets an unattended origin when none is set (fail safe), got %q", got)
	}
	if err := session.RecordTurnOriginFor(id, "other", heartbeatPrompt3617r5, false); err != nil {
		t.Fatal(err)
	}
	session.EndTurnOrigin(id, "other", false)
	if got := session.LoadTurnOrigin(id); got != "order:nightly" {
		t.Fatalf("another unknown session replaced or cleared the origin: %q", got)
	}
	session.EndTurnOrigin(id, "child", false)
	if got := session.LoadTurnOrigin(id); got != "" {
		t.Fatalf("an unknown hook clears the origin it set itself, still %q", got)
	}
}

// A claim left from an earlier set matches no later origin: the token is per
// set.
func TestIssue3617_StaleClaimMatchesNoLaterOrigin(t *testing.T) {
	id := originID3617r5(t, "stale-claim")
	if err := session.RecordTurnOriginFor(id, "child", orderPrompt3617r5, false); err != nil {
		t.Fatal(err)
	}
	claim, err := os.ReadFile(filepath.Join(session.GetHooksDir(), id+".turn-origin-claim"))
	if err != nil {
		t.Fatalf("the unknown set leaves its claim: %v", err)
	}
	session.EndTurnOrigin(id, "child", false)
	// The owner sets a new origin with the same session id; the old claim
	// is put back (a write that lost a race).
	if err := session.RecordTurnOriginFor(id, "child", heartbeatPrompt3617r5, true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(session.GetHooksDir(), id+".turn-origin-claim"), claim, 0o600); err != nil {
		t.Fatal(err)
	}
	session.EndTurnOrigin(id, "child", false)
	if got := session.LoadTurnOrigin(id); got != session.TurnOriginHeartbeat {
		t.Fatalf("a stale claim cleared a later origin: %q", got)
	}
}

// Review nit: a reason change keeps the deferral's first time.
func TestIssue3617_DeferralKeepsSinceAcrossReasons(t *testing.T) {
	setupPane3617(t)
	id := "inst-r5-since"
	if err := os.MkdirAll(session.GetHooksDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(session.GetHooksDir(), id+".inbox-deferred"), []byte("no_launch_receipt\n1700000000"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := session.RecordInboxDeferred(id, "not_the_launched_agent"); err != nil {
		t.Fatal(err)
	}
	d, ok := session.LoadInboxDeferred(id)
	if !ok || d.Reason != "not_the_launched_agent" {
		t.Fatalf("marker %+v %v", d, ok)
	}
	if d.Since.Unix() != 1700000000 {
		t.Fatalf("a reason change reset since to %v: it understates how long the records waited", d.Since)
	}
}
