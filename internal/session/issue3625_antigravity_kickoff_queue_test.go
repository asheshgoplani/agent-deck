package session

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// Issue #3625: an Antigravity launch whose -m kickoff cannot be typed at start
// (agy waiting at its workspace-trust menu, or no composer in time while the
// pane still runs) used to fail the launch after 10m and drop the message. The
// kickoff now goes to the durable send queue (the queued-start sink), which
// types it once the composer is up, and the parent is told the child is
// blocked. A pane whose process exited still fails, and Claude/Codex are
// unchanged.

type issue3625Wait struct {
	gates send.PromptGates
	calls int
}

// issue3625Setup replaces the readiness wait, the queued-message sink and the
// parent notifier, and returns an Antigravity (or tool) instance that has a
// store (so a kickoff can be queued) and a parent.
func issue3625Setup(t *testing.T, tool string, waitErr error) (*Instance, *issue3625Wait, *[]string, *[]*KickoffQueued) {
	t.Helper()
	inst := NewInstanceWithTool("issue3625-child", t.TempDir(), tool)
	inst.ParentSessionID = "issue3625-parent"
	inst.storageSnapshot = &instanceStorageSnapshot{dbPath: filepath.Join(t.TempDir(), "state.db"), profile: "_test"}

	wait := &issue3625Wait{}
	prevWait := agentReadyWait
	agentReadyWait = func(_ send.AgentReadyChecker, _ string, _ time.Duration, gates send.PromptGates) error {
		wait.calls++
		wait.gates = gates
		return waitErr
	}
	t.Cleanup(func() { agentReadyWait = prevWait })

	prevRun := kickoffRunToken
	kickoffRunToken = func(*Instance) (string, error) { return issue3625Run, nil }
	t.Cleanup(func() { kickoffRunToken = prevRun })

	var queued []string
	t.Cleanup(SetQueuedMessageSink(func(profile, dir string, got *Instance, message string) error {
		if got != inst {
			t.Errorf("sink got instance %v, want the launched one", got.ID)
		}
		if run := got.KickoffRunToken(); run != issue3625Run {
			t.Errorf("sink saw KickoffRunToken %q, want the run the kickoff waited on (%q)", run, issue3625Run)
		}
		queued = append(queued, message)
		return nil
	}, time.Minute))

	var notified []*KickoffQueued
	prevNotify := notifyKickoffBlocked
	notifyKickoffBlocked = func(profile string, got *Instance, kq *KickoffQueued) {
		if got != inst {
			t.Errorf("notified for %v, want the launched child", got.ID)
		}
		notified = append(notified, kq)
	}
	t.Cleanup(func() { notifyKickoffBlocked = prevNotify })
	return inst, wait, &queued, &notified
}

// issue3625Run is the run token the stubbed pane reports.
const issue3625Run = "%7:4242"

// The exact -m text, multi-line and with shell metacharacters: what is queued
// must be byte-for-byte the user's message.
const issue3625Kickoff = "Fix the flaky test in ./pkg.\n$(rm -rf /) `id` ; echo \"done\"\n"

// The launch kickoff waits with RefuseOpenMenu so agy's setup menu ends the
// wait at once, and the menu error queues the exact kickoff, tells the parent
// which menu blocks the child, and is not a start failure.
func TestIssue3625_TrustMenuQueuesKickoffAndTellsParent(t *testing.T) {
	menuErr := &send.AntigravityMenuError{Menu: send.AntigravityMenuWorkspaceTrust}
	inst, wait, queued, notified := issue3625Setup(t, "antigravity", menuErr)

	err := inst.sendKickoffWhenReady(issue3625Kickoff)

	if !wait.gates.AntigravityComposer || !wait.gates.RefuseOpenMenu {
		t.Errorf("kickoff wait gates = %+v, want AntigravityComposer and RefuseOpenMenu", wait.gates)
	}
	if err != nil {
		t.Fatalf("sendKickoffWhenReady = %v; a kickoff blocked by the trust menu must be queued, not fail the launch and drop the message", err)
	}
	if len(*queued) != 1 || (*queued)[0] != issue3625Kickoff {
		t.Fatalf("queued = %q, want exactly the -m text once", *queued)
	}
	kq := inst.KickoffQueued()
	if kq == nil || kq.Menu != send.AntigravityMenuWorkspaceTrust {
		t.Fatalf("KickoffQueued() = %+v, want Menu %q", kq, send.AntigravityMenuWorkspaceTrust)
	}
	if len(*notified) != 1 || (*notified)[0].Menu != send.AntigravityMenuWorkspaceTrust {
		t.Fatalf("parent notifications = %+v, want one naming the workspace-trust menu", *notified)
	}
}

