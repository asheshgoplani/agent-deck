package remotechat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mattn/go-runewidth"
)

// fakeRemote is an owner host in memory: a timeline, a follow stream fed
// by the test, and a send queue that honours idempotency keys.
type fakeRemote struct {
	mu              sync.Mutex
	timelines       []Page // answers to Timeline, in order; the last one repeats
	tlCalls         []string
	tlTails         []int
	tlErr           error
	tlTooBig        int              // tail reads above this answer an oversized error (0: off)
	resyncs         int              // the next N follows answer resync_required at once
	batchThenResync bool             // every follow delivers one batch, then resync_required
	refuse          map[string]error // key -> definitive refusal, nothing queued
	statusErr       map[string]error // send_id -> SendStatus error
	follow          chan json.RawMessage
	followErr       error
	sends           map[string]string // key -> send_id
	texts           map[string]string // send_id -> text
	sendCalls       []string          // keys, in call order
	loseReply       int               // the next N sends are queued but answer a transport error
	sendErr         error
	status          map[string]RemoteStatus
	inFlight        atomic.Int32
	statusN         atomic.Int32
	statusErrN      atomic.Int32
	followN         atomic.Int32
	afterStop       atomic.Int32
	stopped         atomic.Bool
}

func newFakeRemote() *fakeRemote {
	return &fakeRemote{
		follow: make(chan json.RawMessage, 64),
		sends:  map[string]string{}, texts: map[string]string{}, status: map[string]RemoteStatus{},
		refuse: map[string]error{}, statusErr: map[string]error{},
	}
}

func (f *fakeRemote) enter() func() {
	if f.stopped.Load() {
		f.afterStop.Add(1)
	}
	f.inFlight.Add(1)
	return func() { f.inFlight.Add(-1) }
}

func (f *fakeRemote) Timeline(ctx context.Context, session, since string, tail int) (Page, error) {
	defer f.enter()()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tlCalls = append(f.tlCalls, since)
	f.tlTails = append(f.tlTails, tail)
	if f.tlErr != nil {
		return Page{}, f.tlErr
	}
	if f.tlTooBig > 0 && since == "" && tail > f.tlTooBig {
		return Page{}, errAnswerTooLarge
	}
	if len(f.timelines) == 0 {
		return Page{Cursor: "c0"}, nil
	}
	p := f.timelines[0]
	if len(f.timelines) > 1 {
		f.timelines = f.timelines[1:]
	}
	return p, nil
}

func (f *fakeRemote) Follow(ctx context.Context, session, after string, fn func(json.RawMessage) error) error {
	defer f.enter()()
	f.followN.Add(1)
	f.mu.Lock()
	ferr := f.followErr
	resync := f.resyncs > 0
	if resync {
		f.resyncs--
	}
	f.mu.Unlock()
	if ferr != nil {
		return ferr
	}
	if resync {
		return fn(json.RawMessage(`{"frame":"resync_required","reason":"source_replaced"}`))
	}
	if f.batchThenResync {
		if err := fn(json.RawMessage(`{"frame":"row","row":{"id":"x","kind":"user"},"cursor":"cx"}`)); err != nil {
			return err
		}
		return fn(json.RawMessage(`{"frame":"resync_required","reason":"source_replaced"}`))
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case fr := <-f.follow:
			if err := fn(fr); err != nil {
				return err
			}
		}
	}
}

func (f *fakeRemote) Send(ctx context.Context, session, text, key string) (SendReply, error) {
	defer f.enter()()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sendCalls = append(f.sendCalls, key)
	if f.sendErr != nil {
		return SendReply{}, f.sendErr
	}
	if err := f.refuse[key]; err != nil {
		return SendReply{}, err
	}
	id, ok := f.sends[key]
	if !ok {
		id = fmt.Sprintf("s-%d", len(f.sends)+1)
		f.sends[key], f.texts[id] = id, text
		f.status[id] = RemoteStatus{State: "queued", Verdict: "queued"}
	}
	if f.loseReply > 0 {
		f.loseReply--
		return SendReply{}, errors.New("ssh: connection reset")
	}
	return SendReply{SendID: id, Status: f.status[id]}, nil
}

