package session

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/sshcontrol"
	"github.com/asheshgoplani/agent-deck/internal/termtext"
)

// RemoteChannel is the local end of one persistent ssh session per remote
// running `agent-deck remote-agent` (#2174). Commands go over it as JSON
// lines and come back with their id; the remote pushes {"event":"changed"}
// whenever its state DB changes, which the TUI turns into an immediate
// refetch. When the channel is down (remote too old, ssh dropped), callers
// fall back to one ssh exec per command exactly as before.
type RemoteChannel struct {
	name string
	// identity is host, profile and binary path of the remote this channel
	// was dialled for. A config edit that re-points the name at another host
	// gets a fresh channel instead of requests to the old one.
	identity   string
	dial       func(ctx context.Context) (io.WriteCloser, io.Reader, func(), error)
	events     *remoteChangeMailbox
	mu         sync.Mutex
	stdin      io.WriteCloser
	closeFn    func()
	dialCancel context.CancelFunc
	pending    map[int64]chan remoteChannelReply
	nextID     atomic.Int64
	up         atomic.Bool
	// gen counts transports. markDown only tears down the transport it was
	// called for, so a reader or ping loop of an old transport can never
	// kill the one dialled after it.
	gen uint64
	// unsupportedUntil is set when the remote does not know remote-agent
	// (old build): no reconnect attempts until then.
	unsupportedUntil time.Time
	lastAttempt      time.Time
	backoff          time.Duration
	dialing          bool
	// closed is set by Close: no redial, no more pushes.
	closed bool
	// watching is the session whose pane the remote agent is pushing for
	// this channel ("" for none); reset when the transport drops, because
	// the agent's watch dies with it. watchUnsupported is set when the
	// agent answered a watch request with an error (a build that predates
	// pane watching): the caller then polls the preview as before.
	watching         string
	watchUnsupported bool
	// bare is set while the agent of the current transport acknowledged
	// {"feed":"bare"}: its "changed" events carry no listings, and the
	// receiver answers each with a fetch, which SyncSessions makes a delta.
	// An agent that predates the feed refuses it and keeps pushing listings.
	// Reset when the transport drops: the next agent is asked again.
	bare bool
	// timeouts counts requests in a row that got no reply before their
	// deadline; lastRead is when the agent last said anything. Together
	// they detect a half-open link (#5): writes into a dead ssh session
	// still succeed, so only silence gives it away.
	timeouts int
	lastRead time.Time
	// lastMutation is the stamp (remote state DB mtime, unix ns) the agent
	// reported with its reply to the most recent mutating verb. A pushed
	// listing stamped before it was taken before that command ran, so its
	// data is dropped and only the bare "changed" goes out (finding 10).
	// Stamps come from the remote's clock and outlive a transport, so a
	// redial keeps it.
	lastMutation int64
	// Tunables, zero for the defaults below (tests shrink them).
	pingEvery    time.Duration
	pingTimeout  time.Duration
	helloTimeout time.Duration
	maxFrame     int
}

const (
	// remoteChannelPingEvery is how often the client pings an idle channel;
	// remoteChannelPingTimeout is how long it waits for the answer before
	// declaring the link half-open.
	remoteChannelPingEvery   = 20 * time.Second
	remoteChannelPingTimeout = 20 * time.Second
	// remoteChannelHelloTimeout bounds the wait for the agent's ready line.
	remoteChannelHelloTimeout = 15 * time.Second
	// remoteChannelMaxFrame caps one line from the agent (#13). A 2000
	// session listing is about 2 MB; anything near this limit is a verb
	// gone wrong, and it costs a reconnect rather than the TUI's memory.
	remoteChannelMaxFrame = 32 << 20
	// remoteChannelTimeoutsToDrop is how many consecutive request timeouts
	// mark the transport down.
	remoteChannelTimeoutsToDrop = 2
	// remoteChannelUnsupportedFor is how long an old remote (no
	// remote-agent verb) is left alone before the channel is tried again.
	remoteChannelUnsupportedFor = 10 * time.Minute
)

type remoteChannelRequest struct {
	ID      int64    `json:"id"`
	Args    []string `json:"args,omitempty"`
	Watch   string   `json:"watch,omitempty"`
	Lines   int      `json:"lines,omitempty"`
	Unwatch bool     `json:"unwatch,omitempty"`
	// Ping asks for any reply at all. An agent that predates pings answers
	// it with a "verb not allowed" error, which proves the link just as
	// well.
	Ping bool `json:"ping,omitempty"`
	// Cancel tells the agent to kill request ID's subprocess (no reply
	// follows); sent when a request's context ends before its reply.
	Cancel bool `json:"cancel,omitempty"`
	// Feed "bare" asks the agent to send later "changed" events without
	// the listings (remoteChannelFeedBare).
	Feed string `json:"feed,omitempty"`
}

// remoteChannelFeedBare is the feed a new client asks for right after the
// agent's ready line.
const remoteChannelFeedBare = "bare"

