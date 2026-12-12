package remotechat

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/termtext"
	"github.com/mattn/go-runewidth"
)

// ChatKinds are the row kinds a chat shows and caches.
var ChatKinds = []string{"user", "assistant"}

// Remote is what the sync engine needs from the owner host. SSHRemote is
// the real one; tests use a fake.
type Remote interface {
	// Timeline reads the session's chat rows: after cursor since, or the
	// last tail rows when since is "". ErrResync means the cursor no longer
	// applies and the cache must be read again from scratch.
	Timeline(ctx context.Context, session, since string, tail int) (Page, error)
	// Follow streams `recall follow` frames from cursor after to fn until
	// ctx ends, the stream fails, or fn returns an error (returned as is).
	Follow(ctx context.Context, session, after string, fn func(frame json.RawMessage) error) error
	// Send queues text for session under the idempotency key. A reply with
	// a SendID means the remote holds the send, even when err is set (a
	// replay of a send that failed or was cancelled).
	Send(ctx context.Context, session, text, key string) (SendReply, error)
	// SendStatus is the remote's `session send-status` for sendID.
	SendStatus(ctx context.Context, sendID string) (RemoteStatus, error)
}

// SendReply is the part of the remote's `session send --queue --json`
// answer the engine uses.
type SendReply struct {
	SendID string
	Status RemoteStatus
}

// Errors a Remote returns.
var (
	// ErrResync: the cursor is no longer valid (the transcript was
	// rewritten, moved or replaced); read the timeline again.
	ErrResync = errors.New("remotechat: the remote asks for a full resync")
	// ErrUnsupported: the remote's agent-deck lacks a command or flag the
	// engine needs. Nothing was sent.
	ErrUnsupported = errors.New("remotechat: the remote's agent-deck is too old for Chat mode")
	// ErrSendGone: send-status answered NOT_FOUND; the remote no longer
	// keeps the send (past its 7-day retention).
	ErrSendGone = errors.New("remotechat: the remote no longer keeps this send")
	// ErrRefused: the remote refused a send with an error and no send_id,
	// so nothing was queued under its key (the session is gone, an option
	// was refused).
	ErrRefused = errors.New("remotechat: the remote refused the send")
	// ErrKeyConflict: the remote already holds a send with other text,
	// target or options under this key (an earlier upload that was cut,
	// or a key reused by mistake). This text is never sent under it.
	ErrKeyConflict = errors.New("remotechat: the remote holds a different send under this key")
	// ErrNoSendID: the remote reported success without a send_id (a
	// muted send); a retry would get the same answer.
	ErrNoSendID = errors.New("remotechat: the remote accepted the send without a send_id")
	// errAnswerTooLarge: an answer or frame was over its cap. The remote
	// answered; the link is fine.
	errAnswerTooLarge = fmt.Errorf("remotechat: the remote answer is too large: %w", errRemoteAnswer)
)

const (
	// maxStatusErr bounds the status line's error text.
	maxStatusErr = 300
	// maxFollowBatch bounds the frames held while waiting for a cursor.
	maxFollowBatch = 4096
	// minTail is the smallest first read the engine shrinks to.
	minTail = 10
)

// Status is what the chat's status line shows.
type Status struct {
	// Pending counts intents not final yet (unsent, claimed, or handed off
	// and not landed, failed or cancelled).
	Pending int
	// Uncertain counts intents whose delivery cannot be known.
	Uncertain int
	// LastSync is when a remote read last succeeded.
	LastSync time.Time
	// Offline is set while the last remote call failed on the transport.
	Offline bool
	// Paused is set while dispatch of unsent messages is held (SetPaused).
	Paused bool
	// Held counts messages the remote refused; they wait for Edit or Retry.
	Held int
	// Following is set while a follow stream is open.
	Following bool
	// Err is the last error worth showing, "" when the last calls worked.
	Err string
	// Unsupported is set while the last remote call of either loop failed
	// with ErrUnsupported: the remote's agent-deck is too old for Chat mode,
	// so the view explains that and offers Terminal instead.
	Unsupported bool
}