func (f *fakeRemote) SendStatus(ctx context.Context, sendID string) (RemoteStatus, error) {
	defer f.enter()()
	f.statusN.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.statusErr[sendID]; err != nil {
		f.statusErrN.Add(1)
		return RemoteStatus{}, err
	}
	st, ok := f.status[sendID]
	if !ok {
		return RemoteStatus{}, fmt.Errorf("unknown send: %w", errRemoteAnswer)
	}
	return st, nil
}

func (f *fakeRemote) land(sendID, rowID string) {
	f.mu.Lock()
	f.status[sendID] = RemoteStatus{State: "landed", Verdict: "delivered", LandedRowID: rowID}
	f.mu.Unlock()
}

func fastOpts() EngineOptions {
	return EngineOptions{
		Poll: 10 * time.Millisecond, StatusPoll: 5 * time.Millisecond, Idle: 20 * time.Millisecond,
		BackoffMin: 2 * time.Millisecond, BackoffMax: 10 * time.Millisecond,
		SendTimeout: time.Second, ReadTimeout: time.Second, Owner: "tui-test",
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func cachedIDs(s *Store) string {
	rows, _, err := s.Rows()
	if err != nil {
		return "err:" + err.Error()
	}
	var v []string
	for _, r := range rows {
		var m struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(r, &m)
		v = append(v, m.ID)
	}
	return strings.Join(v, ",")
}

func startTest(t *testing.T, f *fakeRemote) (*Store, *Engine) {
	t.Helper()
	s, _ := openTest(t)
	e := Start(s, f, fastOpts())
	t.Cleanup(e.Close)
	return s, e
}

func TestEngineReadsThenFollows(t *testing.T) {
	f := newFakeRemote()
	f.timelines = []Page{{Cursor: "c1", Turns: raws(`{"id":"u1","kind":"user","body":"hi"}`, `{"id":"t1","kind":"tool"}`, `{"id":"a1","kind":"assistant","body":"hello"}`)}}
	s, e := startTest(t, f)
	waitFor(t, "first read", func() bool { return cachedIDs(s) == "u1,a1" })
	f.follow <- json.RawMessage(`{"frame":"row","row":{"id":"u2","kind":"user","body":"more"}}`)
	f.follow <- json.RawMessage(`{"frame":"row","row":{"id":"b1","kind":"bash"},"cursor":"c2"}`)
	waitFor(t, "followed rows", func() bool { return cachedIDs(s) == "u1,a1,u2" })
	if _, c, _ := s.Rows(); c != "c2" {
		t.Fatalf("cursor = %q, want c2", c)
	}
	if st := e.Status(); st.LastSync.IsZero() || st.Offline || st.Err != "" {
		t.Fatalf("status = %+v", st)
	}
}

func TestEngineResyncRereadsFromScratch(t *testing.T) {
	f := newFakeRemote()
	f.timelines = []Page{
		{Cursor: "c1", Turns: raws(`{"id":"old","kind":"user"}`)},
		{Cursor: "c9", Turns: raws(`{"id":"new","kind":"user"}`)},
	}
	s, _ := startTest(t, f)
	waitFor(t, "first read", func() bool { return cachedIDs(s) == "old" })
	f.follow <- json.RawMessage(`{"frame":"resync_required","reason":"source_replaced"}`)
	waitFor(t, "re-read", func() bool { return cachedIDs(s) == "new" })
	if _, c, _ := s.Rows(); c != "c9" {
		t.Fatalf("cursor = %q", c)
	}
}

func TestEnginePollsWhenFollowFails(t *testing.T) {
	f := newFakeRemote()
	f.followErr = ErrUnsupported
	f.timelines = []Page{
		{Cursor: "c1", Turns: raws(`{"id":"u1","kind":"user"}`)},
		{Cursor: "c2", Turns: raws(`{"id":"a1","kind":"assistant"}`)},
	}
	s, _ := startTest(t, f)
	waitFor(t, "polled rows", func() bool { return cachedIDs(s) == "u1,a1" })
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.tlCalls) < 2 || f.tlCalls[0] != "" || f.tlCalls[1] != "c1" {
		t.Fatalf("timeline calls = %q, want a tail read then --since c1", f.tlCalls)
	}
}

func TestEngineOfflineThenBack(t *testing.T) {
	f := newFakeRemote()
	f.tlErr = errors.New("ssh: connect to host box port 22: Connection refused")
	s, e := startTest(t, f)
	waitFor(t, "offline", func() bool { return e.Status().Offline })
	if !strings.Contains(e.Status().Err, "Connection refused") {
		t.Fatalf("Err = %q", e.Status().Err)
	}
	f.mu.Lock()
	f.tlErr = nil
	f.timelines = []Page{{Cursor: "c1", Turns: raws(`{"id":"u1","kind":"user"}`)}}
	f.mu.Unlock()
	waitFor(t, "back online", func() bool { st := e.Status(); return !st.Offline && st.Err == "" && cachedIDs(s) == "u1" })
}

func TestEngineDispatchesInOrderUnderIntentKeys(t *testing.T) {
	f := newFakeRemote()
	s, e := startTest(t, f)
	a, _ := s.Add("first")
	b, _ := s.Add("second")
	e.Kick()
	waitFor(t, "both handed off", func() bool {
		x, _ := s.Get(a.ID)
		y, _ := s.Get(b.ID)
		return x.State == StateHandedOff && y.State == StateHandedOff
	})
	f.mu.Lock()
	calls := append([]string(nil), f.sendCalls...)
	f.mu.Unlock()
	if len(calls) != 2 || calls[0] != a.ID || calls[1] != b.ID {
		t.Fatalf("send keys = %v, want [%s %s]", calls, a.ID, b.ID)
	}
	x, _ := s.Get(a.ID)
	f.land(x.SendID, "row-a")
	waitFor(t, "landed mirrored", func() bool {
		x, _ := s.Get(a.ID)
		return x.Final() && x.LandedRowID == "row-a"
	})
	waitFor(t, "pending count", func() bool { return e.Status().Pending == 1 })
}

// The reply is lost after the remote queued the send: the retry uses the
// same key and the remote queues it once.
func TestEngineRetriesLostReplyUnderSameKey(t *testing.T) {
	f := newFakeRemote()
	f.loseReply = 2
	s, e := startTest(t, f)
	in, _ := s.Add("only once")
	e.Kick()
	waitFor(t, "handed off", func() bool { x, _ := s.Get(in.ID); return x.State == StateHandedOff })
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sendCalls) != 3 {
		t.Fatalf("send calls = %v, want 3 tries", f.sendCalls)
	}
	for _, k := range f.sendCalls {
		if k != in.ID {
			t.Fatalf("retry used another key: %v", f.sendCalls)
		}
	}
	if len(f.texts) != 1 {
		t.Fatalf("remote queued %d sends, want 1", len(f.texts))
	}
	x, _ := s.Get(in.ID)
	if x.Text != "only once" || x.Claims != 3 {
		t.Fatalf("intent = %+v", x)
	}
}

