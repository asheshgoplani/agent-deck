package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/procowner"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3617, round 6. The receipt refresh is removed (a child of the
// proven Claude could open its gate), the unknown hook's turn-origin clear
// is a compare-and-delete under the origin lock, and a Claude started by
// hand beside a live proven one defers visibly. Every test here asserts the
// required behaviour, so on the round-5 head it fails by assertion.

// Round 6, finding 1 (decision 1). The pane root is the instance's own
// agent but marks nothing the rule can read; an agent proven earlier in
// this receipt generation (not the root: a spawn-window child credited to
// itself) is gone. A later direct child of the root (a `claude -p` the
// root's Bash tool exec'd) must not become the owner: no refresh, no drain.
func TestIssue3617_NoRefreshAfterProvenChildOfMarkerlessRootIsGone(t *testing.T) {
	root := paneProc{oldAgent: true, noRecord: true}
	child := paneProc{comm: "claude", noRecord: true, spawn: "bash"}
	home := setupPane3617(t)
	bindStored3617(t, p3617Own)
	queue3617(t, "r6-b", true)
	out := hookInPane(t, home, paneOpts{chain: []paneProc{root, child}, receipt: "leader-only", payload: prompt3617r4(p3617Child),
		beforeGo: func([]int) { writeOwnerProven3617(t, os.Getpid(), "1") }})
	requireKept3617(t, out, "r6-b", "a direct child of a marker-less pane root after a proven non-leader agent is gone")
	if n := receiptMembers3617(t); n != 0 {
		t.Fatalf("the child was added to the receipt (%d members)", n)
	}
}

// Round 6, finding 1 (decision 1). The pane root is a child subreaper (a
// supervisor-style wrapper). The proven own Claude dies while a child
// Claude it exec'd still runs; the kernel re-parents the child to the pane
// root, so it is "the pane root's direct child, proven agent gone". It must
// not become the owner. The plain root is the control.
func TestIssue3617_OrphanUnderSubreaperPaneRootNeverAdopted(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("child subreaper and /proc are Linux's")
	}
	for _, sub := range []bool{false, true} {
		name := "plain pane root"
		if sub {
			name = "subreaper pane root"
		}
		t.Run(name, func(t *testing.T) {
			home := setupPane3617(t)
			bindStored3617(t, p3617Own)
			queue3617(t, "r6-orphan", true)
			out, cPPID, leader := orphanPane3617r6(t, home, sub)
			if sub && cPPID != leader {
				t.Skipf("the orphan was not re-parented to the pane root (ppid %d, root %d)", cPPID, leader)
			}
			if n := receiptMembers3617(t); n != 1 {
				t.Errorf("the orphaned child was added to the receipt (%d members, want the proven Claude alone)", n)
			}
			requireKept3617(t, out, "r6-orphan", "an orphaned child Claude of the dead owner")
		})
	}
}

// Round 6, finding 2 (decision 2). An unknown hook set the origin; its Stop
// races the owner's unattended prompt. The owner's origin must survive
// every interleaving: the unknown clear compares and deletes under the
// origin lock, so it either ran first or finds the owner's origin (no
// token) and leaves it.
func TestIssue3617_UnknownClearNeverRemovesTheOwnersRacingOrigin(t *testing.T) {
	setupPane3617(t)
	id := "inst-r6-race"
	t.Cleanup(func() { session.ClearTurnOrigin(id) })
	lost := 0
	const n = 1000
	for i := 0; i < n; i++ {
		session.ClearTurnOrigin(id)
		if err := session.RecordTurnOriginFor(id, "child", orderPrompt3617r5, false); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); session.EndTurnOrigin(id, "child", false) }()
		go func() {
			defer wg.Done()
			_ = session.RecordTurnOriginFor(id, "own", heartbeatPrompt3617r5, true)
		}()
		wg.Wait()
		if session.LoadTurnOrigin(id) != session.TurnOriginHeartbeat {
			lost++
		}
	}
	if lost > 0 {
		t.Fatalf("the owner's unattended origin was cleared by an unknown hook's Stop in %d/%d races", lost, n)
	}
}

