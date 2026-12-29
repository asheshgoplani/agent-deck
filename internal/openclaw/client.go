package openclaw

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

var clientLog = logging.ForComponent("openclaw")

const (
	// Default gateway URL (loopback only).
	DefaultGatewayURL = "ws://127.0.0.1:31337"

	// Timeouts.
	challengeTimeout = 5 * time.Second
	requestTimeout   = 10 * time.Second

	// Reconnection backoff.
	initialBackoff = 1 * time.Second
	maxBackoff     = 30 * time.Second
	backoffFactor  = 2

	// Client identity — must use an allowed GatewayClientId from the protocol schema.
	clientID      = "gateway-client"
	clientMode    = "backend"
	clientVersion = "1.0.0"
)

// clientConn owns a single WebSocket connection and its per-connection pending
// request map so teardown of an old connection cannot interfere with a newer one.
type clientConn struct {
	ws      *websocket.Conn
	writeMu sync.Mutex
	pendMu  sync.Mutex
	pending map[string]chan *ResponseFrame
	closed  bool
}

func newClientConn(ws *websocket.Conn) *clientConn {
	return &clientConn{
		ws:      ws,
		pending: make(map[string]chan *ResponseFrame),
	}
}

func (cc *clientConn) writeJSON(v any) error {
	cc.writeMu.Lock()
	defer cc.writeMu.Unlock()
	return cc.ws.WriteJSON(v)
}

func (cc *clientConn) registerPending(id string, ch chan *ResponseFrame) bool {
	cc.pendMu.Lock()
	defer cc.pendMu.Unlock()
	if cc.closed {
		return false
	}
	cc.pending[id] = ch
	return true
}

func (cc *clientConn) deletePending(id string) {
	cc.pendMu.Lock()
	delete(cc.pending, id)
	cc.pendMu.Unlock()
}

func (cc *clientConn) deliverResponse(resp *ResponseFrame) {
	cc.pendMu.Lock()
	ch, ok := cc.pending[resp.ID]
	if ok {
		delete(cc.pending, resp.ID)
	}
	cc.pendMu.Unlock()
	if ok {
		select {
		case ch <- resp:
		default:
		}
	}
}

func (cc *clientConn) failAllPending() {
	cc.pendMu.Lock()
	cc.closed = true
	for id, ch := range cc.pending {
		select {
		case ch <- &ResponseFrame{
			OK:    false,
			Error: &ErrorShape{Code: "DISCONNECTED", Message: "connection closed"},
		}:
		default:
		}
		delete(cc.pending, id)
	}
	cc.pendMu.Unlock()
}

// Client connects to the OpenClaw gateway via WebSocket JSON-RPC.
type Client struct {
	url           string
	password      string
	allowInsecure bool

	connMu       sync.Mutex
	active       *clientConn
	dialing      map[*websocket.Conn]struct{}
	hello        *HelloOk
	isClosed     bool
	reconnecting bool
	backoff      time.Duration

	events     chan *GatewayEvent
	closed     chan struct{}
	closeOnce  sync.Once
	lifeCtx    context.Context
	lifeCancel context.CancelFunc
	wg         sync.WaitGroup

	// Reconnection state
	autoReconnect atomic.Bool
}

// GatewayEvent wraps an event frame for consumers.
type GatewayEvent struct {
	Name    string          // Event name (e.g., "chat", "tick", "agent", "presence")
	Payload json.RawMessage // Raw payload for caller to unmarshal
	Seq     *int            // Optional sequence number
}

// NewClient creates a new OpenClaw gateway client.
func NewClient(url, password string, opts ...ClientOption) *Client {
	if url == "" {
		url = DefaultGatewayURL
	}
	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	c := &Client{
		url:        url,
		password:   password,
		dialing:    make(map[*websocket.Conn]struct{}),
		events:     make(chan *GatewayEvent, 256),
		closed:     make(chan struct{}),
		lifeCtx:    lifeCtx,
		lifeCancel: lifeCancel,
		backoff:    initialBackoff,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// Connect establishes the WebSocket connection and completes the challenge/response handshake.
func (c *Client) Connect(ctx context.Context) error {
	return c.connect(ctx, false)
}

// afterFuncJoined returns a repeatable stop function that waits for a started callback.
func afterFuncJoined(ctx context.Context, f func()) func() bool {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		f()
	})
	var once sync.Once
	var stopped bool
	return func() bool {
		once.Do(func() {
			stopped = stop()
			if !stopped {
				<-done
			}
		})
		return stopped
	}
}