func TestEngineUnsupportedRemoteKeepsIntent(t *testing.T) {
	f := newFakeRemote()
	f.sendErr = ErrUnsupported
	s, e := startTest(t, f)
	in, _ := s.Add("x")
	e.Kick()
	waitFor(t, "error shown", func() bool { return strings.Contains(e.Status().Err, "too old") })
	if st := e.Status(); st.Offline {
		t.Fatalf("an old remote is not offline: %+v", st)
	}
	// Nothing reached the old remote: the message is local-unsent again,
	// so the user can still edit or cancel it.
	waitFor(t, "released unsent", func() bool {
		x, _ := s.Get(in.ID)
		return x.State == StateLocalUnsent && x.Owner == "" && x.SendID == ""
	})
}

func TestEnginePauseHoldsUnsent(t *testing.T) {
	f := newFakeRemote()
	s, _ := openTest(t)
	e := Start(s, f, fastOpts())
	defer e.Close()
	e.SetPaused(true)
	in, _ := s.Add("wait for me")
	e.Kick()
	time.Sleep(60 * time.Millisecond)
	f.mu.Lock()
	n := len(f.sendCalls)
	f.mu.Unlock()
	if n != 0 {
		t.Fatalf("sent %d while paused", n)
	}
	if !e.Status().Paused {
		t.Fatal("status not paused")
	}
	e.SetPaused(false)
	waitFor(t, "sent after resume", func() bool { x, _ := s.Get(in.ID); return x.State == StateHandedOff })
}

