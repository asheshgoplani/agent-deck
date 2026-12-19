package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
	typed   []string
	notices []string
}

// Refuse the first attempt at the menu. On retry, change the pane after the
// worker checked the run but before the delivery child checks it again.
// A nil transition keeps the menu up until the budget expires.
func issue3625RunBoundSetup(t *testing.T, budget time.Duration, transition func(*issue3625RunBound)) *issue3625RunBound {
	t.Helper()
	t.Setenv("AGENTDECK_EVENTS_BUS", "off")
	t.Setenv("AGENTDECK_SEND_WORKER_POLL", "40ms")
	t.Setenv("AGENTDECK_SEND_RETRY_BACKOFF_MAX", "100ms")
	t.Setenv("AGENTDECK_SEND_LAND_WINDOW", "300ms")
	skipIfNoTmuxBinaryCLI(t)
	profile := "_test_issue3625_run_bound"
	h := &issue3625RunBound{}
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
	defer storage.Close()
	if err := h.target.GetTmuxSession().Start("sleep 600"); err != nil {
		t.Fatal(err)
	}
	run, err := h.target.GetTmuxSession().RunToken()
	if err != nil {
		t.Fatalf("RunToken of the live pane: %v", err)
	}
	h.dir = filepath.Dir(storage.Path())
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

	t.Setenv(queueSendIDEnv, h.rec.SendID)
	attempts := 0
	prevChild := sendChildGuarded
	sendChildGuarded = func(_, _, message, resultPath string) (int, func() int, error) {
		attempts++
		if attempts == 1 || transition == nil {
			_ = os.WriteFile(resultPath, []byte(`{"success":false,"delivery":"menu_open","error":"interactive menu open: input prompt unavailable; no keys typed"}`), 0o600)
			return 4242, func() int { return 1 }, nil
		}
		if attempts == 2 {
			transition(h)
		}
		if queuedRunRefusal(storage, h.target.GetTmuxSession()) != "" {
			_ = os.WriteFile(resultPath, []byte(`{"success":false,"delivery":"run_ended","error":"run ended; no keys typed"}`), 0o600)
			return 4242, func() int { return 1 }, nil
		}
		h.typed = append(h.typed, message)
		_ = os.WriteFile(resultPath, []byte(`{"success":true,"submitted":true,"delivery":"submitted"}`), 0o600)
		return 4242, func() int { return 0 }, nil
	}
	t.Cleanup(func() { sendChildGuarded = prevChild })
	prevNotify := notifyKickoffNotTyped
	notifyKickoffNotTyped = func(_ string, r *sendqueue.Record, why string) {
		h.notices = append(h.notices, why)
	}
	t.Cleanup(func() { notifyKickoffNotTyped = prevNotify })

	deliverQueued(profile, sendqueue.Dir(h.dir), h.rec)
	if transition != nil && attempts < 2 {
		t.Fatalf("worker stopped before retry, attempts = %d", attempts)
	}
	return h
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
			h := issue3625RunBoundSetup(t, 0, func(h *issue3625RunBound) { tc.event(t, h) })
			got := h.rec
			if typed := h.typed; len(typed) != 0 {
				t.Fatalf("the stale kickoff was typed into a later run of the session: %q (record %s)", typed, got.State)
			}
			if got.State != sendqueue.StateFailed || !strings.HasPrefix(got.Reason, "dropped, not typed") {
				t.Fatalf("record = %s %q, want failed and dropped, not typed", got.State, got.Reason)
			}
			if n := h.notices; len(n) != 1 || n[0] != session.KickoffEndRunEnded {
				t.Fatalf("parent notices = %q, want exactly one %q", n, session.KickoffEndRunEnded)
			}
		})
	}
}

// Guard: the same run's composer comes up after the menu. The kickoff is
// typed exactly once and the parent gets no not-typed notice.
func TestIssue3625_QueuedKickoffTypedOnceIntoItsRun(t *testing.T) {
	h := issue3625RunBoundSetup(t, 0, func(*issue3625RunBound) {})
	got := h.rec
	if typed := h.typed; len(typed) != 1 || typed[0] != "OLD KICKOFF" {
		t.Fatalf("typed = %q, want the kickoff exactly once", typed)
	}
	if got.State != sendqueue.StateSubmitted && got.State != sendqueue.StateLanded {
		t.Fatalf("record = %s %q, want submitted", got.State, got.Reason)
	}
	if n := h.notices; len(n) != 0 {
		t.Fatalf("parent notices = %q, want none for a typed kickoff", n)
	}
}

// Review round 1: the guarded queue child's readiness wait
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

// Review round 1: a kickoff whose composer never came up
// within the retry budget fails untyped and the parent is told once.
func TestIssue3625_KickoffBudgetEndTellsParent(t *testing.T) {
	h := issue3625RunBoundSetup(t, 300*time.Millisecond, nil) // the budget ends while the menu still refuses the kickoff
	got := h.rec
	if got.State != sendqueue.StateFailed || len(h.typed) != 0 {
		t.Fatalf("record = %s %q typed=%q, want failed untyped", got.State, got.Reason, h.typed)
	}
	if n := h.notices; len(n) != 1 || n[0] != session.KickoffEndBudget {
		t.Fatalf("parent notices = %q, want exactly one %q", n, session.KickoffEndBudget)
	}
}

