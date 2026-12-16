package session

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/send"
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

	var queued []string
	t.Cleanup(SetQueuedMessageSink(func(profile, dir string, got *Instance, message string) error {
		if got != inst {
			t.Errorf("sink got instance %v, want the launched one", got.ID)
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

// The exact -m text, multi-line and with shell metacharacters: what is queued
// must be byte-for-byte the user's message.
const issue3625Kickoff = "Fix the flaky test in ./pkg.\n$(rm -rf /) `id` ; echo \"done\"\n"

// The launch kickoff waits with RefuseOpenMenu so agy's setup menu ends the
// wait at once, and the menu error queues the exact kickoff, tells the parent
// which menu blocks the child, and is not a start failure.
func TestIssue3625_TrustMenuQueuesKickoffAndTellsParent(t *testing.T) {
	menuErr := &send.AntigravityMenuError{Menu: send.AntigravityMenuWorkspaceTrust}
	inst, wait, queued, notified := issue3625Setup(t, "antigravity", menuErr)

	err := inst.sendMessageWhenReady(issue3625Kickoff)

	if !wait.gates.AntigravityComposer || !wait.gates.RefuseOpenMenu {
		t.Errorf("kickoff wait gates = %+v, want AntigravityComposer and RefuseOpenMenu", wait.gates)
	}
	if err != nil {
		t.Fatalf("sendMessageWhenReady = %v; a kickoff blocked by the trust menu must be queued, not fail the launch and drop the message", err)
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

	if err := inst.sendMessageWhenReady(issue3625Kickoff); err != nil {
		t.Fatalf("sendMessageWhenReady = %v; a live pane's kickoff must be queued, not dropped", err)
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

	err := inst.sendMessageWhenReady(issue3625Kickoff)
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
			err := inst.sendMessageWhenReady(issue3625Kickoff)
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