type remoteChannelReply struct {
	ID       int64  `json:"id,omitempty"`
	Event    string `json:"event,omitempty"`
	Stdout   string `json:"stdout,omitempty"`
	Stderr   string `json:"stderr,omitempty"`
	Code     int    `json:"code"`
	Error    string `json:"error,omitempty"`
	Sessions string `json:"sessions,omitempty"`
	Groups   string `json:"groups,omitempty"`
	ProbeMS  int64  `json:"probe_ms,omitempty"`
	Session  string `json:"session,omitempty"`
	// Stamp is the remote state DB's mtime (unix ns) when the listing of a
	// "changed" event was taken, or after a command finished (0 from an
	// agent that predates stamps).
	Stamp int64 `json:"stamp,omitempty"`
}

// RemoteChange is one pushed event from a remote. For a "changed" event,
// Sessions and Groups are the remote's fresh listings when the agent sent
// them (nil when it did not, in which case the receiver fetches). For a
// "pane" event, Pane is set and the listing fields are empty.
type RemoteChange struct {
	Remote   string
	Sessions []RemoteSessionInfo
	Groups   []string
	HasData  bool
	Pane     *RemotePaneEvent
	// Stamp is the remote state DB's mtime (unix ns) the listing was taken
	// at, 0 when the agent did not say. A receiver that knows the stamp of
	// its own last mutating command can tell a stale listing by it.
	Stamp int64
}

// RemotePaneEvent is one pushed pane capture for the watched session: the
// pane text after a change, or the capture failure (Err) when the pane
// could not be read.
type RemotePaneEvent struct {
	Session string
	Content string
	Err     string
}

// errChannelDown means the transport failed before the request reached the
// agent; callers fall back to a plain ssh exec.
var errChannelDown = errors.New("remote channel down")

// errChannelInterrupted means the request was written to the agent and the
// transport failed before its reply arrived. The remote may have executed
// the command (#3), so callers must not run it again blindly: read-only
// verbs may be retried, anything else is reported so the caller refetches.
var errChannelInterrupted = errors.New("remote channel interrupted before the reply")

// errChannelFrameTooLarge is the reader's verdict on a line longer than
// maxFrame; it takes the transport down instead of the process (#13).
var errChannelFrameTooLarge = errors.New("remote channel frame too large")

// isChannelTransportErr reports whether err is one of the channel's own
// transport failures rather than a verdict from the remote command.
func isChannelTransportErr(err error) bool {
	return errors.Is(err, errChannelDown) || errors.Is(err, errChannelInterrupted)
}

// ErrRemoteInterrupted is errChannelInterrupted for callers outside the
// package (tests that stage the outcome, mainly); IsRemoteInterrupted is
// the check to use.
var ErrRemoteInterrupted = errChannelInterrupted

// IsRemoteInterrupted reports whether err (possibly wrapped) says the
// channel dropped after a command was written to the remote and before its
// reply came back. The command may or may not have run: callers treat the
// outcome as unknown and refetch rather than retry or revert.
func IsRemoteInterrupted(err error) bool {
	return errors.Is(err, errChannelInterrupted)
}

// IsRemoteTimedOut reports whether a remote action failed only because the
// local deadline expired. That is ambiguous, not a failure: Run never ends a
// mutating verb remotely at the deadline ("Only a read may be ended remotely
// at the deadline", ssh.go), so the command may have run on the host already.
// A caller that treats it as a failure reports "failed to delete" for a delete
// that is still in flight there.
func IsRemoteTimedOut(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded)
}

// remoteChangeMailbox is the fan-in for pushed events (#14). It keeps the
// newest "changed" snapshot per remote and the newest pane capture per
// watched session; a burst from one remote collapses into one delivery of
// its latest state, and one remote's burst never delays another's.
//
// Ordering guarantee: per slot (a remote's listing, or one session's pane)
// deliveries are in arrival order and never go backwards; intermediate
// snapshots may be skipped. A "changed" push for one remote is delivered
// independently of its pane pushes.
type remoteChangeMailbox struct {
	mu     sync.Mutex
	slots  map[string]RemoteChange
	queue  []string
	notify chan struct{}
	out    chan RemoteChange
	once   sync.Once
	// seq numbers every put so the pump can tell whether the slot it is
	// about to hand over was replaced or dropped while it waited.
	seq  uint64
	seqs map[string]uint64
}

func newRemoteChangeMailbox() *remoteChangeMailbox {
	return &remoteChangeMailbox{
		slots:  map[string]RemoteChange{},
		seqs:   map[string]uint64{},
		notify: make(chan struct{}, 1),
		out:    make(chan RemoteChange),
	}
}

func mailboxKey(ch RemoteChange) string {
	if ch.Pane != nil {
		return "pane\x00" + ch.Remote + "\x00" + ch.Pane.Session
	}
	return "changed\x00" + ch.Remote
}