// EngineOptions tune an Engine; zero values take the defaults.
type EngineOptions struct {
	// Tail is how many rows a first read fetches (default 200).
	Tail int
	// Lease is how long a dispatcher holds a claim (default 2 minutes). It
	// must exceed SendTimeout so a live dispatcher never loses its claim.
	Lease time.Duration
	// SendTimeout bounds one remote send (default 60 seconds).
	SendTimeout time.Duration
	// ReadTimeout bounds one timeline read or status read (default 60 s).
	ReadTimeout time.Duration
	// Poll is how often rows are re-read when the remote gives no cursor to
	// follow from (default 5 s).
	Poll time.Duration
	// StatusPoll is how often handed-off sends are re-read (default 2 s).
	StatusPoll time.Duration
	// Idle is the outbox loop's wake-up without a Kick (default 30 s).
	Idle time.Duration
	// BackoffMin and BackoffMax bound the wait after a failed remote call
	// (default 1 s and 1 minute, doubling).
	BackoffMin, BackoffMax time.Duration
	// Retain is how long final intents stay in the outbox (default 7 days,
	// the remote's send-status retention). Pruned when the engine starts.
	Retain time.Duration
	// FollowRetry is how long an owner without `recall follow` is only
	// polled before follow is tried again (default 5 minutes).
	FollowRetry time.Duration
	// Owner names this dispatcher in claims (default tui-<pid>-<random>).
	Owner string
}

func (o *EngineOptions) defaults() {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	if o.Tail <= 0 {
		o.Tail = 200
	}
	def(&o.SendTimeout, 60*time.Second)
	def(&o.ReadTimeout, 60*time.Second)
	def(&o.Lease, 2*time.Minute)
	if o.SendTimeout >= MaxLease {
		o.SendTimeout = MaxLease / 2
	}
	if o.Lease <= o.SendTimeout || o.Lease > MaxLease {
		o.Lease = min(o.SendTimeout+30*time.Second, MaxLease)
	}
	def(&o.Poll, 5*time.Second)
	def(&o.StatusPoll, 2*time.Second)
	def(&o.Idle, 30*time.Second)
	def(&o.Retain, 7*24*time.Hour)
	def(&o.FollowRetry, 5*time.Minute)
	def(&o.BackoffMin, time.Second)
	def(&o.BackoffMax, time.Minute)
	if o.Owner == "" {
		var b [4]byte
		_, _ = rand.Read(b[:])
		o.Owner = fmt.Sprintf("tui-%d-%s", os.Getpid(), hex.EncodeToString(b[:]))
	}
}

// Engine keeps one chat in sync while it runs: it reads the remote's rows
// into the store (follow when it can, timeline polls with backoff when it
// cannot) and dispatches the outbox in order under each intent's key. It
// makes remote calls only between Start and Close; Close stops and joins
// every goroutine it started.
type Engine struct {
	store   *Store
	remote  Remote
	opts    EngineOptions
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	kick    chan struct{}
	changed chan struct{}

	tail     int                  // the first read's --tail; rowsLoop only
	notFound map[string]time.Time // intent id -> first NOT_FOUND; outboxLoop only
	applied  int                  // follow batches applied; rowsLoop only

	mu        sync.Mutex
	status    Status
	paused    bool
	rowsErr   string
	sendErr   string
	rowsDown  bool
	sendDown  bool
	rowsOld   bool // the rows loop's last error was ErrUnsupported
	sendOld   bool // the outbox loop's last error was ErrUnsupported
	closeOnce sync.Once
}

// Start runs an engine for store against remote. Call Close to stop it.
func Start(store *Store, remote Remote, opts EngineOptions) *Engine {
	opts.defaults()
	ctx, cancel := context.WithCancel(context.Background())
	e := &Engine{
		store: store, remote: remote, opts: opts, cancel: cancel, tail: opts.Tail, notFound: map[string]time.Time{},
		kick: make(chan struct{}, 1), changed: make(chan struct{}, 1),
	}
	e.refreshCounts()
	e.wg.Add(2)
	go func() { defer e.wg.Done(); e.rowsLoop(ctx) }()
	go func() { defer e.wg.Done(); e.outboxLoop(ctx) }()
	return e
}

// Close stops the engine and waits for its goroutines. A send in flight is
// cancelled; its claim expires and the next dispatcher retries it under
// the same key. Safe to call more than once.
func (e *Engine) Close() {
	e.closeOnce.Do(func() {
		e.cancel()
		e.wg.Wait()
	})
}

// Kick wakes the outbox loop now (a message was added).
func (e *Engine) Kick() {
	select {
	case e.kick <- struct{}{}:
	default:
	}
}

// Changed is signalled (coalesced) whenever the status, the rows or the
// outbox changed, so a view can redraw.
func (e *Engine) Changed() <-chan struct{} { return e.changed }

