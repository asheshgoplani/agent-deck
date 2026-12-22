package session

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/comms"
)

func TestIssue3569CodexReplyWakesClaudeSender(t *testing.T) {
	f := newPR5Fixture(t)
	f.child.Tool = "codex"
	f.child.CodexSessionID = "thread-3569"
	sib := pr5Sibling(f.child.ProjectPath)
	f.saveRegistry(t, sib)
	write := func(turn, sender, text string) {
		t.Helper()
		gen := f.child.CodexSessionID + ":" + turn
		data, err := json.Marshal(map[string]any{
			"status": "waiting", "event": "agent-turn-complete", "ts": time.Now().Unix(),
			"session_id": f.child.CodexSessionID, "codex_started_generation": gen, "codex_completed_generation": gen,
			"codex_reply_from": sender, "codex_reply_text": text,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(GetHooksDir(), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(hookStatusFilePath(f.child.ID), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	emit := func() {
		t.Helper()
		f.d.emitTurn("default", f.child, f.byID, "running", "waiting", time.Now(), true)
	}
	// Even a signal-less boot inside the legacy dedup window must not
	// suppress a verified answer.
	f.d.notifier.markNotified(TransitionNotificationEvent{ChildSessionID: f.child.ID,
		FromStatus: "running", ToStatus: "waiting", Timestamp: time.Now()})
	run := func() {
		for _, status := range []string{"running", "waiting"} {
			f.d.observeCodexRuns("default", f.byID, map[string]string{f.child.ID: status}, time.Now())
		}
	}
	run()
	write("t1", sib.ID, "OK")
	emit()
	emit()
	replies, err := ReadInboxEvents(sib.ID)
	if err != nil || len(replies) != 1 || replies[0].TargetKind != InboxTargetKindReply ||
		replies[0].Text != "OK" || replies[0].FromID != sib.ID || replies[0].Trigger != TurnTriggerSend ||
		f.woken[sib.ID] != 1 || f.kinds[sib.ID] != InboxTargetKindReply {
		t.Fatalf("want one reply and wake, got %+v, %v, wakes=%v", replies, err, f.woken)
	}
	if got := inboxTurnKey(replies[0]); got != comms.Key(comms.KindTurn, f.child.ID, "codex", f.child.CodexSessionID+":t1") {
		t.Fatalf("reply did not match its ledger turn: %q", got)
	}
	if got := f.inboxRecords(t); len(got) != 1 || got[0].Tier != TurnTierInfo || f.woken[f.parent.ID] != 0 {
		t.Fatalf("parent should keep one info copy, got %+v, wakes=%v", got, f.woken)
	}
	run()
	emit() // no fresh notify. The previous sender must not receive this turn.
	if got, err := ReadInboxEvents(sib.ID); err != nil || len(got) != 1 {
		t.Fatalf("stale notify routed another answer: %+v, %v", got, err)
	}
	before := f.woken[f.parent.ID]
	run()
	write("t2", f.parent.ID, "Which port should I use?")
	emit()
	if f.woken[f.parent.ID] != before+1 || f.kinds[f.parent.ID] != InboxTargetKindReply || f.woken[sib.ID] != 1 {
		t.Fatalf("question should wake only the asking parent: %v, kinds=%v", f.woken, f.kinds)
	}
}

// The Codex writer bounds a snapshot carrying a verified reply to the
// daemon's read. A snapshot of exactly that size, with the largest done
// summary that fits beside the reply, is read whole and delivers the reply.
func TestIssue3569CodexMaxSizeReplySnapshotDelivers(t *testing.T) {
	f := newPR5Fixture(t)
	f.child.Tool = "codex"
	f.child.CodexSessionID = "thread-3569-size"
	sib := pr5Sibling(f.child.ProjectPath)
	f.saveRegistry(t, sib)
	for _, status := range []string{"running", "waiting"} {
		f.d.observeCodexRuns("default", f.byID, map[string]string{f.child.ID: status}, time.Now())
	}
	gen := f.child.CodexSessionID + ":t1"
	snapshot := map[string]any{
		"status": "waiting", "event": "agent-turn-complete", "ts": time.Now().Unix(),
		"session_id": f.child.CodexSessionID, "codex_started_generation": gen, "codex_completed_generation": gen,
		"codex_reply_from": sib.ID, "codex_reply_text": "Reply kept whole.",
		"done_status": "ok", "done_summary": "",
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	snapshot["done_summary"] = strings.Repeat("s", maxHookStatusFileSize-len(data)-len("…")) + "…"
	if data, err = json.Marshal(snapshot); err != nil || len(data) != maxHookStatusFileSize {
		t.Fatalf("fixture is %d bytes, want %d: %v", len(data), maxHookStatusFileSize, err)
	}
	if err := os.MkdirAll(GetHooksDir(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hookStatusFilePath(f.child.ID), data, 0600); err != nil {
		t.Fatal(err)
	}
	f.d.emitTurn("default", f.child, f.byID, "running", "waiting", time.Now(), true)
	replies, err := ReadInboxEvents(sib.ID)
	if err != nil || len(replies) != 1 || replies[0].Text != "Reply kept whole." || f.woken[sib.ID] != 1 {
		t.Fatalf("max-size snapshot did not deliver its reply: %+v, %v, wakes=%v", replies, err, f.woken)
	}
}