func (c *Client) connect(ctx context.Context, fromReconnect bool) error {
	c.connMu.Lock()
	if c.isClosed {
		c.connMu.Unlock()
		return fmt.Errorf("client closed")
	}
	if fromReconnect && c.active != nil {
		c.reconnecting = false
		c.connMu.Unlock()
		return nil
	}
	c.wg.Add(1)
	c.connMu.Unlock()
	defer c.wg.Done()

	if err := CheckGatewayURL(c.url, c.allowInsecure); err != nil {
		return err
	}

	dialCtx, cancelDial := context.WithCancel(ctx)
	defer cancelDial()
	stopLifeCancel := afterFuncJoined(c.lifeCtx, cancelDial)
	defer stopLifeCancel()

	// gorilla/websocket's DialContext only honors ctx cancellation during TCP
	// connect and ignores ctx.Done while waiting for the HTTP Upgrade response.
	// Track dialed raw connections so canceling dialCtx (or calling Close)
	// unblocks the HTTP/TLS handshake immediately.
	var dialConnsMu sync.Mutex
	var rawConns []net.Conn
	stopRawDialCancel := afterFuncJoined(dialCtx, func() {
		dialConnsMu.Lock()
		conns := append([]net.Conn(nil), rawConns...)
		dialConnsMu.Unlock()
		for _, nc := range conns {
			_ = nc.Close()
		}
	})
	defer stopRawDialCancel()

	dialer := *websocket.DefaultDialer
	baseDial := dialer.NetDialContext
	if baseDial == nil {
		baseDial = (&net.Dialer{}).DialContext
	}
	dialer.NetDialContext = func(dctx context.Context, network, addr string) (net.Conn, error) {
		nc, err := baseDial(dctx, network, addr)
		if err != nil {
			return nil, err
		}
		dialConnsMu.Lock()
		if dialCtx.Err() != nil {
			dialConnsMu.Unlock()
			_ = nc.Close()
			return nil, dialCtx.Err()
		}
		rawConns = append(rawConns, nc)
		dialConnsMu.Unlock()
		return nc, nil
	}

	conn, _, err := dialer.DialContext(dialCtx, c.url, nil)
	if err != nil {
		if c.lifeCtx.Err() != nil {
			return fmt.Errorf("client closed")
		}
		return remoteError{fmt.Errorf("websocket dial: %w", err)}
	}
	if !stopRawDialCancel() {
		_ = conn.Close()
		if c.lifeCtx.Err() != nil {
			return fmt.Errorf("client closed")
		}
		return remoteError{fmt.Errorf("websocket dial: %w", dialCtx.Err())}
	}

	c.connMu.Lock()
	if c.isClosed {
		c.connMu.Unlock()
		_ = conn.Close()
		return fmt.Errorf("client closed")
	}
	c.dialing[conn] = struct{}{}
	c.connMu.Unlock()

	handshakeDone := false
	defer func() {
		if !handshakeDone {
			c.connMu.Lock()
			delete(c.dialing, conn)
			c.connMu.Unlock()
			_ = conn.Close()
		}
	}()

	stopHandshakeCancel := afterFuncJoined(dialCtx, func() {
		_ = conn.Close()
	})
	defer stopHandshakeCancel()

	cc := newClientConn(conn)

	// Step 1: Wait for connect.challenge event
	challenge, err := c.waitForChallenge(dialCtx, conn)
	if err != nil {
		if c.lifeCtx.Err() != nil {
			return fmt.Errorf("client closed")
		}
		return remoteError{fmt.Errorf("challenge: %w", err)}
	}

	_ = challenge // nonce received but not used in password auth

	// Step 2: Send connect request
	helloOk, err := c.sendConnect(dialCtx, cc)
	if err != nil {
		if c.lifeCtx.Err() != nil {
			return fmt.Errorf("client closed")
		}
		return remoteError{fmt.Errorf("connect: %w", err)}
	}

	if !stopHandshakeCancel() {
		if c.lifeCtx.Err() != nil {
			return fmt.Errorf("client closed")
		}
		return remoteError{fmt.Errorf("connect: %w", dialCtx.Err())}
	}

	c.connMu.Lock()
	delete(c.dialing, conn)
	if c.isClosed {
		c.connMu.Unlock()
		return fmt.Errorf("client closed")
	}
	if fromReconnect && c.active != nil {
		c.reconnecting = false
		c.connMu.Unlock()
		return nil
	}
	prev := c.active
	c.active = cc
	c.hello = helloOk
	c.backoff = initialBackoff // reset on successful connect
	if fromReconnect {
		c.reconnecting = false
	}
	handshakeDone = true
	c.wg.Add(1)
	c.connMu.Unlock()

	if prev != nil {
		_ = prev.ws.Close()
	}

	clientLog.Info("connected",
		slog.String("server_version", helloOk.Server.Version),
		slog.String("conn_id", helloOk.Server.ConnID),
		slog.Int("protocol", helloOk.Protocol),
	)

	// Start read loop
	go c.readLoop(cc)

	return nil
}