// No composer before the timeout while the pane still runs (a setup screen
// Agent Deck does not recognize): the kickoff is queued too.
func TestIssue3625_ReadyTimeoutWithLivePaneQueuesKickoff(t *testing.T) {
	timeout := fmt.Errorf("Antigravity composer not ready after %s; check the session for sign-in, workspace trust, or setup prompts", send.DefaultAgentReadyTimeout)
	inst, _, queued, notified := issue3625Setup(t, "antigravity", timeout)

	if err := inst.sendKickoffWhenReady(issue3625Kickoff); err != nil {
		t.Fatalf("sendKickoffWhenReady = %v; a live pane's kickoff must be queued, not dropped", err)
	}
	if len(*queued) != 1 || (*queued)[0] != issue3625Kickoff {
		t.Fatalf("queued = %q, want exactly the -m text once", *queued)
	}
	if kq := inst.KickoffQueued(); kq == nil || kq.Menu != "" {
		t.Fatalf("KickoffQueued() = %+v, want a queued kickoff with no recognized menu", kq)
	}
	if len(*notified) != 1 {
		t.Fatalf("parent notifications = %d, want 1", len(*notified))
	}
}

// "No, exit": the pane's process is gone. Nothing is queued for a dead
// session, the start fails, and the error says why and that nothing was sent.
func TestIssue3625_ExitedPaneFailsWithoutQueueing(t *testing.T) {
	exited := fmt.Errorf("%w before its composer was ready", send.ErrPaneExited)
	inst, _, queued, notified := issue3625Setup(t, "antigravity", exited)

	err := inst.sendKickoffWhenReady(issue3625Kickoff)
	if err == nil || !errors.Is(err, send.ErrPaneExited) {
		t.Fatalf("err = %v, want ErrPaneExited", err)
	}
	if !strings.Contains(err.Error(), "Antigravity exited") || !strings.Contains(err.Error(), "not sent") {
		t.Fatalf("err = %q, want it to say Antigravity exited and the message was not sent", err)
	}
	if len(*queued) != 0 || len(*notified) != 0 || inst.KickoffQueued() != nil {
		t.Fatalf("queued=%q notified=%d kq=%+v; an exited pane must not queue or notify", *queued, len(*notified), inst.KickoffQueued())
	}
}

// Claude and Codex: same gates as before (no RefuseOpenMenu), a readiness
// failure is still a failure, nothing is queued, the parent is not told.
func TestIssue3625_ClaudeAndCodexKickoffUnchanged(t *testing.T) {
	for _, tc := range []struct {
		tool  string
		gates send.PromptGates
	}{
		{"claude", send.PromptGates{ClaudeComposer: true}},
		{"codex", send.PromptGates{CodexPrompt: true}},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			inst, wait, queued, notified := issue3625Setup(t, tc.tool, errors.New("agent not ready after 10m0s"))
			err := inst.sendKickoffWhenReady(issue3625Kickoff)
			if err == nil || !strings.Contains(err.Error(), "waiting for agent to be ready: agent not ready after 10m0s") {
				t.Fatalf("err = %v, want the unchanged readiness failure", err)
			}
			if wait.gates != tc.gates {
				t.Fatalf("gates = %+v, want %+v (unchanged)", wait.gates, tc.gates)
			}
			if len(*queued) != 0 || len(*notified) != 0 || inst.KickoffQueued() != nil {
				t.Fatalf("queued=%q notified=%d; %s must not queue its kickoff", *queued, len(*notified), tc.tool)
			}
		})
	}
}