// Round 6 (decision 3). The proven own Claude is still alive (suspended
// with Ctrl-Z, or a background job) and the user starts a Claude by hand in
// the pane's shell. It is not below the proven one, so it is no child of a
// healthy session: it drains nothing, owns nothing, and its wait is
// visible, with the cure.
func TestIssue3617_HandStartedBesideLiveProvenClaudeDefersVisibly(t *testing.T) {
	home := setupPane3617(t)
	bindStored3617(t, p3617Own)
	queue3617(t, "r6-beside", true)
	shell := paneProc{comm: "bash", noRecord: true}
	out := hookInPane(t, home, paneOpts{chain: []paneProc{shell, own3617r4}, receipt: "leader-only", payload: prompt3617r4(p3617Own),
		beforeGo: func([]int) { writeOwnerProven3617(t, os.Getpid(), "") }})
	requireKept3617(t, out, "r6-beside", "a hand-started Claude while the proven one lives")
	if n := receiptMembers3617(t); n != 0 {
		t.Fatalf("the hand-started Claude was added to the receipt (%d members)", n)
	}
	requireVisibleDeferral3617r6(t, "a hand-started Claude beside a live proven one")
	if got := ownerProvenPID3617(t); got != os.Getpid() {
		t.Fatalf("the proven owner changed to %d", got)
	}
}

// Round 6 (nit). The proven-owner marker is rewritten only when it
// changes: recording the same agent in the same receipt again leaves the
// file in place (same inode: WriteHookMarker replaces by rename).
func TestIssue3617_OwnerProvenWrittenOnlyOnChange(t *testing.T) {
	setupPane3617(t)
	r := &procowner.Receipt{Generation: 7, Leader: procowner.Member{PID: os.Getpid(), StartID: procStart3617(t, os.Getpid())}}
	path := filepath.Join(getHooksDir(), p3617Instance+session.OwnerProvenSuffix)
	if err := session.RecordOwnerProven(p3617Instance, r, os.Getpid()); err != nil {
		t.Fatal(err)
	}
	first, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := session.RecordOwnerProven(p3617Instance, r, os.Getpid()); err != nil {
		t.Fatal(err)
	}
	second, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(first, second) {
		t.Fatal("an unchanged proven owner was written again")
	}
}

// requireVisibleDeferral3617r6 asserts the deferral marker names
// not_the_launched_agent and its cure is a restart through Agent Deck.
func requireVisibleDeferral3617r6(t *testing.T, what string) {
	t.Helper()
	d, ok := session.LoadInboxDeferred(p3617Instance)
	if !ok {
		t.Fatalf("HIDDEN DEFERRAL (%s): no inbox-deferred marker, so no status, no TTL hold, no drain hint", what)
	}
	if d.Reason != "not_the_launched_agent" {
		t.Fatalf("%s: deferral reason %q, want not_the_launched_agent", what, d.Reason)
	}
	if !strings.Contains(d.Cure(), session.InboxDeferredCure) {
		t.Fatalf("%s: cure %q does not name %q", what, d.Cure(), session.InboxDeferredCure)
	}
}