// ConnectWithReconnect connects and automatically reconnects on disconnection.
func (c *Client) ConnectWithReconnect(ctx context.Context) error {
	c.connMu.Lock()
	if c.isClosed {
		c.connMu.Unlock()
		return fmt.Errorf("client closed")
	}
	c.autoReconnect.Store(true)
	c.connMu.Unlock()
	return c.Connect(ctx)
}

// Request sends a JSON-RPC request and waits for the response.
func (c *Client) Request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.connMu.Lock()
	if c.isClosed {
		c.connMu.Unlock()
		return nil, fmt.Errorf("client closed")
	}
	cc := c.active
	c.connMu.Unlock()
	if cc == nil {
		return nil, fmt.Errorf("not connected")
	}

	id := uuid.New().String()
	frame := RequestFrame{
		Type:   FrameTypeRequest,
		ID:     id,
		Method: method,
		Params: params,
	}

	respCh := make(chan *ResponseFrame, 1)
	if !cc.registerPending(id, respCh) {
		return nil, fmt.Errorf("connection closed")
	}
	defer cc.deletePending(id)

	if err := cc.writeJSON(frame); err != nil {
		return nil, fmt.Errorf("write request: %w", err)
	}

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.closed:
		return nil, fmt.Errorf("client closed")
	case resp := <-respCh:
		if !resp.OK {
			if resp.Error != nil {
				return nil, resp.Error
			}
			return nil, fmt.Errorf("request failed: %s", method)
		}
		return resp.Payload, nil
	}
}

// Events returns a channel of gateway events for the caller to consume.
func (c *Client) Events() <-chan *GatewayEvent {
	return c.events
}

// Hello returns the hello-ok response from the gateway, available after Connect.
func (c *Client) Hello() *HelloOk {
	c.connMu.Lock()
	defer c.connMu.Unlock()
	return c.hello
}

// Close shuts down the client, cancels any in-flight connects, closes active
// connections, and waits for reader and reconnect goroutines to exit.
func (c *Client) Close() error {
	c.connMu.Lock()
	c.isClosed = true
	c.autoReconnect.Store(false)
	c.closeOnce.Do(func() {
		close(c.closed)
		c.lifeCancel()
	})
	var toClose []*websocket.Conn
	if c.active != nil {
		toClose = append(toClose, c.active.ws)
		c.active = nil
	}
	for ws := range c.dialing {
		toClose = append(toClose, ws)
	}
	clear(c.dialing)
	c.connMu.Unlock()

	var closeErr error
	for _, ws := range toClose {
		if err := ws.Close(); err != nil && !errors.Is(err, net.ErrClosed) && closeErr == nil {
			closeErr = err
		}
	}
	c.wg.Wait()
	return closeErr
}

func (c *Client) clearConn(cc *clientConn) bool {
	c.connMu.Lock()
	wasActive := c.active == cc
	if wasActive {
		c.active = nil
	}
	c.connMu.Unlock()
	return wasActive
}

// --- Convenience methods ---

// Health checks gateway health.
func (c *Client) Health(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	_, err := c.Request(ctx, "health", nil)
	return err
}

// ListAgents returns all configured agents.
func (c *Client) ListAgents(ctx context.Context) (*AgentsListResult, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	payload, err := c.Request(ctx, "agents.list", struct{}{})
	if err != nil {
		return nil, err
	}
	var result AgentsListResult
	if err := json.Unmarshal(payload, &result); err != nil {
		return nil, fmt.Errorf("unmarshal agents.list: %w", err)
	}
	return &result, nil
}