// The parent's record names the menu with fixed text: no pane text, and not
// the kickoff itself.
func TestIssue3625_ParentTextIsFixed(t *testing.T) {
	for _, menu := range []string{send.AntigravityMenuWorkspaceTrust, send.AntigravityMenuSignIn, send.AntigravityMenuSetup, ""} {
		text := kickoffBlockedParentText(&KickoffQueued{Menu: menu})
		if !strings.Contains(text, "queued") {
			t.Fatalf("menu %q: text %q does not say the kickoff is queued", menu, text)
		}
		if menu == send.AntigravityMenuWorkspaceTrust && !strings.Contains(text, "workspace-trust") {
			t.Fatalf("text %q does not name the workspace-trust prompt", text)
		}
	}
}

// The real parent path: one urgent record in the parent's inbox, on the same
// commit path as the idle-exit record, carrying only the fixed text. A
// session with no parent gets nothing.
func TestIssue3625_ParentInboxGetsBlockedRecord(t *testing.T) {
	f := newTurnTestFixture(t)
	prev := newKickoffNotifier
	newKickoffNotifier = func() *TransitionNotifier { return f.d.notifier }
	t.Cleanup(func() { newKickoffNotifier = prev })

	kq := &KickoffQueued{Menu: send.AntigravityMenuWorkspaceTrust}
	notifyParentKickoffBlocked("default", f.child, kq)

	events, err := ReadInboxEventsForDisplay(f.parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	var got []TransitionNotificationEvent
	for _, ev := range events {
		if ev.ChildSessionID == f.child.ID {
			got = append(got, ev)
		}
	}
	if len(got) != 1 {
		t.Fatalf("parent inbox records for the child = %+v, want one", got)
	}
	if got[0].Tier != TurnTierUrgent || got[0].Text != kickoffBlockedParentText(kq) {
		t.Fatalf("record = tier %q text %q, want urgent with the fixed blocked text", got[0].Tier, got[0].Text)
	}

	orphan := NewInstanceWithTool("issue3625-orphan", t.TempDir(), "antigravity")
	notifyParentKickoffBlocked("default", orphan, kq) // no parent: no record, no panic
}

// The queued kickoff is bound to the run it waited on: the sink sees the run
// token only while it queues the kickoff, never afterwards (a later
// group-queued -m of the same instance is not run-bound).
func TestIssue3625_QueuedKickoffCarriesItsRun(t *testing.T) {
	inst, _, queued, _ := issue3625Setup(t, "antigravity", &send.AntigravityMenuError{Menu: send.AntigravityMenuSignIn})
	if err := inst.sendKickoffWhenReady(issue3625Kickoff); err != nil {
		t.Fatal(err)
	}
	if len(*queued) != 1 {
		t.Fatalf("queued = %q, want one", *queued)
	}
	if run := inst.KickoffRunToken(); run != "" {
		t.Fatalf("KickoffRunToken after queueing = %q, want it cleared", run)
	}
}

// A run that was replaced or ended while the kickoff waited is not queued
// for: the start fails and says the message was not sent.
func TestIssue3625_KickoffNotQueuedForAReplacedRun(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after func() (string, error)
		want  string
	}{
		{"restarted", func() (string, error) { return "%7:9999", nil }, "restarted"},
		{"gone", func() (string, error) { return "", fmt.Errorf("%w: pane process exited", tmux.ErrRunGone) }, "Antigravity exited"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst, _, queued, notified := issue3625Setup(t, "antigravity", &send.AntigravityMenuError{Menu: send.AntigravityMenuWorkspaceTrust})
			calls := 0
			kickoffRunToken = func(*Instance) (string, error) {
				calls++
				if calls == 1 {
					return issue3625Run, nil
				}
				return tc.after()
			}
			err := inst.sendKickoffWhenReady(issue3625Kickoff)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "not sent") {
				t.Fatalf("err = %v, want a failed start mentioning %q and that the message was not sent", err, tc.want)
			}
			if len(*queued) != 0 || len(*notified) != 0 || inst.KickoffQueued() != nil {
				t.Fatalf("queued=%q notified=%d; a kickoff must not be queued for a run that ended", *queued, len(*notified))
			}
		})
	}
}

