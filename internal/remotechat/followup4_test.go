package remotechat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"testing"
	"testing/synctest"
	"time"
)

// Stage 3 follow-ups from its round-3 sealed reviews (#3404), fixed on the
// stage 4 branch.

// A stream that delivers one batch and then asks for a resync, every time,
// must not loop without a wait.
func TestEngineResyncAfterOneBatchWaits(t *testing.T) {
	f := newFakeRemote()
	f.batchThenResync = true
	s, _ := openTest(t)
	o := fastOpts()
	o.BackoffMin, o.BackoffMax = 10*time.Millisecond, time.Second
	e := Start(s, f, o)
	time.Sleep(500 * time.Millisecond)
	e.Close()
	f.mu.Lock()
	defer f.mu.Unlock()
	if n := len(f.tlCalls); n > 20 {
		t.Fatalf("%d timeline reads in 500ms with a stream that resyncs after each batch", n)
	}
}

// While follow keeps failing, the poll keeps its own pace; only follow
// attempts slow down.
func TestEngineFailingFollowKeepsPolling(t *testing.T) {
	f := newFakeRemote()
	f.followErr = fmt.Errorf("remote command exited 1: %w", errRemoteAnswer)
	s, _ := openTest(t)
	o := fastOpts()
	o.Poll, o.BackoffMin, o.BackoffMax = 10*time.Millisecond, 10*time.Millisecond, time.Second
	// A busy scheduler or a slow cache write can consume a wall-clock
	// budget. Advance only while the engine is blocked, and close halfway
	// between ticks so the last poll cannot race cancellation.
	synctest.Test(t, func(t *testing.T) {
		e := Start(s, f, o)
		time.Sleep(49*o.Poll + o.Poll/2)
		e.Close()
	})
	f.mu.Lock()
	polls := 0
	for _, since := range f.tlCalls {
		if since != "" {
			polls++
		}
	}
	f.mu.Unlock()
	if follows := f.followN.Load(); follows < 2 || follows > 15 || polls != 50 {
		t.Fatalf("%d follows and %d polls in 495ms: want 2 to 15 follow attempts and 50 polls including the immediate poll", follows, polls)
	}
}

// BUDGET_EXCEEDED is final (and proves nothing was queued under the key).
func TestSSHBudgetExceededIsRefused(t *testing.T) {
	r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
		if args[len(args)-1] == "--help" {
			return "", keyHelp, nil
		}
		return `{"success":false,"error":"send budget exceeded","code":"BUDGET_EXCEEDED"}`, "", exitCode(t, 1)
	}}
	if _, err := (&SSHRemote{Runner: r}).Send(context.Background(), "abc", "x", r3Key); !errors.Is(err, ErrRefused) {
		t.Fatalf("budget refusal = %v, want ErrRefused", err)
	}
}

// Exit 0 with output that does not parse is not a muted send: the remote
// may have queued it, so it is retried under the same key.
func TestSSHUnparseableSuccessIsRetried(t *testing.T) {
	r := &fakeRunner{answer: func(args []string, _ string, _ io.Writer) (string, string, error) {
		if args[len(args)-1] == "--help" {
			return "", keyHelp, nil
		}
		return "warning: something\n{\"send_id\":\"s-1\"", "", nil
	}}
	_, err := (&SSHRemote{Runner: r}).Send(context.Background(), "abc", "x", r3Key)
	if errors.Is(err, ErrNoSendID) || !errors.Is(err, errRemoteAnswer) {
		t.Fatalf("unparseable success = %v, want a retryable remote answer", err)
	}
}

// A landed message whose row is not cached sits at its time among the
// rows, not after all of them.
func TestMergePlacesLandedCommandByTime(t *testing.T) {
	c := newClock() // 12:00
	s, _ := openTest(t, WithClock(c.now))
	in, _ := s.Add("/compact")
	_, _ = s.ClaimNext("o", time.Minute)
	_, _ = s.HandOff(in.ID, "s-1")
	_, _ = s.Mirror(in.ID, RemoteStatus{State: "landed", LandedRowID: "cmd-row"})
	intents, _ := s.List()
	rows := raws(`{"id":"u0","kind":"user","ts":"2026-12-09T11:00:00Z"}`, `{"id":"a1","kind":"assistant","ts":"2026-12-09T12:30:00Z"}`)
	msgs := Merge(rows, intents, c.now().Add(5*time.Minute))
	var order []string
	for _, m := range msgs {
		if m.Intent != nil && m.Row == nil {
			order = append(order, "intent")
			continue
		}
		var r struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(m.Row, &r)
		order = append(order, r.ID)
	}
	if fmt.Sprint(order) != "[u0 intent a1]" {
		t.Fatalf("order = %v, want [u0 intent a1]", order)
	}
}

// A young send answered NOT_FOUND does not hold up the others, and one
// that keeps answering NOT_FOUND for 10 minutes ends as expired.
func TestEngineYoungNotFoundDoesNotStallOthers(t *testing.T) {
	f := newFakeRemote()
	c := newClock()
	s, _ := openTest(t, WithClock(c.now))
	o := fastOpts()
	o.BackoffMin, o.BackoffMax = time.Hour, time.Hour
	e := Start(s, f, o)
	t.Cleanup(e.Close)
	a, _ := s.Add("a")
	b, _ := s.Add("b")
	e.Kick()
	waitFor(t, "both handed off", func() bool {
		x, _ := s.Get(a.ID)
		y, _ := s.Get(b.ID)
		return x.State == StateHandedOff && y.State == StateHandedOff
	})
	x, _ := s.Get(a.ID)
	y, _ := s.Get(b.ID)
	f.mu.Lock()
	f.statusErr[x.SendID] = fmt.Errorf("remote: send %s: unknown send: %w", x.SendID, ErrSendGone)
	f.mu.Unlock()
	time.Sleep(30 * time.Millisecond)
	f.land(y.SendID, "row-b")
	waitFor(t, "b landed despite a's NOT_FOUND", func() bool { y, _ := s.Get(b.ID); return y.RemoteState == "landed" })
	c.add(11 * time.Minute)
	waitFor(t, "a expired after 10 minutes of NOT_FOUND", func() bool { x, _ := s.Get(a.ID); return x.RemoteState == StateExpired })
}
