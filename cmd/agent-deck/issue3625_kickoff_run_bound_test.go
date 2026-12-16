package main

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/core"
	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/sendqueue"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Issue #3625 rework (review blockers B1 and B4). An Antigravity -m kickoff
// its start could not type is queued bound to the run that started it. It is
// typed into that run at most once, never into a later run of the session,
// and whenever it ends without a confirmed typing the parent is told once.

type issue3625RunBound struct {
	target  *session.Instance
	dir     string
	rec     *sendqueue.Record
	menu    atomic.Bool // the stub child refuses untyped while set (agy's trust menu)
	mu      sync.Mutex
	typed   []string
	notices []string
	done    chan struct{}
}

func (h *issue3625RunBound) typedNow() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.typed...)
}

func (h *issue3625RunBound) noticesNow() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.notices...)
}

// issue3625RunBoundSetup starts an Antigravity session's pane, queues its
// kickoff bound to that run (what StartWithMessage does at a trust menu), and
// starts the worker with a stub child that refuses untyped while h.menu is
// set and otherwise "types" the message.
func issue3625RunBoundSetup(t *testing.T, budget time.Duration) *issue3625RunBound {
	t.Setenv("AGENTDECK_EVENTS_BUS", "off")
	t.Setenv("AGENTDECK_SEND_WORKER_POLL", "40ms")
	t.Setenv("AGENTDECK_SEND_RETRY_BACKOFF_MAX", "100ms")
	t.Setenv("AGENTDECK_SEND_LAND_WINDOW", "300ms")
	skipIfNoTmuxBinaryCLI(t)
	profile := "_test_issue3625_run_bound"
	h := &issue3625RunBound{done: make(chan struct{})}
	h.menu.Store(true)
	h.target = session.NewInstanceWithTool("agy-child", t.TempDir(), "antigravity")
	h.target.GroupPath = session.DefaultGroupPath
	t.Cleanup(func() { _ = h.target.GetTmuxSession().Kill() })
	storage, err := session.NewStorageWithProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveSessionData(storage, []*session.Instance{h.target}, nil); err != nil {
		t.Fatal(err)
	}
	_ = storage.Close()
	if err := h.target.GetTmuxSession().Start("sleep 600"); err != nil {
		t.Fatal(err)
	}
	run, err := h.target.GetTmuxSession().RunToken()
	if err != nil {
		t.Fatalf("RunToken of the live pane: %v", err)
	}
	h.dir = t.TempDir()
	t.Cleanup(core.SetSendWorkerSpawnForTest(func(string, string) error { return nil }))
	if err := core.EnqueueKickoffForRun(profile, h.dir, h.target, "OLD KICKOFF", run); err != nil {
		t.Fatal(err)
	}
	recs, _ := sendqueue.List(sendqueue.Dir(h.dir), h.target.ID)
	if len(recs) != 1 {
		t.Fatalf("queued records = %+v, want one", recs)
	}
	h.rec = recs[0]
	if budget > 0 {
		h.rec, err = sendqueue.Update(sendqueue.Dir(h.dir), h.rec.SendID, time.Now(), func(r *sendqueue.Record) {
			r.Deadline = time.Now().Add(budget).UTC().Format(time.RFC3339Nano)
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	prevChild := sendChildGuarded
	sendChildGuarded = func(_, _, message, resultPath string) (int, func() int, error) {
		if h.menu.Load() {
			_ = os.WriteFile(resultPath, []byte(`{"success":false,"delivery":"menu_open","error":"interactive menu open: input prompt unavailable; no keys typed"}`), 0o600)
			return 4242, func() int { return 1 }, nil
		}
		h.mu.Lock()
		h.typed = append(h.typed, message)
		h.mu.Unlock()
		_ = os.WriteFile(resultPath, []byte(`{"success":true,"submitted":true,"delivery":"submitted"}`), 0o600)
		return 4242, func() int { return 0 }, nil
	}
	t.Cleanup(func() { sendChildGuarded = prevChild })
	prevNotify := notifyKickoffNotTyped
	notifyKickoffNotTyped = func(_ string, r *sendqueue.Record, why string) {
		h.mu.Lock()
		h.notices = append(h.notices, why)
		h.mu.Unlock()
	}
	t.Cleanup(func() { notifyKickoffNotTyped = prevNotify })

	go func() { deliverQueued(profile, sendqueue.Dir(h.dir), h.rec); close(h.done) }()
	// The worker sits at the menu, refusing untyped.
	time.Sleep(400 * time.Millisecond)
	if got := h.typedNow(); len(got) != 0 {
		t.Fatalf("typed at the menu: %q", got)
	}
	return h
}

func (h *issue3625RunBound) wait(t *testing.T, max time.Duration) *sendqueue.Record {
	t.Helper()
	select {
	case <-h.done:
	case <-time.After(max):
		got, _ := sendqueue.Load(sendqueue.Dir(h.dir), h.rec.SendID)
		t.Fatalf("the worker still holds the kickoff after %s (record %s %q): it waits for a later run instead of dropping it", max, got.State, got.Reason)
	}
	got, err := sendqueue.Load(sendqueue.Dir(h.dir), h.rec.SendID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// B1: the run that queued the kickoff ends (stop, restart, "No, exit") and
// a later run of the same session reaches its composer. The old kickoff is
// dropped untyped, the parent is told once, and nothing reaches the later run.
func TestIssue3625_QueuedKickoffNeverTypedIntoLaterRun(t *testing.T) {
	for _, tc := range []struct {
		name  string
		event func(t *testing.T, h *issue3625RunBound)
	}{
		{"stopped then started again", func(t *testing.T, h *issue3625RunBound) {
			if err := h.target.GetTmuxSession().Kill(); err != nil {
				t.Fatal(err)
			}
			time.Sleep(200 * time.Millisecond)
			if err := h.target.GetTmuxSession().Start("sleep 600"); err != nil {
				t.Fatal(err)
			}
		}},
		{"restarted", func(t *testing.T, h *issue3625RunBound) {
			if err := h.target.GetTmuxSession().RespawnPane("sleep 600"); err != nil {
				t.Fatal(err)
			}
		}},
		{"exited and never restarted", func(t *testing.T, h *issue3625RunBound) {
			if err := h.target.GetTmuxSession().Kill(); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := issue3625RunBoundSetup(t, 0)
			tc.event(t, h)
			h.menu.Store(false) // the later run's composer is up
			got := h.wait(t, 10*time.Second)
			if typed := h.typedNow(); len(typed) != 0 {
				t.Fatalf("the stale kickoff was typed into a later run of the session: %q (record %s)", typed, got.State)
			}
			if got.State != sendqueue.StateFailed || !strings.HasPrefix(got.Reason, "dropped, not typed") {
				t.Fatalf("record = %s %q, want failed and dropped, not typed", got.State, got.Reason)
			}
			if n := h.noticesNow(); len(n) != 1 || n[0] != session.KickoffEndRunEnded {
				t.Fatalf("parent notices = %q, want exactly one %q", n, session.KickoffEndRunEnded)
			}
		})
	}
}

// Guard: the same run's composer comes up after the menu. The kickoff is
// typed exactly once and the parent gets no not-typed notice.
func TestIssue3625_QueuedKickoffTypedOnceIntoItsRun(t *testing.T) {
	h := issue3625RunBoundSetup(t, 0)
	h.menu.Store(false)
	got := h.wait(t, 10*time.Second)
	if typed := h.typedNow(); len(typed) != 1 || typed[0] != "OLD KICKOFF" {
		t.Fatalf("typed = %q, want the kickoff exactly once", typed)
	}
	if got.State != sendqueue.StateSubmitted && got.State != sendqueue.StateLanded {
		t.Fatalf("record = %s %q, want submitted", got.State, got.Reason)
	}
	if n := h.noticesNow(); len(n) != 0 {
		t.Fatalf("parent notices = %q, want none for a typed kickoff", n)
	}
}

// B4 (also opus should-fix 1): the guarded queue child's readiness wait
// ends with no menu Agent Deck recognizes (a reworded trust title, an update
// prompt) or with the pane's process gone. Nothing was typed, so the queued
// kickoff stays queued for a retry; it is never settled as typed with an
// unknown outcome.
func TestIssue3625_GuardedReadyFailureStaysQueued(t *testing.T) {
	unknownScreen := &issue3625UnknownScreen{}
	timeoutErr := send.WaitForAgentReady(unknownScreen, "antigravity", 600*time.Millisecond,
		send.PromptGates{AntigravityComposer: true, RefuseOpenMenu: true})
	if timeoutErr == nil {
		t.Fatal("the wait reported ready on a screen with no composer")
	}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"recognised menu", &send.AntigravityMenuError{Menu: send.AntigravityMenuWorkspaceTrust}},
		{"unrecognised screen, timeout", timeoutErr},
		{"pane exited", fmt.Errorf("%w before the Antigravity composer was ready", send.ErrPaneExited)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg, code, data := readyFailure("agy-child", "id1", tc.err)
			payload := map[string]interface{}{}
			for k, v := range data {
				payload[k] = v
			}
			payload["success"], payload["error"], payload["code"] = false, msg, code
			rec := &sendqueue.Record{SendID: "X", State: sendqueue.StateTyping, Tool: "antigravity", RequireInputPrompt: true}
			set := func(fn func(*sendqueue.Record)) error { fn(rec); return nil }
			applyChildResult(rec, payload, 1, true, set)
			if rec.State != sendqueue.StateQueued || rec.Final() {
				t.Fatalf("state=%s verdict=%s final=%v reason=%q; nothing was typed, so the kickoff must stay queued for a retry", rec.State, rec.Verdict, rec.Final(), rec.Reason)
			}
		})
	}
}

// issue3625UnknownScreen is an idle agy pane showing a screen no menu
// pattern knows and no composer.
type issue3625UnknownScreen struct{}

func (issue3625UnknownScreen) GetStatus() (string, error) { return "waiting", nil }
func (issue3625UnknownScreen) CapturePaneFresh() (string, error) {
	return "Antigravity 2.0 is available\n  Install now?   Later\n", nil
}

// B4 and should-fix (fable 3, opus 1): a kickoff whose composer never came up
// within the retry budget fails untyped and the parent is told once.
func TestIssue3625_KickoffBudgetEndTellsParent(t *testing.T) {
	h := issue3625RunBoundSetup(t, 300*time.Millisecond) // the budget ends while the menu still refuses the kickoff
	got := h.wait(t, 10*time.Second)
	if got.State != sendqueue.StateFailed || len(h.typedNow()) != 0 {
		t.Fatalf("record = %s %q typed=%q, want failed untyped", got.State, got.Reason, h.typedNow())
	}
	if n := h.noticesNow(); len(n) != 1 || n[0] != session.KickoffEndBudget {
		t.Fatalf("parent notices = %q, want exactly one %q", n, session.KickoffEndBudget)
	}
}