// put stores ch as the newest state of its slot. A slot already waiting
// keeps its place in the queue and only its content is replaced.
func (m *remoteChangeMailbox) put(ch RemoteChange) {
	key := mailboxKey(ch)
	m.mu.Lock()
	if _, waiting := m.slots[key]; !waiting {
		m.queue = append(m.queue, key)
	}
	m.slots[key] = ch
	m.seq++
	m.seqs[key] = m.seq
	m.mu.Unlock()
	m.wake()
}

// wake nudges the pump without blocking: a put has new content, or a drop
// has removed what the pump may be waiting to deliver.
func (m *remoteChangeMailbox) wake() {
	select {
	case m.notify <- struct{}{}:
	default:
	}
}

// drop discards everything waiting for one remote (its channel closed).
func (m *remoteChangeMailbox) drop(remote string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	kept := m.queue[:0]
	for _, key := range m.queue {
		if m.slots[key].Remote == remote {
			delete(m.slots, key)
			delete(m.seqs, key)
			continue
		}
		kept = append(kept, key)
	}
	m.queue = kept
	m.mu.Unlock()
	// The pump may be parked offering a slot of this remote; make it look
	// again so a dropped remote's push is never delivered.
	m.wake()
	m.mu.Lock()
}

// Events returns the delivery channel, starting the pump on first use.
func (m *remoteChangeMailbox) Events() <-chan RemoteChange {
	m.once.Do(func() { go m.pump() })
	return m.out
}

// pump hands the oldest waiting slot to the receiver. Nothing is taken out
// of the mailbox until the receiver is about to get it, so a newer push
// during a slow receive is still what arrives next.
func (m *remoteChangeMailbox) pump() {
	for range m.notify {
		for {
			// Peek, do not take: the slot stays in the mailbox while the
			// receiver is busy, so a newer put replaces it in place and a
			// drop removes it, and either makes the pump look again.
			m.mu.Lock()
			if len(m.queue) == 0 {
				m.mu.Unlock()
				break
			}
			key := m.queue[0]
			ch, seq := m.slots[key], m.seqs[key]
			m.mu.Unlock()
			select {
			case m.out <- ch:
				m.mu.Lock()
				if cur, ok := m.seqs[key]; ok && cur == seq {
					delete(m.slots, key)
					delete(m.seqs, key)
					if len(m.queue) > 0 && m.queue[0] == key {
						m.queue = m.queue[1:]
					}
				}
				m.mu.Unlock()
			case <-m.notify:
				// Replaced or dropped meanwhile: look again.
			}
		}
	}
}

// remoteChangeInbox fans in pushes from every remote for the TUI.
var remoteChangeInbox = newRemoteChangeMailbox()

// RemoteChangeEvents delivers pushed changes: the latest listing per remote
// and the latest pane capture per watched session, in arrival order per
// slot (see remoteChangeMailbox for the guarantee).
func RemoteChangeEvents() <-chan RemoteChange { return remoteChangeInbox.Events() }

var (
	remoteChannelsMu sync.Mutex
	remoteChannels   = map[string]*RemoteChannel{}
)

// RemoteChannelFor returns the channel already opened for a named remote,
// or nil when none has been started yet (the first command to that remote
// starts it). It never dials.
func RemoteChannelFor(name string) *RemoteChannel {
	remoteChannelsMu.Lock()
	defer remoteChannelsMu.Unlock()
	return remoteChannels[name]
}

// remoteChannelsAllowed is set by long-lived processes (the TUI and the web
// server) through EnableRemoteChannels. A one-shot CLI command leaves it
// unset: it exits right after its request, so a channel dialled in the
// background only costs a second ssh session and a remote agent process that
// never serves anything (#2481).
var remoteChannelsAllowed atomic.Bool

// EnableRemoteChannels lets this process keep one persistent channel per
// remote. Call it once from a process that lives long enough to reuse it.
func EnableRemoteChannels() { remoteChannelsAllowed.Store(true) }

// remoteChannelsEnabled reports whether commands may use the channel.
// AGENT_DECK_REMOTE_CHANNEL=1 forces it on and any other non-empty value
// turns it off (every command then runs as its own ssh exec, the pre-#2174
// behaviour); unset, it follows EnableRemoteChannels.
func remoteChannelsEnabled() bool {
	v := strings.TrimSpace(os.Getenv("AGENT_DECK_REMOTE_CHANNEL"))
	if v == "" {
		return remoteChannelsAllowed.Load()
	}
	return v == "1" || strings.EqualFold(v, "true")
}

// remoteIdentity is the part of a remote's config a channel is bound to.
func remoteIdentity(host, profile, path string) string {
	return host + "\x00" + profile + "\x00" + path
}