// SetPaused holds (true) or resumes (false) the dispatch of unsent
// messages. Sends already handed off keep being tracked.
func (e *Engine) SetPaused(p bool) {
	e.mu.Lock()
	e.paused = p
	e.status.Paused = p
	e.mu.Unlock()
	e.notify()
	if !p {
		e.Kick()
	}
}

// Status returns the current status line.
func (e *Engine) Status() Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.status
}

func (e *Engine) notify() {
	select {
	case e.changed <- struct{}{}:
	default:
	}
}

func (e *Engine) isPaused() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.paused
}

// report records the outcome of a remote call for one loop. transport says
// the error was the link, not the remote's answer.
func (e *Engine) report(rows bool, err error, transport bool) {
	e.mu.Lock()
	msg := ""
	if err != nil {
		// Remote text: no terminal controls, bounded, before it can reach
		// a status line.
		msg = termtext.CleanField(err.Error())
		// Zero-width runes have no display width: bound the runes first.
		if r := []rune(msg); len(r) > 2*maxStatusErr {
			msg = string(r[:2*maxStatusErr])
		}
		msg = runewidth.Truncate(msg, maxStatusErr, "…")
	}
	old := errors.Is(err, ErrUnsupported)
	if old {
		msg = "" // told by Status.Unsupported, not as an error line
	}
	if rows {
		e.rowsErr, e.rowsDown, e.rowsOld = msg, err != nil && transport, old
		if err == nil {
			e.status.LastSync = e.store.now()
		}
	} else {
		e.sendErr, e.sendDown, e.sendOld = msg, err != nil && transport, old
	}
	e.status.Offline = e.rowsDown || e.sendDown
	e.status.Unsupported = e.rowsOld || e.sendOld
	switch {
	case e.rowsErr != "" && e.sendErr != "" && e.rowsErr != e.sendErr:
		e.status.Err = runewidth.Truncate(e.rowsErr+"; "+e.sendErr, maxStatusErr, "…")
	case e.rowsErr != "":
		e.status.Err = e.rowsErr
	default:
		e.status.Err = e.sendErr
	}
	e.mu.Unlock()
	e.notify()
}

func (e *Engine) refreshCounts() {
	list, err := e.store.List()
	if err != nil {
		return
	}
	pending, uncertain, held := 0, 0, 0
	for i := range list {
		switch {
		case list[i].State == StateUncertain:
			uncertain++
		case list[i].Held != "":
			held++
		case !list[i].Final():
			pending++
		}
	}
	e.mu.Lock()
	e.status.Pending, e.status.Uncertain, e.status.Held = pending, uncertain, held
	e.mu.Unlock()
	e.notify()
}

// sleep waits d or until ctx ends (false) or, when kick is not nil, a kick
// arrives.
func sleep(ctx context.Context, d time.Duration, kick <-chan struct{}) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
	case <-kick:
	}
	return true
}

func (e *Engine) backoff(prev time.Duration) time.Duration {
	if prev <= 0 {
		return e.opts.BackoffMin
	}
	if prev*2 > e.opts.BackoffMax {
		return e.opts.BackoffMax
	}
	return prev * 2
}

// isTransport reports an error that says nothing about the remote's
// answer: the link failed or the call timed out.
func isTransport(err error) bool {
	return err != nil && !errors.Is(err, ErrResync) && !errors.Is(err, ErrUnsupported) && !errors.Is(err, errRemoteAnswer) &&
		!errors.Is(err, ErrRefused) && !errors.Is(err, ErrSendGone) && !errors.Is(err, ErrKeyConflict) && !errors.Is(err, ErrNoSendID)
}

// errRemoteAnswer wraps an error the remote itself answered.
var errRemoteAnswer = errors.New("remote answered")

