package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/sendqueue"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// issue3294StateUncertain is the queue state of an attempt that ended with no
// evidence of what it typed. Spelled as the public send-status value, so
// these tests also build, and fail, on code that predates the state.
const issue3294StateUncertain = "uncertain"

// deadChildPID is the pid of a process that has already exited.
func deadChildPID(t *testing.T) int {
	t.Helper()
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	return dead.Process.Pid
}

// seedInterruptedAttempt writes the record a worker leaves when it dies after
// marking the send typing and starting its child, before the child wrote a
// result.
func seedInterruptedAttempt(t *testing.T, dir, sessionID, tool, message, transcript string, sentAt time.Time) *sendqueue.Record {
	t.Helper()
	now := time.Now()
	rec := &sendqueue.Record{
		SendID: sendqueue.NewID(now), State: sendqueue.StateTyping, Verdict: "queued", SessionID: sessionID, Tool: tool,
		Message: message, Attempts: 1, ChildPID: deadChildPID(t), TranscriptPath: transcript,
		SentAt:    sentAt.UTC().Format(time.RFC3339Nano),
		CreatedAt: now.UTC().Format(time.RFC3339Nano), UpdatedAt: now.UTC().Format(time.RFC3339Nano),
		Deadline: now.Add(time.Hour).UTC().Format(time.RFC3339Nano),
	}
	if err := sendqueue.Save(dir, rec); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sendqueue.ResultPath(dir, rec.SendID)); !os.IsNotExist(err) {
		t.Fatalf("interrupted attempt must have no child result: %v", err)
	}
	return rec
}