// channelFor returns the shared channel for a runner's remote, starting it
// on first use. nil when channels are disabled or the runner is unnamed. A
// channel dialled for another host, profile or binary under the same name
// is closed and replaced (#8).
func channelFor(r *SSHRunner) *RemoteChannel {
	if r == nil || r.name == "" || r.runFn != nil || !remoteChannelsEnabled() {
		return nil
	}
	identity := remoteIdentity(r.Host, r.Profile, r.AgentDeckPath)
	remoteChannelsMu.Lock()
	defer remoteChannelsMu.Unlock()
	if ch, ok := remoteChannels[r.name]; ok {
		if ch.identity == identity {
			if !ch.up.Load() {
				// A dropped transport is redialled by the next request to
				// that remote (ensureConnected is a no-op while a dial is
				// running, during backoff or after Close).
				go ch.ensureConnected()
			}
			return ch
		}
		ch.Close()
		delete(remoteChannels, r.name)
	}
	rc := *r
	dial := rc.dialChannelFn
	if dial == nil {
		dial = func(ctx context.Context) (io.WriteCloser, io.Reader, func(), error) {
			return rc.dialRemoteAgent(ctx)
		}
	}
	ch := newRemoteChannel(r.name, identity, dial)
	remoteChannels[r.name] = ch
	go ch.ensureConnected()
	return ch
}

func newRemoteChannel(name, identity string, dial func(ctx context.Context) (io.WriteCloser, io.Reader, func(), error)) *RemoteChannel {
	return &RemoteChannel{
		name:     name,
		identity: identity,
		events:   remoteChangeInbox,
		pending:  map[int64]chan remoteChannelReply{},
		backoff:  2 * time.Second,
		dial:     dial,
	}
}

// ReconcileRemoteChannels closes the channels of remotes that are no longer
// configured, or whose host, profile or binary path changed, so a removed
// remote stops pushing rows into the tree and a re-pointed name redials
// (#8). Call it whenever the remote config is (re)loaded, before the fetch
// round that uses it.
func ReconcileRemoteChannels(config map[string]RemoteConfig) {
	remoteChannelsMu.Lock()
	defer remoteChannelsMu.Unlock()
	for name, ch := range remoteChannels {
		rc, ok := config[name]
		if ok && ch.identity == remoteIdentity(rc.Host, rc.GetProfile(), rc.GetAgentDeckPath()) {
			continue
		}
		ch.Close()
		delete(remoteChannels, name)
	}
}

// ownedChannelSSH includes transports still waiting for their ready frame, before
// the channel has installed its close callback. Only these client processes are
// ours; shared ControlPersist masters keep their SSH-managed idle lifetime.
var ownedChannelSSH = struct {
	sync.Mutex
	close map[*exec.Cmd]func()
}{close: make(map[*exec.Cmd]func())}

// CloseRemoteChannels closes every channel (TUI shutdown), which ends each
// remote's agent process instead of leaving it to sshd's keepalive.
func CloseRemoteChannels() {
	remoteChannelsMu.Lock()
	defer remoteChannelsMu.Unlock()
	for name, ch := range remoteChannels {
		ch.Close()
		delete(remoteChannels, name)
	}
	// Every channel context is cancelled before taking the process registry lock.
	// A dial either registered its process already, or observes cancellation
	// before starting it. Signal all registered clients before returning to Quit.
	ownedChannelSSH.Lock()
	closers := make([]func(), 0, len(ownedChannelSSH.close))
	for _, closeFn := range ownedChannelSSH.close {
		closers = append(closers, closeFn)
	}
	ownedChannelSSH.Unlock()
	for _, closeFn := range closers {
		closeFn()
	}
}

// dialRemoteAgent starts `ssh host agent-deck -p profile remote-agent` with
// pipes on both ends, over the same ControlMaster socket every other command
// uses.
func (r *SSHRunner) dialRemoteAgent(ctx context.Context) (io.WriteCloser, io.Reader, func(), error) {
	if err := ValidateSSHHost(r.Host); err != nil {
		return nil, nil, nil, err
	}
	// A stale ControlMaster socket would hang this dial forever (#1421),
	// which the hello timeout would then read as a slow remote.
	if r.cleanChannelSocketsFn != nil {
		r.cleanChannelSocketsFn()
	} else {
		_ = sshcontrol.Dir()
		CleanStaleSSHSockets()
	}
	// Same argv construction as every other ssh exec in this file (host
	// validated above, options fixed, remote command shell-quoted).
	cmd := exec.CommandContext(ctx, "ssh", r.sshChannelArgs(r.buildRemoteCommand("remote-agent"))...) //nolint:gosec // see comment above
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, nil, err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.WaitDelay = sshWaitDelay
	ownedChannelSSH.Lock()
	defer ownedChannelSSH.Unlock()
	if err := ctx.Err(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, nil, err
	}
	logger := sessionLog
	var closeOnce sync.Once
	closeFn := func() {
		closeOnce.Do(func() {
			ownedChannelSSH.Lock()
			_ = stdin.Close()
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			delete(ownedChannelSSH.close, cmd)
			ownedChannelSSH.Unlock()
			// Kill only this owned SSH client. Shared ControlPersist masters are
			// owned by SSH and expire by their configured idle timeout.
			go func() {
				_ = cmd.Wait()
				if detail := strings.TrimSpace(stderr.String()); detail != "" {
					logger.Warn("remote_channel_stderr", slog.String("remote", r.name), slog.String("stderr", detail))
				}
			}()
		})
	}
	ownedChannelSSH.close[cmd] = closeFn
	return stdin, stdout, closeFn, nil
}