// Review round 1: only the -m kickoff is ever queued. The
// /fork command (sendMessageWhenReady) fails as before on a failed wait,
// without RefuseOpenMenu, and nothing is queued or told to the parent.
func TestIssue3625_ForkCommandIsNeverQueued(t *testing.T) {
	inst, wait, queued, notified := issue3625Setup(t, "antigravity", &send.AntigravityMenuError{Menu: send.AntigravityMenuWorkspaceTrust})
	err := inst.sendMessageWhenReady("/fork")
	if err == nil || !strings.Contains(err.Error(), "waiting for agent to be ready") {
		t.Fatalf("err = %v, want the plain readiness failure", err)
	}
	if wait.gates.RefuseOpenMenu {
		t.Fatalf("gates = %+v; the /fork wait must not refuse a menu", wait.gates)
	}
	if len(*queued) != 0 || len(*notified) != 0 || inst.KickoffQueued() != nil {
		t.Fatalf("queued=%q notified=%d; /fork must never be queued", *queued, len(*notified))
	}
}

// The parent's not-typed record is fixed text for every reason: never pane
// text, the kickoff or a child error.
func TestIssue3625_KickoffNotTypedTextIsFixed(t *testing.T) {
	for _, why := range []string{KickoffEndRunEnded, KickoffEndBudget, KickoffEndCancel, KickoffEndFailed, KickoffEndUnknown} {
		text := KickoffNotTypedText(why)
		if !strings.Contains(text, "kickoff") {
			t.Fatalf("%s: text %q does not name the kickoff", why, text)
		}
		if why != KickoffEndUnknown && !strings.Contains(text, "NOT typed") {
			t.Fatalf("%s: text %q does not say it was not typed", why, text)
		}
	}
}

// The real parent path for a kickoff that ended untyped: one urgent record.
func TestIssue3625_ParentInboxGetsNotTypedRecord(t *testing.T) {
	f := newTurnTestFixture(t)
	prev := newKickoffNotifier
	newKickoffNotifier = func() *TransitionNotifier { return f.d.notifier }
	t.Cleanup(func() { newKickoffNotifier = prev })

	if !NotifyParentKickoffNotTyped("default", f.child, "01TESTSEND", KickoffEndRunEnded) {
		t.Fatal("record not committed")
	}
	events, err := ReadInboxEventsForDisplay(f.parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	var got []TransitionNotificationEvent
	for _, ev := range events {
		if ev.ChildSessionID == f.child.ID {
			got = append(got, ev)
		}
	}
	if len(got) != 1 || got[0].Tier != TurnTierUrgent || got[0].Text != KickoffNotTypedText(KickoffEndRunEnded) {
		t.Fatalf("parent inbox records = %+v, want one urgent record with the fixed run-ended text", got)
	}
	orphan := NewInstanceWithTool("issue3625-orphan", t.TempDir(), "antigravity")
	if NotifyParentKickoffNotTyped("default", orphan, "01TESTSEND", KickoffEndBudget) {
		t.Fatal("a session with no parent got a record")
	}
}

// Review nit (#3631): a failed first run read must fail closed. Even if a
// later read succeeds, the kickoff is not queued for a run it was not
// proven to have waited on.
func TestIssue3625_FirstRunReadFailureFailsClosed(t *testing.T) {
	inst, _, queued, notified := issue3625Setup(t, "antigravity", &send.AntigravityMenuError{Menu: send.AntigravityMenuWorkspaceTrust})
	calls := 0
	kickoffRunToken = func(*Instance) (string, error) {
		calls++
		if calls == 1 {
			return "", fmt.Errorf("tmux: server busy")
		}
		return issue3625Run, nil
	}
	err := inst.sendKickoffWhenReady(issue3625Kickoff)
	if err == nil || !strings.Contains(err.Error(), "not sent") {
		t.Fatalf("err = %v, want a failed start saying the message was not sent", err)
	}
	if len(*queued) != 0 || len(*notified) != 0 || inst.KickoffQueued() != nil {
		t.Fatalf("queued=%q notified=%d; a kickoff must not be queued for an unknown run", *queued, len(*notified))
	}
}