// rowsLoop keeps the row cache current: a first timeline read, then a
// follow stream from the cursor; when the stream fails, one timeline poll
// and a backoff wait before the next follow.
func (e *Engine) rowsLoop(ctx context.Context) {
	var wait time.Duration
	// followStall spaces follow attempts while the stream fails without
	// delivering (the poll keeps its own pace meanwhile); it resets once a
	// stream delivers. resyncStall spaces resyncs that come close together
	// (within twice BackoffMax), whatever the stream delivered between them.
	var followStall, resyncStall time.Duration
	var noFollowUntil, followAt, lastResyncAt time.Time
	for ctx.Err() == nil {
		_, cursor, err := e.store.Rows()
		if err != nil {
			e.report(true, err, false)
			if !sleep(ctx, e.opts.BackoffMax, nil) {
				return
			}
			continue
		}
		if cursor == "" {
			err = e.read(ctx, "", true)
			if errors.Is(err, errShrunk) {
				continue // the smaller tail, at once
			}
			if err == nil {
				// A remote answering without a cursor (rows from its index)
				// cannot be followed: read again after Poll.
				if _, c, _ := e.store.Rows(); c == "" && !sleep(ctx, e.opts.Poll, nil) {
					return
				}
			}
		} else {
			err = ErrUnsupported
			following := time.Now().After(noFollowUntil) && time.Now().After(followAt)
			if following {
				applied := e.applied
				err = e.follow(ctx, cursor)
				if e.applied != applied {
					// The stream delivered: it is healthy again.
					followStall = 0
				}
			}
			if ctx.Err() != nil {
				return
			}
			if errors.Is(err, errCacheGone) {
				continue // cleared under the stream: read from scratch
			}
			if following && errors.Is(err, ErrUnsupported) {
				// An owner without `recall follow` (or a probe that failed)
				// is polled for FollowRetry, then follow is tried again.
				noFollowUntil = time.Now().Add(e.opts.FollowRetry)
			}
			if err != nil && !errors.Is(err, ErrResync) {
				// The stream failed, there is none, or it is not due yet:
				// poll once so the cache still moves, then wait Poll. A
				// stream that failed without delivering is tried again only
				// after followStall. A failed poll backs off below.
				streamErr := err
				err = e.read(ctx, cursor, false)
				if err == nil {
					wait = 0
					if following && !errors.Is(streamErr, ErrUnsupported) {
						followStall = e.backoff(followStall)
						followAt = time.Now().Add(followStall)
						e.report(true, streamErr, false)
					}
					if !sleep(ctx, e.opts.Poll, nil) {
						return
					}
					continue
				}
			}
		}
		if errors.Is(err, ErrResync) {
			if cerr := e.store.ClearCache(); cerr != nil {
				err = cerr
			} else {
				now := time.Now()
				near := !lastResyncAt.IsZero() && now.Sub(lastResyncAt) <= 2*e.opts.BackoffMax
				lastResyncAt = now
				if !near {
					// A rare resync: read again at once.
					resyncStall, wait = 0, 0
					continue
				}
				// Resyncs close together: the remote keeps asking. Read
				// again after a wait that grows.
				resyncStall = e.backoff(resyncStall)
				e.report(true, fmt.Errorf("remotechat: the remote keeps asking for a resync: %w", errRemoteAnswer), false)
				if !sleep(ctx, resyncStall, nil) {
					return
				}
				continue
			}
		}
		if ctx.Err() != nil {
			return
		}
		if err == nil || errors.Is(err, errCacheGone) {
			wait = 0
			continue
		}
		e.report(true, err, isTransport(err))
		wait = e.backoff(wait)
		if !sleep(ctx, wait, nil) {
			return
		}
	}
}

// read applies one timeline read: the last Tail rows (reset) when since
// is "", else what changed after since.
func (e *Engine) read(ctx context.Context, since string, reset bool) error {
	rctx, cancel := context.WithTimeout(ctx, e.opts.ReadTimeout)
	defer cancel()
	p, err := e.remote.Timeline(rctx, e.store.Key().Session, since, e.tail)
	if errors.Is(err, errAnswerTooLarge) {
		if since != "" {
			// Too much changed since the cursor: start again from a tail.
			return fmt.Errorf("%w: the change since the cursor is too large", ErrResync)
		}
		if e.tail > minTail {
			e.tail = max(e.tail/2, minTail)
			return errShrunk
		}
	}
	if err != nil {
		return err
	}
	p.Reset, p.After = reset, since
	p = keepChatKinds(p)
	if err := e.store.Apply(p); err != nil {
		return err
	}
	e.report(true, nil, false)
	return nil
}