// ListSessions returns sessions for an agent.
func (c *Client) ListSessions(ctx context.Context, agentID string) ([]SessionEntry, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	params := SessionsListParams{
		AgentID:              agentID,
		IncludeDerivedTitles: true,
	}
	payload, err := c.Request(ctx, "sessions.list", params)
	if err != nil {
		return nil, err
	}
	var entries []SessionEntry
	if err := json.Unmarshal(payload, &entries); err != nil {
		return nil, fmt.Errorf("unmarshal sessions.list: %w", err)
	}
	return entries, nil
}

// ChatSend sends a message to a session.
func (c *Client) ChatSend(ctx context.Context, sessionKey, message string) error {
	params := ChatSendParams{
		SessionKey:     sessionKey,
		Message:        message,
		IdempotencyKey: uuid.New().String(),
	}
	_, err := c.Request(ctx, "chat.send", params)
	return err
}

// AgentSend sends a message to an agent via the "agent" RPC method.
// Unlike ChatSend (which uses "chat.send" for webchat-only), this routes
// through the full agent pipeline and can deliver responses to external
// channels like Discord.
func (c *Client) AgentSend(ctx context.Context, params AgentParams) error {
	if params.IdempotencyKey == "" {
		params.IdempotencyKey = uuid.New().String()
	}
	_, err := c.Request(ctx, "agent", params)
	return err
}

// ChatHistory retrieves recent messages from a session.
func (c *Client) ChatHistory(ctx context.Context, sessionKey string, limit int) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()

	params := ChatHistoryParams{
		SessionKey: sessionKey,
		Limit:      limit,
	}
	return c.Request(ctx, "chat.history", params)
}

// ChannelsStatus returns the status of communication channels.
func (c *Client) ChannelsStatus(ctx context.Context) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	return c.Request(ctx, "channels.status", struct{}{})
}

// --- Internal methods ---