// Connected reports whether requests can go over the channel right now.
func (c *RemoteChannel) Connected() bool { return c.up.Load() }

// Close takes the channel down for good: the transport is torn down, requests
// in flight fail, nothing waiting in the mailbox for this remote is
// delivered, and there is no redial.
func (c *RemoteChannel) Close() {
	c.mu.Lock()
	c.closed = true
	if c.dialCancel != nil {
		c.dialCancel()
	}
	gen := c.gen
	c.mu.Unlock()
	c.markDownGen(gen)
	c.events.drop(c.name)
}

func (c *RemoteChannel) tunables() (pingEvery, pingTimeout, helloTimeout time.Duration, maxFrame int) {
	pingEvery, pingTimeout, helloTimeout, maxFrame = c.pingEvery, c.pingTimeout, c.helloTimeout, c.maxFrame
	if pingEvery <= 0 {
		pingEvery = remoteChannelPingEvery
	}
	if pingTimeout <= 0 {
		pingTimeout = remoteChannelPingTimeout
	}
	if helloTimeout <= 0 {
		helloTimeout = remoteChannelHelloTimeout
	}
	if maxFrame <= 0 {
		maxFrame = remoteChannelMaxFrame
	}
	return pingEvery, pingTimeout, helloTimeout, maxFrame
}

// ensureConnected dials if the channel is down and a retry is due. It never
// blocks a caller: connecting happens on its own goroutine and requests made
// meanwhile fall back to ssh exec.
func (c *RemoteChannel) ensureConnected() {
	c.mu.Lock()
	if c.closed || c.up.Load() || c.dialing || time.Now().Before(c.unsupportedUntil) || time.Since(c.lastAttempt) < c.backoff {
		c.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.dialCancel = cancel
	c.dialing = true
	c.lastAttempt = time.Now()
	c.mu.Unlock()

	retryLater := func() {
		c.mu.Lock()
		c.dialing = false
		c.backoff = minDuration(c.backoff*2, 30*time.Second)
		c.mu.Unlock()
	}
	stdin, stdout, closeFn, err := c.dial(ctx)
	if err != nil {
		cancel()
		retryLater()
		return
	}
	// The agent announces itself. Only readable text that is not JSON (an
	// old build's usage or unknown-command output) means the remote has no
	// remote-agent and is left alone for a while (#7); EOF, a timeout or a
	// stale socket are link trouble and get the short backoff.
	_, _, helloTimeout, maxFrame := c.tunables()
	reader := bufio.NewReader(stdout)
	firstLine, rerr := readLineWithin(reader, helloTimeout, maxFrame)
	var hello remoteChannelReply
	switch {
	case rerr != nil:
		closeFn()
		cancel()
		retryLater()
		return
	case json.Unmarshal([]byte(firstLine), &hello) != nil || hello.Event != "ready":
		closeFn()
		cancel()
		c.mu.Lock()
		c.dialing = false
		c.unsupportedUntil = time.Now().Add(remoteChannelUnsupportedFor)
		c.mu.Unlock()
		return
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		closeFn()
		cancel()
		return
	}
	c.gen++
	gen := c.gen
	c.stdin = stdin
	c.closeFn = func() { cancel(); closeFn() }
	c.dialing = false
	c.backoff = 2 * time.Second
	c.timeouts = 0
	c.lastRead = time.Now()
	c.up.Store(true)
	c.mu.Unlock()
	go c.readLoop(reader, gen, maxFrame)
	go c.pingLoop(ctx, gen)
	c.requestBareFeed(ctx, gen, helloTimeout)
}

// requestBareFeed asks the agent of transport gen for the bare feed and
// records whether it agreed. Any failure (an old agent's refusal, a timeout,
// a dropped link) leaves the feed as it was: listings keep coming with each
// "changed" event and are applied as before.
func (c *RemoteChannel) requestBareFeed(ctx context.Context, gen uint64, timeout time.Duration) {
	fctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_, err := c.roundTrip(fctx, remoteChannelRequest{Feed: remoteChannelFeedBare})
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		sessionLog.Debug("remote_channel_feed_bare_refused", slog.String("remote", c.name), slog.String("error", err.Error()))
		return
	}
	if c.gen == gen && c.up.Load() {
		c.bare = true
	}
}