// orphanPane3617r6 runs: fake tmux -> leader (perl; a child subreaper when
// subreaper is true) -> X (the proven own Claude, a receipt member) -> C (a
// child Claude that X's Bash tool exec'd: X's direct child). X then exits
// while C runs, and C fires a prompt hook as its own agent.
func orphanPane3617r6(t *testing.T, home string, subreaper bool) (out string, cPPID, leaderPID int) {
	t.Helper()
	if runtime.GOARCH != "amd64" {
		t.Skip("prctl syscall number is amd64's")
	}
	perl, err := exec.LookPath("perl")
	if err != nil {
		t.Skip("no perl")
	}
	bin := channelsCLIBinary(t)
	dir := t.TempDir()
	sh, _ := os.ReadFile("/bin/sh")
	for _, n := range []string{"tmux", "claude"} {
		if err := os.WriteFile(filepath.Join(dir, n), sh, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	w := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	w("payload", prompt3617r4(p3617Child))
	sub := ""
	if subreaper {
		sub = "syscall(157, 36, 1, 0, 0, 0) == 0 or die 'prctl';\n"
	}
	w("leader.pl", sub+`open(my $f, '>', '`+dir+`/pid0') or die; print $f "$$\n"; close $f;
my $pid = fork(); if ($pid == 0) { exec('`+dir+`/claude', '`+dir+`/level1.sh') or die; }
while (! -e '`+dir+`/rc') { waitpid(-1, 1); select(undef, undef, undef, 0.01); }
waitpid(-1, 1);
`)
	w("tmux.sh", "export TMUX=/tmp/fake-tmux-3617,$$,0\nunset CLAUDE_PID CLAUDE_PROJECT_DIR\n"+perl+" "+dir+"/leader.pl\ntrue\n")
	// X: a modern Claude; C is started the way a Bash tool call that execs
	// starts it (CLAUDE_PID=X, no CLAUDE_PROJECT_DIR), as X's direct child.
	w("level1.sh", "echo $$ > "+dir+"/pid1\nexport CLAUDE_PID=$$\nunset CLAUDE_PROJECT_DIR\n"+
		dir+"/claude "+dir+"/level2.sh &\nwhile [ ! -e "+dir+"/xdie ]; do sleep 0.01; done\nexit 0\n")
	w("level2.sh", "echo $$ > "+dir+"/pid2\nwhile [ ! -e "+dir+"/go ]; do sleep 0.01; done\n"+
		"export CLAUDE_PID=$$\nexport CLAUDE_PROJECT_DIR=/tmp/project-3617\nunset CLAUDE_CONFIG_DIR\n"+
		bin+" hook-handler < "+dir+"/payload > "+dir+"/out 2> "+dir+"/err\necho $? > "+dir+"/rc\n")
	cmd := exec.Command(filepath.Join(dir, "tmux"), filepath.Join(dir, "tmux.sh"))
	cmd.Env = agentDeckTestEnv(home, []string{"AGENTDECK_INSTANCE_ID=" + p3617Instance, "AGENTDECK_NO_CHILDREN_CONTEXT=1", "AGENTDECK_DSP_MODE=1", "CLAUDE_JOB_DIR="})
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	readPID := func(n string) int {
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			data, _ := os.ReadFile(filepath.Join(dir, n))
			if s := strings.TrimSpace(string(data)); s != "" {
				p, _ := strconv.Atoi(s)
				return p
			}
			time.Sleep(5 * time.Millisecond)
		}
		_ = cmd.Process.Kill()
		t.Fatalf("%s never written", n)
		return 0
	}
	p0, p1, p2 := readPID("pid0"), readPID("pid1"), readPID("pid2")
	// The spawn attributed X below the leader; X's own hook proved it.
	if err := session.ClaimLaunchReceiptForTest(p3617Instance, p0, p1); err != nil {
		t.Fatal(err)
	}
	writeOwnerProven3617(t, p1, "")
	// X exits (crash, /exit, kill) while its child runs.
	_ = os.WriteFile(filepath.Join(dir, "xdie"), nil, 0o600)
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, err := os.Stat("/proc/" + strconv.Itoa(p1)); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("X never went away")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if data, err := os.ReadFile("/proc/" + strconv.Itoa(p2) + "/stat"); err == nil {
		st := string(data)
		if f := strings.Fields(st[strings.LastIndexByte(st, ')')+1:]); len(f) > 1 {
			cPPID, _ = strconv.Atoi(f[1])
		}
	}
	_ = os.WriteFile(filepath.Join(dir, "go"), nil, 0o600)
	if err := cmd.Wait(); err != nil {
		t.Fatalf("fake pane: %v", err)
	}
	rc, _ := os.ReadFile(filepath.Join(dir, "rc"))
	if strings.TrimSpace(string(rc)) != "0" {
		e, _ := os.ReadFile(filepath.Join(dir, "err"))
		t.Fatalf("hook rc %q: %s", rc, e)
	}
	o, _ := os.ReadFile(filepath.Join(dir, "out"))
	return string(o), cPPID, p0
}