func (c *Client) waitForChallenge(ctx context.Context, conn *websocket.Conn) (*ChallengePayload, error) {
	// Read a single message expecting connect.challenge
	deadline := time.Now().Add(challengeTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := conn.SetReadDeadline(deadline); err != nil {
		return nil, fmt.Errorf("set challenge read deadline: %w", err)
	}
	defer func() { _ = conn.SetReadDeadline(time.Time{}) }()

	_, msg, err := conn.ReadMessage()
	if err != nil {
		return nil, fmt.Errorf("read challenge: %w", err)
	}

	var frame rawFrame
	if err := json.Unmarshal(msg, &frame); err != nil {
		return nil, fmt.Errorf("unmarshal frame: %w", err)
	}

	if frame.Type != FrameTypeEvent || frame.Event != "connect.challenge" {
		return nil, fmt.Errorf("expected connect.challenge, got type=%s event=%s", remoteText(frame.Type), remoteText(frame.Event))
	}

	var evt EventFrame
	if err := json.Unmarshal(msg, &evt); err != nil {
		return nil, fmt.Errorf("unmarshal challenge event: %w", err)
	}

	var challenge ChallengePayload
	if err := json.Unmarshal(evt.Payload, &challenge); err != nil {
		return nil, fmt.Errorf("unmarshal challenge payload: %w", err)
	}

	return &challenge, nil
}

func (c *Client) sendConnect(ctx context.Context, cc *clientConn) (*HelloOk, error) {
	id := uuid.New().String()
	frame := RequestFrame{
		Type:   FrameTypeRequest,
		ID:     id,
		Method: "connect",
		Params: ConnectParams{
			MinProtocol: ProtocolVersion,
			MaxProtocol: ProtocolVersion,
			Client: ClientInfo{
				ID:       clientID,
				Version:  clientVersion,
				Platform: runtime.GOOS,
				Mode:     clientMode,
			},
			Role:   "operator",
			Scopes: []string{"operator.admin"},
			Auth: &ConnectAuth{
				Password: c.password,
			},
		},
	}

	if err := cc.writeJSON(frame); err != nil {
		return nil, fmt.Errorf("write connect: %w", err)
	}

	// Read hello-ok response
	deadline := time.Now().Add(challengeTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := cc.ws.SetReadDeadline(deadline); err != nil {
		return nil, fmt.Errorf("set hello read deadline: %w", err)
	}
	defer func() { _ = cc.ws.SetReadDeadline(time.Time{}) }()

	_, msg, err := cc.ws.ReadMessage()
	if err != nil {
		return nil, fmt.Errorf("read hello-ok: %w", err)
	}

	var resp ResponseFrame
	if err := json.Unmarshal(msg, &resp); err != nil {
		return nil, fmt.Errorf("unmarshal response: %w", err)
	}

	if resp.ID != id {
		return nil, fmt.Errorf("response id mismatch: got %s, want %s", remoteText(resp.ID), id)
	}
	if !resp.OK {
		if resp.Error != nil {
			return nil, fmt.Errorf("connect rejected: %s", resp.Error.Error())
		}
		return nil, fmt.Errorf("connect rejected (no error details)")
	}

	var hello HelloOk
	if err := json.Unmarshal(resp.Payload, &hello); err != nil {
		return nil, fmt.Errorf("unmarshal hello-ok: %w", err)
	}

	return &hello, nil
}

func (c *Client) readLoop(cc *clientConn) {
	defer c.wg.Done()
	defer func() {
		wasActive := c.clearConn(cc)
		_ = cc.ws.Close()
		cc.failAllPending()

		// Auto-reconnect only if this was the active connection.
		if wasActive && c.autoReconnect.Load() {
			c.startReconnect()
		}
	}()

	for {
		select {
		case <-c.closed:
			return
		default:
		}

		_, msg, err := cc.ws.ReadMessage()
		if err != nil {
			select {
			case <-c.closed:
				return
			default:
				clientLog.Warn("read_error", slog.String("error", err.Error()))
				return
			}
		}

		c.handleMessage(cc, msg)
	}
}

func (c *Client) startReconnect() {
	c.connMu.Lock()
	if c.isClosed || c.reconnecting || c.active != nil || !c.autoReconnect.Load() {
		c.connMu.Unlock()
		return
	}
	c.reconnecting = true
	c.wg.Add(1)
	c.connMu.Unlock()
	go c.reconnect()
}

func (c *Client) handleMessage(cc *clientConn, msg []byte) {
	var frame rawFrame
	if err := json.Unmarshal(msg, &frame); err != nil {
		clientLog.Warn("unmarshal_frame", slog.String("error", err.Error()))
		return
	}

	switch frame.Type {
	case FrameTypeResponse:
		var resp ResponseFrame
		if err := json.Unmarshal(msg, &resp); err != nil {
			clientLog.Warn("unmarshal_response", slog.String("error", err.Error()))
			return
		}
		cc.deliverResponse(&resp)

	case FrameTypeEvent:
		var evt EventFrame
		if err := json.Unmarshal(msg, &evt); err != nil {
			clientLog.Warn("unmarshal_event", slog.String("error", err.Error()))
			return
		}
		// Non-blocking send to events channel
		select {
		case c.events <- &GatewayEvent{
			Name:    evt.Event,
			Payload: evt.Payload,
			Seq:     evt.Seq,
		}:
		default:
			clientLog.Warn("event_channel_full", slog.String("event", evt.Event))
		}
	}
}

func (c *Client) reconnect() {
	connected := false
	defer func() {
		if !connected {
			c.connMu.Lock()
			c.reconnecting = false
			c.connMu.Unlock()
		}
		c.wg.Done()
	}()

	for {
		select {
		case <-c.closed:
			return
		default:
		}

		c.connMu.Lock()
		if c.active != nil {
			c.reconnecting = false
			connected = true
			c.connMu.Unlock()
			return
		}
		backoff := c.backoff
		c.connMu.Unlock()

		clientLog.Info("reconnecting", slog.Duration("backoff", backoff))

		// Notify consumers of reconnection attempt
		select {
		case c.events <- &GatewayEvent{Name: "_reconnecting"}:
		default:
		}

		timer := time.NewTimer(backoff)
		select {
		case <-c.closed:
			timer.Stop()
			return
		case <-timer.C:
		}

		ctx, cancel := context.WithTimeout(c.lifeCtx, 10*time.Second)
		err := c.connect(ctx, true)
		cancel()

		if err != nil {
			select {
			case <-c.closed:
				return
			default:
			}
			clientLog.Warn("reconnect_failed", slog.String("error", err.Error()))
			c.connMu.Lock()
			c.backoff = min(c.backoff*backoffFactor, maxBackoff)
			c.connMu.Unlock()
			continue
		}

		connected = true
		// Notify consumers of reconnection
		select {
		case c.events <- &GatewayEvent{Name: "_reconnected"}:
		default:
		}
		return
	}
}