// Close stops both loops, a blocked follow included, and no remote call
// starts after it returns.
func TestEngineCloseJoins(t *testing.T) {
	f := newFakeRemote()
	s, e := startTest(t, f)
	waitFor(t, "following", func() bool { return f.inFlight.Load() >= 1 && cachedIDs(s) == "" })
	in, _ := s.Add("x")
	e.Kick()
	waitFor(t, "sent", func() bool { x, _ := s.Get(in.ID); return x.State == StateHandedOff })
	done := make(chan struct{})
	go func() { e.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return")
	}
	f.stopped.Store(true)
	if n := f.inFlight.Load(); n != 0 {
		t.Fatalf("%d remote calls still running after Close", n)
	}
	time.Sleep(50 * time.Millisecond)
	if n := f.afterStop.Load(); n != 0 {
		t.Fatalf("%d remote calls started after Close", n)
	}
	e.Close() // idempotent
}

func TestEngineTwoTUIsSendOnce(t *testing.T) {
	f := newFakeRemote()
	s, profileDir := openTest(t)
	s2, err := Open(profileDir, testKey)
	if err != nil {
		t.Fatal(err)
	}
	o1, o2 := fastOpts(), fastOpts()
	o1.Owner, o2.Owner = "tui-1", "tui-2"
	e1, e2 := Start(s, f, o1), Start(s2, f, o2)
	defer e1.Close()
	defer e2.Close()
	var ids []string
	for i := 0; i < 5; i++ {
		in, _ := s.Add(fmt.Sprintf("m%d", i))
		ids = append(ids, in.ID)
		e1.Kick()
		e2.Kick()
	}
	waitFor(t, "all handed off", func() bool {
		for _, id := range ids {
			if x, _ := s.Get(id); x.State != StateHandedOff {
				return false
			}
		}
		return true
	})
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.texts) != 5 || len(f.sendCalls) != 5 {
		t.Fatalf("remote queued %d (calls %d), want 5 and 5", len(f.texts), len(f.sendCalls))
	}
	for i, k := range f.sendCalls {
		if k != ids[i] {
			t.Fatalf("send order %v, want %v", f.sendCalls, ids)
		}
	}
}

// Follow frames that are not chat rows are not cached.
func TestEngineFollowKeepsChatKindsOnly(t *testing.T) {
	f := newFakeRemote()
	f.timelines = []Page{{Cursor: "c1", Turns: raws(`{"id":"u1","kind":"user"}`)}}
	s, _ := startTest(t, f)
	waitFor(t, "first read", func() bool { return cachedIDs(s) == "u1" })
	f.follow <- json.RawMessage(`{"frame":"row","row":{"id":"t1","kind":"tool","body":"ls"}}`)
	f.follow <- json.RawMessage(`{"frame":"row","row":{"id":"a1","kind":"assistant","body":"done"},"cursor":"c2"}`)
	waitFor(t, "cursor c2", func() bool { _, c, _ := s.Rows(); return c == "c2" })
	if got := cachedIDs(s); got != "u1,a1" {
		t.Fatalf("cached = %s, want u1,a1", got)
	}
}