// Bare reports whether the agent sends this channel's "changed" events
// without listings (it acknowledged {"feed":"bare"}). A receiver then has
// RemoteChange.HasData false for every change and fetches.
func (c *RemoteChannel) Bare() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.bare
}

// readFrame reads one newline-terminated line, refusing to buffer more than
// max bytes of it.
func readFrame(r *bufio.Reader, max int) ([]byte, error) {
	var line []byte
	for {
		chunk, err := r.ReadSlice('\n')
		if len(line)+len(chunk) > max {
			return nil, errChannelFrameTooLarge
		}
		line = append(line, chunk...)
		if err == nil {
			return line, nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}

func readLineWithin(r *bufio.Reader, d time.Duration, maxFrame int) (string, error) {
	type res struct {
		s   string
		err error
	}
	ch := make(chan res, 1)
	go func() {
		s, err := readFrame(r, maxFrame)
		ch <- res{string(s), err}
	}()
	select {
	case v := <-ch:
		return strings.TrimSpace(v.s), v.err
	case <-time.After(d):
		return "", errors.New("timeout waiting for remote-agent")
	}
}

// pingLoop keeps a quiet channel honest (#5): after pingEvery of silence it
// sends a ping and takes the transport down when no reply comes within
// pingTimeout. Any traffic from the agent, including its own ping events,
// counts as life and postpones the next ping.
func (c *RemoteChannel) pingLoop(ctx context.Context, gen uint64) {
	pingEvery, pingTimeout, _, _ := c.tunables()
	t := time.NewTicker(pingEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		c.mu.Lock()
		quiet := time.Since(c.lastRead) >= pingEvery
		live := c.gen == gen && !c.closed
		c.mu.Unlock()
		if !live {
			return
		}
		if !quiet {
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, pingTimeout)
		_, err := c.roundTrip(pctx, remoteChannelRequest{Ping: true})
		cancel()
		if errors.Is(err, context.DeadlineExceeded) {
			sessionLog.Debug("remote_channel_ping_lost", slog.String("remote", c.name))
			c.markDownGen(gen)
			return
		}
	}
}

func (c *RemoteChannel) readLoop(r *bufio.Reader, gen uint64, maxFrame int) {
	for {
		line, err := readFrame(r, maxFrame)
		if err != nil {
			if errors.Is(err, errChannelFrameTooLarge) {
				sessionLog.Warn("remote_channel_frame_too_large", slog.String("remote", c.name), slog.Int("limit", maxFrame))
			}
			c.markDownGen(gen)
			return
		}
		c.mu.Lock()
		c.lastRead = time.Now()
		c.timeouts = 0
		c.mu.Unlock()
		var reply remoteChannelReply
		if json.Unmarshal([]byte(strings.TrimSpace(string(line))), &reply) != nil {
			continue
		}
		if reply.Event == "changed" {
			change := c.changeFromReply(reply)
			stale := c.staleListing(change)
			if stale {
				// The listing predates the last mutating command's
				// completion: drop its data so the receiver fetches (the
				// bare event still says something changed).
				change = RemoteChange{Remote: c.name, Stamp: change.Stamp}
			}
			sessionLog.Debug("remote_channel_changed",
				slog.String("remote", c.name),
				slog.Bool("pushed_data", change.HasData),
				slog.Bool("stale_dropped", stale),
				slog.Int64("stamp", reply.Stamp),
				slog.Int64("probe_ms", reply.ProbeMS))
			c.publish(change)
			continue
		}
		if reply.Event == "pane" {
			// The pane is drawn in the TUI preview: colours stay, every
			// other sequence goes whole. A malformed session ID is refused.
			if !ValidRemoteSessionID(reply.Session) {
				sessionLog.Warn("remote_channel_pane_refused", slog.String("remote", c.name), slog.String("reason", "malformed session id"))
				continue
			}
			c.publish(RemoteChange{Remote: c.name, Pane: &RemotePaneEvent{Session: reply.Session, Content: termtext.CleanKeepSGR(reply.Stdout), Err: termtext.CleanLines(reply.Error)}})
			continue
		}
		if reply.ID == 0 {
			// Other events (an agent's own ping) only count as life.
			continue
		}
		c.mu.Lock()
		ch, ok := c.pending[reply.ID]
		delete(c.pending, reply.ID)
		c.mu.Unlock()
		if ok {
			ch <- reply
		}
	}
}

// publish hands an event to the mailbox without ever blocking the reader.
// A closed channel publishes nothing: its remote is gone from the config.
func (c *RemoteChannel) publish(ch RemoteChange) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.events.put(ch)
}

// staleListing reports whether a pushed listing carries a stamp older than
// the reply to this channel's last mutating command, i.e. it was taken
// before that command ran. A listing without a stamp, or without data, is
// never stale here.
func (c *RemoteChannel) staleListing(ch RemoteChange) bool {
	if !ch.HasData || ch.Stamp == 0 {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastMutation > 0 && ch.Stamp < c.lastMutation
}

// LastMutationStamp is the stamp the agent reported with its reply to the
// most recent mutating command over this channel (0 when none, or when the
// agent predates stamps). A pushed listing stamped before it is stale.
func (c *RemoteChannel) LastMutationStamp() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastMutation
}

// noteReplyStamp records the stamp of a reply to a mutating verb. Any reply
// counts, a refused command included: the stamp only says "listings taken
// before this are older than the command", which is true either way.
func (c *RemoteChannel) noteReplyStamp(args []string, stamp int64) {
	if stamp == 0 || len(args) == 0 || remoteVerbReadOnly(args) {
		return
	}
	c.mu.Lock()
	if stamp > c.lastMutation {
		c.lastMutation = stamp
	}
	c.mu.Unlock()
}

// changeFromReply parses the listings a "changed" event carries; a payload
// that does not parse is dropped so the receiver fetches instead. HasData
// is set only when the sessions payload parsed to a listing.
func (c *RemoteChannel) changeFromReply(r remoteChannelReply) RemoteChange {
	ch := RemoteChange{Remote: c.name, Stamp: r.Stamp}
	if strings.TrimSpace(r.Sessions) == "" {
		return ch
	}
	sessions, err := parseRemoteSessions([]byte(r.Sessions))
	if err != nil || sessions == nil {
		return ch
	}
	for i := range sessions {
		sessions[i].RemoteName = c.name
	}
	ch.Sessions = sessions
	ch.HasData = true
	trimmed := strings.TrimSpace(r.Groups)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		var parsed groupListJSON
		if json.Unmarshal([]byte(trimmed), &parsed) == nil {
			ch.Groups = parseGroupListPaths(parsed)
		}
	}
	return ch
}