// TestIssue3294RestartBeforeChildResultIsUncertainAndTheQueueMovesOn: a worker
// restarted after marking a send typing, before its child left a result
// (#3294). Nothing shows the text was typed, so the send is reported
// uncertain with an unknown verdict, not typed. It is never typed again, and
// the next queued send for the same target is still delivered.
func TestIssue3294RestartBeforeChildResultIsUncertainAndTheQueueMovesOn(t *testing.T) {
	t.Setenv("AGENTDECK_EVENTS_BUS", "off")
	t.Setenv("AGENTDECK_SEND_WORKER_POLL", "40ms")
	t.Setenv("AGENTDECK_SEND_LAND_WINDOW", "300ms")
	f := newRetryFixture(t, "_test_3294_uncertain_"+strconv.FormatInt(time.Now().UnixNano(), 36))

	var mu sync.Mutex
	var typed []string
	prev := sendChild
	sendChild = func(_, _, message, resultPath string) (int, func() int, error) {
		mu.Lock()
		typed = append(typed, message)
		mu.Unlock()
		_ = os.WriteFile(resultPath, []byte(`{"success":true,"submitted":true,"delivery":"submitted"}`), 0o600)
		return 4242, func() int { return 0 }, nil
	}
	t.Cleanup(func() { sendChild = prev })

	interrupted := seedInterruptedAttempt(t, f.dir, f.target.ID, "shell", "echo interrupted", "", time.Now())
	next := f.queue(t, time.Hour, "cli") // queued after the interrupted send

	// The restarted worker's loop: oldest pending record first.
	for i := 0; i < 4; i++ {
		rec := nextPending(f.dir, f.target.ID)
		if rec == nil {
			break
		}
		deliverQueuedAsync(f.profile, f.dir, rec)
	}

	got, err := sendqueue.Load(f.dir, interrupted.SendID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != issue3294StateUncertain || got.Verdict != "unknown" {
		t.Fatalf("interrupted attempt: state %q verdict %q (reason %q); want uncertain/unknown, never typed without evidence", got.State, got.Verdict, got.Reason)
	}
	if got.Attempts != 1 || got.ChildPID != 0 || got.Reason == "" {
		t.Fatalf("interrupted attempt: %+v; want one attempt, no child, a reason", got)
	}
	if res := queueAlreadySent(got); res.Outcome != "unknown" {
		t.Fatalf("queue control on the uncertain send: outcome %q, want unknown", res.Outcome)
	}

	after, err := sendqueue.Load(f.dir, next.SendID)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(typed) != 1 || typed[0] != next.Message {
		t.Fatalf("typed %q; want only the next send, the interrupted one never again", typed)
	}
	if after.State != sendqueue.StateSubmitted {
		t.Fatalf("next send: %+v; want it delivered past the uncertain one", after)
	}
	if p := nextPending(f.dir, f.target.ID); p != nil {
		t.Fatalf("still pending after the restart: %+v", p)
	}
}

// TestIssue3294UncertainSendIsReconciledFromTheTranscript: an uncertain send
// is kept for the transcript watch. landed needs its row in the transcript;
// without one it settles uncertain, and it is never typed again either way.
func TestIssue3294UncertainSendIsReconciledFromTheTranscript(t *testing.T) {
	t.Setenv("AGENTDECK_EVENTS_BUS", "off")
	t.Setenv("AGENTDECK_SEND_LAND_WINDOW", "2s")
	for _, tc := range []struct {
		name      string
		landed    bool
		wantState string
	}{
		{name: "row in the transcript", landed: true, wantState: sendqueue.StateLanded},
		{name: "no row", landed: false, wantState: issue3294StateUncertain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !tc.landed {
				t.Setenv("AGENTDECK_SEND_LAND_WINDOW", "300ms")
			}
			calls := forbidSendChild(t)
			dir := t.TempDir()
			sentAt := time.Now()
			const msg = "issue 3294 probe: reply OK"
			transcript := filepath.Join(t.TempDir(), "s.jsonl")
			body := claudeUserLine("earlier", msg, sentAt.Add(-time.Hour))
			if tc.landed {
				body += claudeUserLine("landed-3294", msg, sentAt.Add(time.Second))
			}
			if err := os.WriteFile(transcript, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			rec := seedInterruptedAttempt(t, dir, "target-3294", "claude", msg, transcript, sentAt)

			// A restarted worker reconciles it; the per-send watcher, started
			// for every pending uncertain send, then reads the transcript.
			deliverQueuedAsync("", dir, rec)
			mid, err := sendqueue.Load(dir, rec.SendID)
			if err != nil {
				t.Fatal(err)
			}
			if mid.State != issue3294StateUncertain || mid.Final() {
				t.Fatalf("after reconciliation: %+v; want uncertain and still watched", mid)
			}
			watchQueuedSend("", dir, rec.SendID)

			got, err := sendqueue.Load(dir, rec.SendID)
			if err != nil {
				t.Fatal(err)
			}
			if *calls != 0 || got.Attempts != 1 {
				t.Fatalf("retyped: %d child starts, attempts %d", *calls, got.Attempts)
			}
			if got.State != tc.wantState || !got.Final() {
				t.Fatalf("after the transcript watch: %+v; want final %s", got, tc.wantState)
			}
			if tc.landed && got.LandedRowID != "landed-3294" {
				t.Fatalf("landed on %q, want the row written after the send", got.LandedRowID)
			}
			if !tc.landed && got.Verdict != "unknown" {
				t.Fatalf("settled verdict %q, want unknown", got.Verdict)
			}
		})
	}
}

// TestIssue3294ChildThatExitsWithoutAResultIsUncertain: the child always
// prints a --json result, so one that exits, cleanly or not, without a
// readable result left no evidence of what it typed. The send is uncertain,
// not typed, and is never typed again (#3294 review).
func TestIssue3294ChildThatExitsWithoutAResultIsUncertain(t *testing.T) {
	t.Setenv("AGENTDECK_EVENTS_BUS", "off")
	for _, tc := range []struct {
		name   string
		result string // "" writes no result at all
		code   int
	}{
		{name: "exit 0, no result", code: 0},
		{name: "exit 0, partial result", result: `{"success":tr`, code: 0},
		{name: "exit 0, empty result object", result: `{}`, code: 0},
		{name: "crash, no result", code: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			now := time.Now()
			rec := &sendqueue.Record{SendID: sendqueue.NewID(now), State: sendqueue.StateQueued, SessionID: "target-3294b", Tool: "shell", Message: "echo hi",
				CreatedAt: now.UTC().Format(time.RFC3339Nano), Deadline: now.Add(time.Hour).UTC().Format(time.RFC3339Nano)}
			if err := sendqueue.Save(dir, rec); err != nil {
				t.Fatal(err)
			}
			prev := sendChild
			t.Cleanup(func() { sendChild = prev })
			starts := 0
			sendChild = func(_, _, _, resultPath string) (int, func() int, error) {
				starts++
				if tc.result != "" {
					_ = os.WriteFile(resultPath, []byte(tc.result), 0o600)
				}
				return 4242, func() int { return tc.code }, nil
			}
			set := func(fn func(*sendqueue.Record)) error {
				r, err := sendqueue.Update(dir, rec.SendID, time.Now(), fn)
				if err == nil {
					*rec = *r
				}
				return err
			}
			if !typeQueued("", dir, rec, &session.Instance{ID: rec.SessionID}, nil, "waiting", "", 0, set) {
				t.Fatal("typeQueued reported a failed write")
			}
			if rec.State != issue3294StateUncertain || rec.Verdict != "unknown" || rec.ChildPID != 0 || starts != 1 {
				t.Fatalf("after the child exited without a result: state %q verdict %q (%+v), %d starts; want uncertain/unknown", rec.State, rec.Verdict, rec, starts)
			}
			if p := nextPending(dir, rec.SessionID); p != nil {
				t.Fatalf("uncertain send still pending, would be retyped: %+v", p)
			}
		})
	}
}