// An owner without `recall follow` is polled every Poll, not hammered.
func TestEngineWithoutFollowPollsAtPollRate(t *testing.T) {
	f := newFakeRemote()
	f.followErr = ErrUnsupported
	s, _ := openTest(t)
	o := fastOpts()
	o.Poll = 50 * time.Millisecond
	e := Start(s, f, o)
	time.Sleep(260 * time.Millisecond)
	e.Close()
	f.mu.Lock()
	defer f.mu.Unlock()
	// One tail read, then about one --since poll per 50 ms.
	if n := len(f.tlCalls); n < 3 || n > 9 {
		t.Fatalf("%d timeline reads in 260ms with Poll=50ms", n)
	}
}

func (f *fakeRemote) statusCalls() int {
	return int(f.statusN.Load())
}

// A send the remote settled (no transcript proof) is final: no more
// status reads, and the pending count drops.
func TestEngineSettledSendStopsPolling(t *testing.T) {
	f := newFakeRemote()
	s, e := startTest(t, f)
	in, _ := s.Add("x")
	e.Kick()
	waitFor(t, "handed off", func() bool { x, _ := s.Get(in.ID); return x.State == StateHandedOff })
	x, _ := s.Get(in.ID)
	f.mu.Lock()
	f.status[x.SendID] = RemoteStatus{State: "submitted", Verdict: "unconfirmed", Settled: true}
	f.mu.Unlock()
	waitFor(t, "final", func() bool { x, _ := s.Get(in.ID); return x.Final() })
	waitFor(t, "pending 0", func() bool { return e.Status().Pending == 0 })
	n := f.statusCalls()
	time.Sleep(60 * time.Millisecond)
	if m := f.statusCalls(); m != n {
		t.Fatalf("%d status reads after the send settled", m-n)
	}
}

// A send the remote no longer keeps (NOT_FOUND) ends as expired, and does
// not stop the tracking of the others.
func TestEngineNotFoundStatusExpiresOnlyThatSend(t *testing.T) {
	f := newFakeRemote()
	c := newClock()
	s, _ := openTest(t, WithClock(c.now))
	e := Start(s, f, fastOpts())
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
	c.add(KeyWindow + time.Hour) // past the remote's retention
	f.mu.Lock()
	f.statusErr[x.SendID] = fmt.Errorf("remote: send %s: unknown send: %w", x.SendID, ErrSendGone)
	f.mu.Unlock()
	f.land(y.SendID, "row-b")
	waitFor(t, "a expired, b landed", func() bool {
		x, _ := s.Get(a.ID)
		y, _ := s.Get(b.ID)
		return x.RemoteState == StateExpired && x.Final() && y.RemoteState == "landed"
	})
}

// One send whose status read keeps failing does not stop the others.
func TestEngineMirrorContinuesPastOneError(t *testing.T) {
	f := newFakeRemote()
	s, e := startTest(t, f)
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
	// A remote answer about one send (a link failure ends the pass, see
	// TestEngineMirrorStopsOnTransport).
	f.statusErr[x.SendID] = fmt.Errorf("remote: send-status failed: %w", errRemoteAnswer)
	f.mu.Unlock()
	f.land(y.SendID, "row-b")
	waitFor(t, "b mirrored", func() bool { y, _ := s.Get(b.ID); return y.RemoteState == "landed" })
}

// A remote that keeps asking for a resync is not hammered.
func TestEngineRepeatedResyncBacksOff(t *testing.T) {
	f := newFakeRemote()
	f.resyncs = 1 << 30
	s, _ := openTest(t)
	o := fastOpts()
	o.BackoffMin, o.BackoffMax = 20*time.Millisecond, 40*time.Millisecond
	e := Start(s, f, o)
	time.Sleep(300 * time.Millisecond)
	e.Close()
	f.mu.Lock()
	defer f.mu.Unlock()
	if n := len(f.tlCalls); n > 25 {
		t.Fatalf("%d timeline reads in 300ms under repeated resync", n)
	}
}