type issue3625Composer struct {
	mockSendRetryTarget
	afterPaste string
}

func (p *issue3625Composer) CapturePaneFresh() (string, error) {
	if p.sendKeysCalls > 0 {
		return p.afterPaste, nil
	}
	return p.mockSendRetryTarget.CapturePaneFresh()
}

func TestIssue3625_QueuedKickoffPreservesDraft(t *testing.T) {
	frame := func(body string) string {
		return "────────────────\n> " + body + "\n────────────────\n? for shortcuts\n"
	}
	empty, draft := frame(""), frame("my unfinished draft")
	for _, tc := range []struct {
		name    string
		panes   []string
		blocked bool
	}{
		{"draft", []string{draft}, true},
		{"continuation", []string{frame("\n  second line")}, true},
		{"draft appears before paste", []string{empty, draft}, true},
		{"own paste", []string{empty}, false},
		{"older draft", []string{draft + empty}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pane := &issue3625Composer{afterPaste: frame("queued kickoff")}
			pane.panes = tc.panes
			tun := testGuardTuning(sendRetryOptions{maxRetries: 1})
			tun.requireInputPrompt = true
			res, err := executeSend(pane, "antigravity", "queued kickoff", false, tun)
			if !tc.blocked {
				if err != nil || pane.sendKeysCalls != 1 {
					t.Fatalf("send calls = %d, error = %v", pane.sendKeysCalls, err)
				}
				return
			}
			if err == nil || !res.untyped || pane.sendKeysCalls != 0 || !notSentDeliveries[res.delivery] {
				t.Fatalf("expected a retry without typing, calls = %d, delivery = %q, error = %v", pane.sendKeysCalls, res.delivery, err)
			}
		})
	}
}

func TestIssue3625_QueuedKickoffCompatibleTool(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("AGENT_DECK_HOME", "")
	t.Cleanup(session.ClearUserConfigCache)
	writeAddUserConfig(t, home, `[tools.agwrap]
command = "agy-wrapper"
compatible_with = "antigravity"
`)
	settings := filepath.Join(home, ".config", "agent-deck", "settings.json")
	if err := os.WriteFile(settings, []byte(`{"cleanupPeriodDays":36500}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !session.IsAntigravityCompatible("agwrap") {
		t.Fatal("fixture config not loaded")
	}
	for _, tool := range []string{"antigravity", "agwrap"} {
		t.Run(tool, func(t *testing.T) {
			frame := "────────────────\n> \n────────────────\n? for shortcuts\n"
			pane := &mockSendRetryTarget{statuses: []string{"active", "waiting"}, panes: []string{frame}}
			if err := send.WaitForAgentReady(pane, tool, 3*time.Second, sendReadyGates(tool, true)); err != nil {
				t.Fatal(err)
			}
			tun := testGuardTuning(sendRetryOptions{maxRetries: 1})
			tun.requireInputPrompt = true
			res, err := executeSend(pane, tool, "queued kickoff", false, tun)
			if err != nil || pane.sendKeysCalls != 1 {
				t.Errorf("ready composer, detector=%q, calls=%d, delivery=%s, untyped=%v, error=%v", session.PromptDetectorTool(tool), pane.sendKeysCalls, res.delivery, res.untyped, err)
			}
		})
	}
}

// The delivery child must still know which run to check when it reaches
// the composer. Losing the queue record cannot turn this into a direct send.
func TestIssue3631MissingQueueRecord(t *testing.T) {
	storage, err := session.NewStorageWithProfile("_test_missing_record")
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	target := session.NewInstanceWithTool("agy-child", t.TempDir(), "antigravity")
	t.Setenv(queueSendIDEnv, strings.Repeat("0", 26))
	if queuedRunRefusal(storage, target.GetTmuxSession()) == "" {
		t.Error("allowed typing without a queue record")
	}
}

func TestIssue3631RunChangeAtBatch(t *testing.T) {
	for _, tc := range []struct {
		name         string
		stopAt       int
		wantDelivery string
		wantPastes   int32
	}{
		{"before paste", 1, deliveryRunEnded, 0},
		{"before enter", 2, deliveryTypedNotSubmitted, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pane := &mockSendRetryTarget{panes: []string{"────────────────\n> \n────────────────\n? for shortcuts\n"}}
			tun := testGuardTuning(sendRetryOptions{maxRetries: 1})
			tun.requireInputPrompt = true
			checks := 0
			tun.runRefusal = func() string {
				checks++
				if checks >= tc.stopAt {
					return "run ended"
				}
				return ""
			}
			res, err := executeSend(pane, "antigravity", "kickoff", false, tun)
			if err == nil || res.delivery != tc.wantDelivery || res.untyped != (tc.wantPastes == 0) || pane.sendKeysCalls != tc.wantPastes || pane.sendEnterCalls != 0 {
				t.Fatalf("checks=%d pastes=%d enter=%d delivery=%q untyped=%t err=%v", checks, pane.sendKeysCalls, pane.sendEnterCalls, res.delivery, res.untyped, err)
			}
		})
	}
}