// markDown closes the current transport and fails every request in flight
// (never written: errChannelDown, the caller execs; written: the caller
// gets errChannelInterrupted); the next ensureConnected redials.
func (c *RemoteChannel) markDown() {
	c.mu.Lock()
	gen := c.gen
	c.mu.Unlock()
	c.markDownGen(gen)
}

// markDownGen is markDown for one specific transport: a no-op when a newer
// one has been dialled since.
func (c *RemoteChannel) markDownGen(gen uint64) {
	c.mu.Lock()
	if c.gen != gen {
		c.mu.Unlock()
		return
	}
	c.up.Store(false)
	closeFn := c.closeFn
	c.closeFn = nil
	c.stdin = nil
	c.watching = ""
	c.bare = false
	c.timeouts = 0
	pending := c.pending
	c.pending = map[int64]chan remoteChannelReply{}
	c.mu.Unlock()
	for _, ch := range pending {
		ch <- remoteChannelReply{Code: -1, Error: errChannelInterrupted.Error()}
	}
	// Terminate the owned process before returning to shutdown. The transport
	// close callback must reap asynchronously so cancellation stays prompt.
	if closeFn != nil {
		closeFn()
	}
}

// Request runs args on the remote over the channel. It returns the command's
// stdout, or an error that names the exit status and stderr (the same shape
// SSHRunner.run produces), errChannelDown when the transport failed before
// the request went out, or errChannelInterrupted when it failed afterwards.
//
// On a non-zero exit the command's stdout is returned with the error: a
// --json verb that refuses (switch-preview) or fails (switch) answers there.
func (c *RemoteChannel) Request(ctx context.Context, args []string) ([]byte, error) {
	stdout, _, err := c.RequestWithStderr(ctx, args)
	return stdout, err
}

// RequestWithStderr is Request plus the agent's stderr for the call, for
// callers that need out-of-band data the agent appends there (#2331: the
// list-stats line a `list --json --stats` request answers with).
func (c *RemoteChannel) RequestWithStderr(ctx context.Context, args []string) ([]byte, []byte, error) {
	r, err := c.roundTrip(ctx, remoteChannelRequest{Args: args})
	if err != nil {
		if r.Stdout == "" {
			return nil, nil, err
		}
		return []byte(r.Stdout), []byte(r.Stderr), err
	}
	return []byte(r.Stdout), []byte(r.Stderr), nil
}

// Watching returns the session whose pane the remote is pushing over this
// channel, or "" when none is (also after a reconnect: the agent's watch
// did not survive, so the caller asks again).
func (c *RemoteChannel) Watching() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.watching
}

// PaneWatchSupported is false once the remote agent refused a watch request
// (older build); callers then keep polling the preview.
func (c *RemoteChannel) PaneWatchSupported() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.watchUnsupported
}