// A refusal the remote answered before queueing anything holds that
// message (editable, retryable) and lets the next one go.
func TestEngineRefusalHoldsAndContinues(t *testing.T) {
	f := newFakeRemote()
	s, e := startTest(t, f)
	e.SetPaused(true) // nothing is sent until the refusal is set up
	a, _ := s.Add("a")
	b, _ := s.Add("b")
	f.mu.Lock()
	f.refuse[a.ID] = fmt.Errorf("remote: session not found: %w", ErrRefused)
	f.mu.Unlock()
	e.SetPaused(false)
	waitFor(t, "b handed off", func() bool { y, _ := s.Get(b.ID); return y.State == StateHandedOff })
	x, _ := s.Get(a.ID)
	if x.State != StateLocalUnsent || !strings.Contains(x.Held, "session not found") {
		t.Fatalf("refused intent = %+v", x)
	}
	if st := e.Status(); st.Held != 1 || st.Offline {
		t.Fatalf("status = %+v", st)
	}
}

// Remote error text reaches the status line bounded and without control
// characters.
func TestEngineStatusErrIsClean(t *testing.T) {
	f := newFakeRemote()
	f.tlErr = fmt.Errorf("remote: \x1b]0;owned\x07\x1b[2Jboom %s: %w", strings.Repeat("y", 5000), errRemoteAnswer)
	_, e := startTest(t, f)
	waitFor(t, "error", func() bool { return e.Status().Err != "" })
	got := e.Status().Err
	if strings.ContainsAny(got, "\x1b\x07") || runewidth.StringWidth(got) > maxStatusErr {
		t.Fatalf("status error not cleaned: %q (%d bytes)", got[:min(len(got), 80)], len(got))
	}
}

// A first read too large for one answer is retried with a smaller tail.
func TestEngineShrinksTailOnOversizedRead(t *testing.T) {
	f := newFakeRemote()
	f.tlTooBig = 40
	f.timelines = []Page{{Cursor: "c1", Turns: raws(`{"id":"u1","kind":"user"}`)}}
	s, _ := startTest(t, f)
	waitFor(t, "read", func() bool { return cachedIDs(s) == "u1" })
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tlTails[0] != 200 || f.tlTails[len(f.tlTails)-1] > 40 {
		t.Fatalf("tails = %v", f.tlTails)
	}
}

// A follow stream that never sends a cursor is cut off, not buffered.
func TestEngineFollowBatchIsBounded(t *testing.T) {
	f := newFakeRemote()
	f.timelines = []Page{{Cursor: "c1", Turns: raws(`{"id":"u1","kind":"user"}`)}}
	s, _ := startTest(t, f)
	waitFor(t, "read", func() bool { return cachedIDs(s) == "u1" })
	go func() {
		for i := 0; i < maxFollowBatch+10; i++ {
			f.follow <- json.RawMessage(fmt.Sprintf(`{"frame":"row","row":{"id":"x%d","kind":"user"}}`, i))
		}
	}()
	waitFor(t, "a poll after the cut", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, c := range f.tlCalls {
			if c == "c1" {
				return true
			}
		}
		return false
	})
}

// An owner without follow is tried again after FollowRetry.
func TestEngineRetriesFollowLater(t *testing.T) {
	f := newFakeRemote()
	f.followErr = ErrUnsupported
	s, _ := openTest(t)
	o := fastOpts()
	o.FollowRetry = 40 * time.Millisecond
	e := Start(s, f, o)
	defer e.Close()
	time.Sleep(20 * time.Millisecond)
	f.mu.Lock()
	f.followErr = nil
	f.mu.Unlock()
	waitFor(t, "following again", func() bool { return f.inFlight.Load() >= 1 && f.followN.Load() >= 2 })
}
