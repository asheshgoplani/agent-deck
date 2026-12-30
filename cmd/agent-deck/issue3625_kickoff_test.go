package main

import (
	"slices"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/sendqueue"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

func TestAntigravityKickoffChildGuard(t *testing.T) {
	args := childSendArgs("work", "child", "msg", childSendOptions{kickoffRun: "pane/1/2", requireInputPrompt: true})
	if !slices.Contains(args, "--queue-kickoff-run=pane/1/2") || !slices.Contains(args, "--require-input-prompt") {
		t.Error("kickoff child guard missing")
	}
}

func TestAntigravityKickoffRelease(t *testing.T) {
	rec := &sendqueue.Record{KickoffRun: "pane/1/2"}
	for _, status := range []string{"waiting", queueReleaseStatus} {
		args := childSendArgs("work", "child", "msg", kickoffChildOptions(rec, status))
		if slices.Contains(args, "--no-wait") != (status == queueReleaseStatus) || !slices.Contains(args, "--require-input-prompt") || !slices.Contains(args, "--queue-kickoff-run=pane/1/2") {
			t.Errorf("%s unexpected child arguments %v", status, args)
		}
	}
}

func TestAntigravityKickoffReleaseRefusesStale(t *testing.T) {
	for _, deadline := range []time.Duration{-time.Minute, time.Minute} {
		rec := &sendqueue.Record{State: sendqueue.StateQueued, SendID: "q", SessionID: "child", KickoffRun: "obsolete", IgnoreBudget: true, Deadline: time.Now().Add(deadline).Format(time.RFC3339Nano)}
		set := func(fn func(*sendqueue.Record)) error {
			fn(rec)
			if rec.State == sendqueue.StateTyping {
				t.Fatal("stale kickoff reached typing")
			}
			return nil
		}
		inst := &session.Instance{ID: rec.SessionID, Tool: "antigravity"}
		if !typeQueued("", t.TempDir(), rec, inst, nil, queueReleaseStatus, "", 0, set) || rec.State != sendqueue.StateFailed || rec.Attempts != 0 {
			t.Errorf("release got %+v", rec)
		}
		if deadline < 0 && rec.Reason != "Antigravity first message expired" {
			t.Errorf("expiry reason %s", rec.Reason)
		}
	}
}

func TestAntigravityKickoffWorkerRefusesStale(t *testing.T) {
	f := newRetryFixture(t, "_test_kickoff_guard")
	for _, deadline := range []time.Duration{-time.Minute, time.Minute} {
		rec := f.queue(t, deadline, "cli")
		rec.Tool, rec.KickoffRun, rec.RequireInputPrompt = "antigravity", "obsolete", true
		if err := sendqueue.Save(f.dir, rec); err != nil {
			t.Fatal(err)
		}
		deliverQueuedAsync(f.profile, f.dir, rec)
		got, err := sendqueue.Load(f.dir, rec.SendID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != sendqueue.StateFailed || got.Attempts != 0 {
			t.Errorf("worker attempted stale kickoff: %+v", got)
		}
		if deadline < 0 && got.Reason != "Antigravity first message expired" {
			t.Errorf("expired kickoff: %s", got.Reason)
		}
	}
}

func TestAntigravityKickoffGateChecksRun(t *testing.T) {
	const rule = "────────────────────\n"
	const idle = rule + "> Auto mode: edits & safe commands auto-approved (shift+tab to cycle)\n" + rule + "? for shortcuts                    auto · Gemini Neon · high\n"
	pane := &mockSendRetryTarget{statuses: []string{"waiting"}, panes: []string{idle}}
	tun := testGuardTuning(sendRetryOptions{maxRetries: 1, tool: "antigravity"})
	tun.requireInputPrompt = true
	checked := false
	tun.kickoffHold = func(string) string { checked = true; return "the launch changed" }
	_, err := executeSend(pane, "antigravity", "first message", true, tun)
	if err == nil || !checked || pane.sendKeysCalls+pane.sendEnterCalls+pane.sendChunkedCalls != 0 {
		t.Fatalf("checked=%v err=%v keys=%d enter=%d chunks=%d", checked, err, pane.sendKeysCalls, pane.sendEnterCalls, pane.sendChunkedCalls)
	}
}