// Watch asks the remote agent to push pane events for sessionID (replacing
// any previous watch on this channel; the agent follows one pane at a
// time), trimmed to the last lines lines (0 for the whole capture). A watch
// already in place for the same session is a no-op. The session is recorded
// as watched before the request goes out so concurrent callers do not send
// it twice; a refusal by the agent clears it and marks pane watching
// unsupported on this channel.
func (c *RemoteChannel) Watch(ctx context.Context, sessionID string, lines int) error {
	if sessionID == "" {
		return c.Unwatch(ctx)
	}
	c.mu.Lock()
	if c.watchUnsupported {
		c.mu.Unlock()
		return errors.New("pane watch not supported by this remote")
	}
	if c.watching == sessionID {
		c.mu.Unlock()
		return nil
	}
	c.watching = sessionID
	c.mu.Unlock()
	_, err := c.roundTrip(ctx, remoteChannelRequest{Watch: sessionID, Lines: lines})
	if err != nil {
		c.mu.Lock()
		if c.watching == sessionID {
			c.watching = ""
		}
		if !isChannelTransportErr(err) && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			c.watchUnsupported = true
		}
		c.mu.Unlock()
	}
	return err
}

// Unwatch stops the pane watch on this channel, if any.
func (c *RemoteChannel) Unwatch(ctx context.Context) error {
	c.mu.Lock()
	if c.watching == "" {
		c.mu.Unlock()
		return nil
	}
	c.watching = ""
	c.mu.Unlock()
	_, err := c.roundTrip(ctx, remoteChannelRequest{Unwatch: true})
	return err
}

// roundTrip sends one request and waits for its reply, mapping a failed
// command to the same error shape SSHRunner.run produces, a transport that
// failed before the write to errChannelDown and one that failed after it to
// errChannelInterrupted. Consecutive deadline misses take the transport
// down (#5): a half-open ssh link accepts writes forever and answers none.
func (c *RemoteChannel) roundTrip(ctx context.Context, req remoteChannelRequest) (remoteChannelReply, error) {
	if !c.up.Load() {
		// The channel outlives this request, so its dial is not bound to
		// the request's context.
		go c.ensureConnected() //nolint:gosec // see comment above
		return remoteChannelReply{}, errChannelDown
	}
	id := c.nextID.Add(1)
	reply := make(chan remoteChannelReply, 1)
	c.mu.Lock()
	stdin, gen := c.stdin, c.gen
	if stdin == nil {
		c.mu.Unlock()
		return remoteChannelReply{}, errChannelDown
	}
	c.pending[id] = reply
	c.mu.Unlock()

	req.ID = id
	line, _ := json.Marshal(req)
	n, err := writeChannelWithin(ctx, stdin, append(line, '\n'))
	if err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		c.markDownGen(gen)
		if ctx.Err() != nil {
			return remoteChannelReply{}, ctx.Err()
		}
		if n > 0 {
			// Part of the line may have reached the agent; it cannot have
			// been executed without the newline, but be conservative.
			return remoteChannelReply{}, errChannelInterrupted
		}
		return remoteChannelReply{}, errChannelDown
	}
	select {
	case r := <-reply:
		if r.Code == -1 && r.Error == errChannelInterrupted.Error() {
			// markDownGen's verdict for a request that was on the wire.
			return r, errChannelInterrupted
		}
		c.noteReplyStamp(req.Args, r.Stamp)
		if r.Error != "" {
			return r, fmt.Errorf("ssh command failed: %s", termtext.CleanLines(r.Error))
		}
		if r.Code != 0 {
			detail := r.Stderr
			if strings.TrimSpace(detail) == "" {
				detail = strings.TrimSpace(r.Stdout)
			}
			return r, fmt.Errorf("ssh command failed: exit status %d: %s", r.Code, termtext.CleanLines(detail))
		}
		return r, nil
	case <-ctx.Done():
		// Tell the agent to kill the request's subprocess before forgetting
		// it, so a slow verb does not keep running (and keep holding a
		// request slot) on the remote after its caller gave up. Best
		// effort: a failed write means the transport is going anyway.
		cancelLine, _ := json.Marshal(remoteChannelRequest{ID: id, Cancel: true})
		go func() {
			// The request is already canceled; give its cancel frame a bounded budget.
			cancelCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sshWaitDelay)
			defer cancel()
			if _, err := writeChannelWithin(cancelCtx, stdin, append(cancelLine, '\n')); err != nil {
				c.markDownGen(gen)
			}
		}()
		c.mu.Lock()
		delete(c.pending, id)
		drop := false
		if errors.Is(ctx.Err(), context.DeadlineExceeded) && c.gen == gen {
			c.timeouts++
			drop = c.timeouts >= remoteChannelTimeoutsToDrop
		}
		c.mu.Unlock()
		if drop {
			sessionLog.Debug("remote_channel_timeouts", slog.String("remote", c.name))
			c.markDownGen(gen)
		}
		return remoteChannelReply{}, ctx.Err()
	}
}

func minDuration(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

// Writes can block on a full SSH pipe just as reads can. The caller tears
// down the transport on timeout, releasing the writer goroutine.
func writeChannelWithin(ctx context.Context, w io.Writer, p []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	go func() { n, err := w.Write(p); done <- result{n, err} }()
	select {
	case r := <-done:
		return r.n, r.err
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}