// follow streams frames from cursor into the store, one Apply per batch
// that ends at a cursor (each cursor is a clean resume point). It returns
// when the stream ends; nil only if ctx ended.
func (e *Engine) follow(ctx context.Context, cursor string) error {
	var batch []json.RawMessage
	batchBytes := 0
	e.setFollowing(true)
	defer e.setFollowing(false)
	// A quiet stream applies nothing, so a cache cleared under it (by
	// `remote clear-chat-cache` in another process) would stay empty: check
	// for the cache file every Poll and end the stream once it is gone.
	// The watcher is joined before follow returns.
	fctx, stop := context.WithCancel(ctx)
	var gone atomic.Bool
	var watch sync.WaitGroup
	watch.Add(1)
	go func() {
		defer watch.Done()
		t := time.NewTicker(e.opts.Poll)
		defer t.Stop()
		for {
			select {
			case <-fctx.Done():
				return
			case <-t.C:
				if !e.store.hasCache() {
					gone.Store(true)
					stop()
					return
				}
			}
		}
	}()
	defer watch.Wait()
	defer stop()
	ctx = fctx
	err := e.remote.Follow(ctx, e.store.Key().Session, cursor, func(frame json.RawMessage) error {
		batch = append(batch, frame)
		batchBytes += len(frame)
		if len(batch) > maxFollowBatch || batchBytes > maxAnswerBytes {
			// Frames without a cursor cannot be applied safely; a stream
			// that keeps sending them is cut, and the poll takes over.
			return fmt.Errorf("remotechat: the follow stream sent no cursor for %d frames: %w", len(batch), errRemoteAnswer)
		}
		var f struct {
			Frame  string `json:"frame"`
			Cursor string `json:"cursor"`
		}
		if json.Unmarshal(frame, &f) != nil {
			return fmt.Errorf("remotechat: parse a follow frame: %w", errRemoteAnswer)
		}
		if f.Frame == "resync_required" {
			return ErrResync
		}
		if f.Cursor == "" {
			return nil
		}
		p, resync, err := FramesPage(batch)
		batch, batchBytes = batch[:0], 0
		if err != nil {
			return err
		}
		if resync {
			return ErrResync
		}
		p.After = cursor
		if err := e.store.Apply(keepChatKinds(p)); err != nil {
			return err
		}
		cursor = p.Cursor
		e.applied++
		e.report(true, nil, false)
		return nil
	})
	if gone.Load() {
		return errCacheGone
	}
	if ctx.Err() != nil {
		return nil
	}
	if err == nil {
		err = fmt.Errorf("remotechat: the follow stream ended")
	}
	return err
}

// keepChatKinds drops new rows whose kind is not a chat kind. Updates and
// removals pass: the store ignores those for rows it does not hold.
func keepChatKinds(p Page) Page {
	kept := p.Turns[:0:0]
	for _, raw := range p.Turns {
		if chatKind(raw) {
			kept = append(kept, raw)
		}
	}
	p.Turns = kept
	ops := p.Ops[:0:0]
	for _, op := range p.Ops {
		if op.Frame != "row" || chatKind(op.Row) {
			ops = append(ops, op)
		}
	}
	p.Ops = ops
	return p
}

func chatKind(raw json.RawMessage) bool {
	var r struct {
		Kind string `json:"kind"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return false
	}
	for _, k := range ChatKinds {
		if r.Kind == k {
			return true
		}
	}
	return false
}

// outboxLoop dispatches unsent intents in order and mirrors the remote
// state of handed-off ones until they are final.
func (e *Engine) outboxLoop(ctx context.Context) {
	var wait time.Duration
	if _, err := e.store.Prune(e.opts.Retain); err != nil {
		e.report(false, err, false)
	}
	for ctx.Err() == nil {
		failed := false
		if !e.isPaused() {
			sent, err := e.dispatchOne(ctx)
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				failed = true
				e.report(false, err, isTransport(err))
			} else if sent {
				wait = 0
				e.refreshCounts()
				continue // the next intent, at once
			}
		}
		tracking, err := e.mirror(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			failed = true
			e.report(false, err, isTransport(err))
		} else if !failed {
			e.report(false, nil, false)
		}
		e.refreshCounts()
		d := e.opts.Idle
		switch {
		case failed:
			wait = e.backoff(wait)
			d = wait
		case tracking:
			wait = 0
			d = e.opts.StatusPoll
		default:
			wait = 0
		}
		// A Kick (a new message) wakes the loop even during a backoff: it
		// comes from the user, never from a loop.
		if !sleep(ctx, d, e.kick) {
			return
		}
	}
}

// dispatchOne claims the next intent and sends it under its key. sent is
// true when an intent was handed off.
func (e *Engine) dispatchOne(ctx context.Context) (sent bool, err error) {
	in, err := e.store.ClaimNext(e.opts.Owner, e.opts.Lease)
	if err != nil || in == nil {
		return false, err
	}
	sctx, cancel := context.WithTimeout(ctx, e.opts.SendTimeout)
	reply, serr := e.remote.Send(sctx, e.store.Key().Session, in.Text, in.ID)
	cancel()
	if reply.SendID == "" && errors.Is(serr, ErrKeyConflict) {
		// Something else is queued under this key: never send this text
		// under it; whether it reached the agent cannot be known.
		if _, err := e.store.MarkUncertain(in.ID, e.opts.Owner, "the remote holds a different send under this key (an earlier upload may have been cut)"); err != nil && !errors.Is(err, ErrNotClaimable) {
			return false, err
		}
		e.notify()
		return true, nil
	}
	if reply.SendID == "" && (errors.Is(serr, ErrRefused) || errors.Is(serr, ErrNoSendID)) {
		// Refused before anything was queued, or accepted without a
		// send_id: a retry gets the same answer. Hold this message for the
		// user and go on with the next one.
		if _, err := e.store.Hold(in.ID, e.opts.Owner, cutText(termtext.CleanField(serr.Error()), maxRemoteText)); err != nil && !errors.Is(err, ErrNotClaimable) {
			return false, err
		}
		e.notify()
		return true, nil
	}
	if reply.SendID == "" {
		if serr == nil {
			serr = fmt.Errorf("remotechat: the remote answered no send_id: %w", errRemoteAnswer)
		}
		// Not handed off: give the claim back so the next pass, here or in
		// another TUI, retries under the same key. Only an old remote is
		// known to have received nothing (the help probe refused before
		// any send); anything else may have reached it.
		maybeSent := !errors.Is(serr, ErrUnsupported)
		if _, rerr := e.store.Release(in.ID, e.opts.Owner, maybeSent); rerr != nil && !errors.Is(rerr, ErrNotClaimable) {
			return false, rerr
		}
		return false, serr
	}
	if _, err := e.store.HandOff(in.ID, reply.SendID); err != nil {
		return false, err
	}
	if reply.Status.State != "" {
		if _, err := e.store.Mirror(in.ID, reply.Status); err != nil {
			return false, err
		}
	}
	e.notify()
	return true, nil
}

// mirror reads send-status for every handed-off intent that is not final.
// tracking reports that some are still open.
func (e *Engine) mirror(ctx context.Context) (tracking bool, err error) {
	list, err := e.store.List()
	if err != nil {
		return false, err
	}
	for i := range list {
		in := &list[i]
		if in.State != StateHandedOff || in.Final() {
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, e.opts.ReadTimeout)
		st, serr := e.remote.SendStatus(rctx, in.SendID)
		cancel()
		if ctx.Err() != nil {
			return true, nil
		}
		if errors.Is(serr, ErrSendGone) {
			// Past the remote's retention, or answered NOT_FOUND for
			// notFoundGrace: nothing more will be known. Before that it may
			// be the remote's read trouble: keep tracking it without
			// holding up the others.
			now := e.store.now()
			first, seen := e.notFound[in.ID]
			if !seen {
				first = now
				e.notFound[in.ID] = now
			}
			if !pastRetention(in, now) && now.Sub(first) <= notFoundGrace {
				tracking = true
				continue
			}
			delete(e.notFound, in.ID)
			st, serr = RemoteStatus{State: StateExpired, Reason: "the remote no longer keeps this send"}, nil
		} else if serr == nil {
			delete(e.notFound, in.ID)
		}
		if serr != nil {
			tracking = true
			if err == nil {
				err = serr
			}
			if isTransport(serr) {
				// The link is down: the other reads would fail the same
				// way. The backoff runs before the next pass.
				return tracking, err
			}
			// A remote answer for one send must not stop the others.
			continue
		}
		got, merr := e.store.Mirror(in.ID, st)
		if merr != nil {
			tracking = true
			if err == nil {
				err = merr
			}
			continue
		}
		if !got.Final() {
			tracking = true
		}
		if got.RemoteState != in.RemoteState {
			e.notify()
		}
	}
	return tracking, err
}

// notFoundGrace is how long a young send may answer NOT_FOUND before it
// counts as expired.
const notFoundGrace = 10 * time.Minute

// pastRetention reports a send older than the remote keeps its records.
func pastRetention(in *Intent, now time.Time) bool {
	t := parseStamp(in.FirstClaimAt)
	if t.IsZero() {
		t = parseStamp(in.CreatedAt)
	}
	return !t.IsZero() && now.Sub(t) > KeyWindow
}

// errShrunk tells rowsLoop to read again at once with the smaller tail.
var errShrunk = errors.New("remotechat: retry with a smaller tail")

func (e *Engine) setFollowing(on bool) {
	e.mu.Lock()
	e.status.Following = on
	e.mu.Unlock()
	e.notify()
}
