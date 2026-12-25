package openclaw

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
}

// mockGateway runs a mock WebSocket server that replays the challenge/response sequence.
func mockGateway(t *testing.T, password string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Logf("upgrade error: %v", err)
			return
		}
		defer conn.Close()

		// Step 1: Send connect.challenge
		challenge := EventFrame{
			Type:  FrameTypeEvent,
			Event: "connect.challenge",
			Payload: mustMarshal(ChallengePayload{
				Nonce: "test-nonce-12345",
			}),
		}
		if err := conn.WriteJSON(challenge); err != nil {
			return
		}

		// Step 2: Read connect request
		_, msg, err := conn.ReadMessage()
		if err != nil {
			return
		}

		var req RequestFrame
		if err := json.Unmarshal(msg, &req); err != nil {
			return
		}

		if req.Method != "connect" {
			resp := ResponseFrame{
				Type: FrameTypeResponse,
				ID:   req.ID,
				OK:   false,
				Error: &ErrorShape{
					Code:    "INVALID_REQUEST",
					Message: "expected connect method",
				},
			}
			if err := conn.WriteJSON(resp); err != nil {
				return
			}
			return
		}

		// Check password
		var params ConnectParams
		paramsJSON, err := json.Marshal(req.Params)
		if err != nil {
			return
		}
		if err := json.Unmarshal(paramsJSON, &params); err != nil {
			return
		}

		if params.Auth == nil || params.Auth.Password != password {
			resp := ResponseFrame{
				Type: FrameTypeResponse,
				ID:   req.ID,
				OK:   false,
				Error: &ErrorShape{
					Code:    "NOT_LINKED",
					Message: "invalid password",
				},
			}
			if err := conn.WriteJSON(resp); err != nil {
				return
			}
			return
		}

		// Step 3: Send hello-ok response
		helloOk := HelloOk{
			Type:     "hello-ok",
			Protocol: ProtocolVersion,
			Server: ServerInfo{
				Version: "2026.3.1",
				ConnID:  "test-conn-001",
			},
			Features: Features{
				Methods: []string{"health", "agents.list", "sessions.list", "chat.send"},
				Events:  []string{"tick", "chat", "agent", "presence", "shutdown"},
			},
			Snapshot: Snapshot{
				UptimeMs: 86400000,
				SessionDefaults: &SessionDefaults{
					DefaultAgentID: "main",
					MainKey:        "main",
					MainSessionKey: "main:default",
					Scope:          "per-sender",
				},
			},
			Policy: HelloPolicy{
				MaxPayload:       25 * 1024 * 1024,
				MaxBufferedBytes: 50 * 1024 * 1024,
				TickIntervalMs:   30000,
			},
		}

		resp := ResponseFrame{
			Type:    FrameTypeResponse,
			ID:      req.ID,
			OK:      true,
			Payload: mustMarshal(helloOk),
		}
		if err := conn.WriteJSON(resp); err != nil {
			return
		}

		// Step 4: Handle subsequent requests
		for {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}

			var frame RequestFrame
			if err := json.Unmarshal(msg, &frame); err != nil {
				continue
			}

			switch frame.Method {
			case "health":
				if err := conn.WriteJSON(ResponseFrame{
					Type:    FrameTypeResponse,
					ID:      frame.ID,
					OK:      true,
					Payload: mustMarshal(map[string]string{"status": "ok"}),
				}); err != nil {
					return
				}

			case "agents.list":
				result := AgentsListResult{
					DefaultID: "main",
					MainKey:   "main",
					Scope:     "per-sender",
					Agents: []AgentSummary{
						{
							ID:   "main",
							Name: "Main Agent",
							Identity: &AgentIdentity{
								Name:  "Claude",
								Emoji: "🤖",
							},
						},
						{
							ID:   "gemini",
							Name: "Gemini Agent",
							Identity: &AgentIdentity{
								Name: "Gemini",
							},
						},
					},
				}
				if err := conn.WriteJSON(ResponseFrame{
					Type:    FrameTypeResponse,
					ID:      frame.ID,
					OK:      true,
					Payload: mustMarshal(result),
				}); err != nil {
					return
				}

			case "chat.send":
				if err := conn.WriteJSON(ResponseFrame{
					Type:    FrameTypeResponse,
					ID:      frame.ID,
					OK:      true,
					Payload: mustMarshal(map[string]string{"runId": "test-run-001"}),
				}); err != nil {
					return
				}

			default:
				if err := conn.WriteJSON(ResponseFrame{
					Type: FrameTypeResponse,
					ID:   frame.ID,
					OK:   false,
					Error: &ErrorShape{
						Code:    "INVALID_REQUEST",
						Message: "unknown method: " + frame.Method,
					},
				}); err != nil {
					return
				}
			}
		}
	}))
}

func mustMarshal(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func TestClientConnect(t *testing.T) {
	server := mockGateway(t, "test-password")
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")

	client := NewClient(wsURL, "test-password")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err := client.Connect(ctx)
	require.NoError(t, err)
	defer client.Close()

	hello := client.Hello()
	require.NotNil(t, hello)
	assert.Equal(t, ProtocolVersion, hello.Protocol)
	assert.Equal(t, "2026.3.1", hello.Server.Version)
	assert.Equal(t, "test-conn-001", hello.Server.ConnID)
}

func TestClientConnectBadPassword(t *testing.T) {
	server := mockGateway(t, "correct-password")
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")

	client := NewClient(wsURL, "wrong-password")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err := client.Connect(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid password")
}

func TestClientHealth(t *testing.T) {
	server := mockGateway(t, "test-password")
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")

	client := NewClient(wsURL, "test-password")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	require.NoError(t, client.Connect(ctx))
	defer client.Close()

	err := client.Health(ctx)
	assert.NoError(t, err)
}

func TestClientListAgents(t *testing.T) {
	server := mockGateway(t, "test-password")
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")

	client := NewClient(wsURL, "test-password")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	require.NoError(t, client.Connect(ctx))
	defer client.Close()

	result, err := client.ListAgents(ctx)
	require.NoError(t, err)
	assert.Equal(t, "main", result.DefaultID)
	assert.Len(t, result.Agents, 2)
	assert.Equal(t, "main", result.Agents[0].ID)
	assert.Equal(t, "Claude", result.Agents[0].Identity.Name)
	assert.Equal(t, "gemini", result.Agents[1].ID)
}

func TestClientChatSend(t *testing.T) {
	server := mockGateway(t, "test-password")
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")

	client := NewClient(wsURL, "test-password")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	require.NoError(t, client.Connect(ctx))
	defer client.Close()

	err := client.ChatSend(ctx, "main:default", "Hello world")
	assert.NoError(t, err)
}

func TestClientRequestTimeout(t *testing.T) {
	server := mockGateway(t, "test-password")
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")

	client := NewClient(wsURL, "test-password")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	require.NoError(t, client.Connect(ctx))
	defer client.Close()

	// Request with already-cancelled context
	cancelledCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()

	_, err := client.Request(cancelledCtx, "anything", nil)
	assert.Error(t, err)
}

func TestClientHandleMessageDuplicateResponseDoesNotDeadlock(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()

		_ = conn.WriteJSON(EventFrame{
			Type:    FrameTypeEvent,
			Event:   "connect.challenge",
			Payload: mustMarshal(ChallengePayload{Nonce: "dup-nonce"}),
		})
		_, msg, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var connectReq RequestFrame
		if err := json.Unmarshal(msg, &connectReq); err != nil {
			return
		}
		_ = conn.WriteJSON(ResponseFrame{
			Type:    FrameTypeResponse,
			ID:      connectReq.ID,
			OK:      true,
			Payload: mustMarshal(HelloOk{Type: "hello-ok", Protocol: ProtocolVersion}),
		})

		for {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var req RequestFrame
			if err := json.Unmarshal(msg, &req); err != nil {
				return
			}
			resp := ResponseFrame{
				Type:    FrameTypeResponse,
				ID:      req.ID,
				OK:      true,
				Payload: mustMarshal(map[string]string{"status": "ok"}),
			}
			// Send duplicate responses for the same request ID back-to-back,
			// followed by an event so we can verify readLoop stays unblocked.
			if err := conn.WriteJSON(resp); err != nil {
				return
			}
			if err := conn.WriteJSON(resp); err != nil {
				return
			}
			if err := conn.WriteJSON(EventFrame{
				Type:  FrameTypeEvent,
				Event: "after_dup",
			}); err != nil {
				return
			}
		}
	}))
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
	client := NewClient(wsURL, "test-password")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, client.Connect(ctx))
	defer client.Close()

	_, err := client.Request(ctx, "health", nil)
	require.NoError(t, err)

	select {
	case evt := <-client.Events():
		assert.Equal(t, "after_dup", evt.Name)
	case <-time.After(2 * time.Second):
		t.Fatal("readLoop deadlocked after duplicate response ID")
	}

	// Follow-up request must also succeed without pendMu deadlock.
	_, err = client.Request(ctx, "health", nil)
	require.NoError(t, err)
}

func TestClientReadLoopExitDoesNotDeadlockOnPendingRequest(t *testing.T) {
	reqReceived := make(chan struct{}, 1)
	releaseDrop := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()

		_ = conn.WriteJSON(EventFrame{
			Type:    FrameTypeEvent,
			Event:   "connect.challenge",
			Payload: mustMarshal(ChallengePayload{Nonce: "drop-nonce"}),
		})
		_, msg, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var connectReq RequestFrame
		if err := json.Unmarshal(msg, &connectReq); err != nil {
			return
		}
		_ = conn.WriteJSON(ResponseFrame{
			Type:    FrameTypeResponse,
			ID:      connectReq.ID,
			OK:      true,
			Payload: mustMarshal(HelloOk{Type: "hello-ok", Protocol: ProtocolVersion}),
		})

		_, msg, err = conn.ReadMessage()
		if err != nil {
			return
		}
		var req RequestFrame
		if err := json.Unmarshal(msg, &req); err != nil {
			return
		}
		reqReceived <- struct{}{}
		// Wait until client context cancels or test releases, then send response and close.
		<-releaseDrop
		_ = conn.WriteJSON(ResponseFrame{
			Type:    FrameTypeResponse,
			ID:      req.ID,
			OK:      true,
			Payload: mustMarshal(map[string]string{"status": "late"}),
		})
	}))
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
	client := NewClient(wsURL, "test-password")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, client.Connect(ctx))

	reqCtx, reqCancel := context.WithCancel(ctx)
	reqErr := make(chan error, 1)
	go func() {
		_, err := client.Request(reqCtx, "slow", nil)
		reqErr <- err
	}()

	select {
	case <-reqReceived:
	case <-time.After(2 * time.Second):
		t.Fatal("server never received request")
	}

	reqCancel()
	close(releaseDrop)

	select {
	case err := <-reqErr:
		require.Error(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("canceled request did not return")
	}

	closeDone := make(chan error, 1)
	go func() {
		closeDone <- client.Close()
	}()
	select {
	case err := <-closeDone:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Close deadlocked waiting for readLoop cleanup")
	}
}

func TestClientConnectWithReconnectCloseNoRace(t *testing.T) {
	server := mockGateway(t, "test-password")
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")

	for range 10 {
		client := NewClient(wsURL, "test-password")
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		require.NoError(t, client.ConnectWithReconnect(ctx))
		cancel()

		// Close concurrently with readLoop exiting; under -race this catches
		// unsynchronized access to autoReconnect / conn / hello.
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = client.Hello()
		}()
		require.NoError(t, client.Close())
		<-done
	}
}

func TestClientConnectAfterCloseReturnsError(t *testing.T) {
	server := mockGateway(t, "test-password")
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
	client := NewClient(wsURL, "test-password")
	require.NoError(t, client.Close())

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	err := client.Connect(ctx)
	require.Error(t, err, "Connect after Close must fail")

	err = client.ConnectWithReconnect(ctx)
	require.Error(t, err, "ConnectWithReconnect after Close must fail")
}

func TestClientCloseCancelsInFlightConnect(t *testing.T) {
	t.Run("cancels_in_flight_dial", func(t *testing.T) {
		arrived := make(chan struct{})
		release := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(arrived)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}))
		defer func() {
			close(release)
			server.Close()
		}()

		wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
		client := NewClient(wsURL, "test-password")

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		errCh := make(chan error, 1)
		go func() {
			errCh <- client.Connect(ctx)
		}()

		select {
		case <-arrived:
		case <-time.After(2 * time.Second):
			t.Fatal("dial never reached server")
		}

		require.NoError(t, client.Close())

		select {
		case err := <-errCh:
			require.Error(t, err, "in-flight Connect must fail when Close is called")
		case <-time.After(1 * time.Second):
			t.Fatal("Close did not cancel in-flight Connect dial")
		}
	})

	t.Run("cancels_in_flight_handshake", func(t *testing.T) {
		upgraded := make(chan struct{})
		release := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer conn.Close()
			close(upgraded)
			<-release
		}))
		defer func() {
			close(release)
			server.Close()
		}()

		wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
		client := NewClient(wsURL, "test-password")

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		errCh := make(chan error, 1)
		go func() {
			errCh <- client.Connect(ctx)
		}()

		select {
		case <-upgraded:
		case <-time.After(2 * time.Second):
			t.Fatal("handshake never reached upgrade")
		}

		require.NoError(t, client.Close())

		select {
		case err := <-errCh:
			require.Error(t, err, "in-flight handshake must fail when Close is called")
		case <-time.After(1 * time.Second):
			t.Fatal("Close did not cancel in-flight handshake")
		}
	})
}

func TestClientCloseJoinsReconnectGoroutine(t *testing.T) {
	firstDrop := make(chan struct{})
	dialBlocked := make(chan struct{})
	dialCanceled := make(chan struct{})
	releaseDial := make(chan struct{})
	var hits atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			_ = conn.WriteJSON(EventFrame{
				Type:    FrameTypeEvent,
				Event:   "connect.challenge",
				Payload: mustMarshal(ChallengePayload{Nonce: "n1"}),
			})
			_, msg, err := conn.ReadMessage()
			if err != nil {
				_ = conn.Close()
				return
			}
			var req RequestFrame
			_ = json.Unmarshal(msg, &req)
			_ = conn.WriteJSON(ResponseFrame{
				Type:    FrameTypeResponse,
				ID:      req.ID,
				OK:      true,
				Payload: mustMarshal(HelloOk{Type: "hello-ok", Protocol: ProtocolVersion}),
			})
			<-firstDrop
			_ = conn.Close()
			return
		}
		// Second attempt (from reconnect): block until Close cancels dial.
		close(dialBlocked)
		select {
		case <-r.Context().Done():
			close(dialCanceled)
		case <-releaseDial:
		}
	}))
	defer func() {
		close(releaseDial)
		server.Close()
	}()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
	client := NewClient(wsURL, "test-password")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, client.ConnectWithReconnect(ctx))

	// Speed up reconnect backoff so the test runs fast and deterministically.
	client.connMu.Lock()
	client.backoff = 10 * time.Millisecond
	client.connMu.Unlock()

	close(firstDrop)

	select {
	case <-dialBlocked:
	case <-time.After(2 * time.Second):
		t.Fatal("reconnect never started dialing")
	}

	closeDone := make(chan error, 1)
	go func() {
		closeDone <- client.Close()
	}()

	select {
	case err := <-closeDone:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Close hung waiting for reconnect goroutine")
	}

	select {
	case <-dialCanceled:
	case <-time.After(1 * time.Second):
		t.Fatal("Close did not cancel reconnect's in-flight dial")
	}
	assert.Equal(t, int32(2), hits.Load(), "Close must stop further reconnect attempts")
}

func TestClientConcurrentConnectAndCloseNoRace(t *testing.T) {
	server := mockGateway(t, "test-password")
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http")

	for range 20 {
		client := NewClient(wsURL, "test-password")
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)

		connectDone := make(chan error, 1)
		go func() {
			connectDone <- client.Connect(ctx)
		}()

		require.NoError(t, client.Close())

		select {
		case <-connectDone:
		case <-time.After(2 * time.Second):
			t.Fatal("Connect hung after concurrent Close")
		}

		// Subsequent Connect and Request on a closed client must fail.
		require.Error(t, client.Connect(ctx))
		_, err := client.Request(ctx, "health", nil)
		require.Error(t, err)
		cancel()
	}
}

func TestClientCloseWaitsForInFlightConnect(t *testing.T) {
	origDial := websocket.DefaultDialer.NetDialContext
	t.Cleanup(func() {
		websocket.DefaultDialer.NetDialContext = origDial
	})

	dialStarted := make(chan struct{})
	dialCanceled := make(chan struct{})
	releaseDial := make(chan struct{})

	websocket.DefaultDialer.NetDialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		close(dialStarted)
		select {
		case <-ctx.Done():
			close(dialCanceled)
		case <-time.After(2 * time.Second):
		}
		<-releaseDial
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, context.Canceled
	}

	client := NewClient("ws://127.0.0.1:1", "test-password")
	connectErr := make(chan error, 1)
	go func() {
		connectErr <- client.Connect(context.Background())
	}()

	select {
	case <-dialStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("Connect never entered NetDialContext")
	}

	closeDone := make(chan error, 1)
	go func() {
		closeDone <- client.Close()
	}()

	select {
	case err := <-closeDone:
		close(releaseDial)
		<-connectErr
		t.Fatalf("Close returned (%v) before in-flight Connect finished", err)
	case <-dialCanceled:
	case <-time.After(2 * time.Second):
		close(releaseDial)
		t.Fatal("Close did not cancel in-flight dial context")
	}

	// Close must not return while Connect's setup is still running.
	select {
	case err := <-closeDone:
		close(releaseDial)
		<-connectErr
		t.Fatalf("Close returned (%v) before in-flight Connect finished", err)
	case <-time.After(100 * time.Millisecond):
	}

	close(releaseDial)

	select {
	case err := <-closeDone:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not return after in-flight Connect finished")
	}

	select {
	case err := <-connectErr:
		require.Error(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Connect did not return after release")
	}
}

func TestClientStaleReconnectDoesNotReplaceHealthyExplicitConnect(t *testing.T) {
	serveConn := func(conn *websocket.Conn, connID string, onConnected func(), holdBeforeChallenge <-chan struct{}) {
		defer conn.Close()
		if holdBeforeChallenge != nil {
			<-holdBeforeChallenge
		}
		if err := conn.WriteJSON(EventFrame{
			Type:    FrameTypeEvent,
			Event:   "connect.challenge",
			Payload: mustMarshal(ChallengePayload{Nonce: "nonce-" + connID}),
		}); err != nil {
			return
		}
		_, msg, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var connectReq RequestFrame
		if err := json.Unmarshal(msg, &connectReq); err != nil {
			return
		}
		if err := conn.WriteJSON(ResponseFrame{
			Type: FrameTypeResponse,
			ID:   connectReq.ID,
			OK:   true,
			Payload: mustMarshal(HelloOk{
				Type:     "hello-ok",
				Protocol: ProtocolVersion,
				Server:   ServerInfo{Version: "2026.3.1", ConnID: connID},
			}),
		}); err != nil {
			return
		}
		if onConnected != nil {
			onConnected()
		}
		for {
			_, msg, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var frame RequestFrame
			if err := json.Unmarshal(msg, &frame); err != nil {
				continue
			}
			if err := conn.WriteJSON(ResponseFrame{
				Type:    FrameTypeResponse,
				ID:      frame.ID,
				OK:      true,
				Payload: mustMarshal(map[string]string{"conn_id": connID}),
			}); err != nil {
				return
			}
		}
	}

	t.Run("skips_retry_when_explicit_connect_succeeds_during_backoff", func(t *testing.T) {
		dropFirst := make(chan struct{})
		var connCount atomic.Int32
		var secondClosed atomic.Bool

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := connCount.Add(1)
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			switch n {
			case 1:
				serveConn(conn, "conn-1", func() {
					<-dropFirst
					_ = conn.Close()
				}, nil)
			case 2:
				defer secondClosed.Store(true)
				serveConn(conn, "conn-2", nil, nil)
			default:
				serveConn(conn, "conn-extra", nil, nil)
			}
		}))
		defer server.Close()

		wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
		client := NewClient(wsURL, "test-password")
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		require.NoError(t, client.ConnectWithReconnect(ctx))
		defer client.Close()

		client.connMu.Lock()
		client.backoff = 80 * time.Millisecond
		client.connMu.Unlock()

		// Drop the initial connection so automatic reconnect starts sleeping on backoff.
		close(dropFirst)

		deadline := time.After(2 * time.Second)
		for {
			select {
			case evt := <-client.Events():
				if evt.Name == "_reconnecting" {
					goto reconnecting
				}
			case <-deadline:
				t.Fatal("timed out waiting for _reconnecting event")
			}
		}

	reconnecting:
		// Establish a healthy explicit connection while reconnect is sleeping.
		require.NoError(t, client.Connect(ctx))
		require.Equal(t, "conn-2", client.Hello().Server.ConnID)

		// Wait past the reconnect backoff window; no third connection should be dialed.
		time.Sleep(180 * time.Millisecond)

		assert.Equal(t, int32(2), connCount.Load(), "stale automatic reconnect must not dial a third connection")
		assert.False(t, secondClosed.Load(), "healthy explicit connection must remain open")
		require.NoError(t, client.Health(ctx))
		assert.Equal(t, "conn-2", client.Hello().Server.ConnID)
	})

	t.Run("does_not_publish_in_flight_retry_over_explicit_connect", func(t *testing.T) {
		dropFirst := make(chan struct{})
		reconnectStarted := make(chan struct{})
		releaseReconnect := make(chan struct{})
		var connCount atomic.Int32
		var explicitClosed atomic.Bool

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := connCount.Add(1)
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			switch n {
			case 1:
				serveConn(conn, "conn-1", func() {
					<-dropFirst
					_ = conn.Close()
				}, nil)
			case 2:
				// Automatic reconnect attempt: pause before challenge until explicit Connect finishes.
				close(reconnectStarted)
				serveConn(conn, "conn-stale-retry", nil, releaseReconnect)
			case 3:
				defer explicitClosed.Store(true)
				serveConn(conn, "conn-explicit", nil, nil)
			default:
				serveConn(conn, "conn-extra", nil, nil)
			}
		}))
		defer func() {
			select {
			case <-releaseReconnect:
			default:
				close(releaseReconnect)
			}
			server.Close()
		}()

		wsURL := "ws" + strings.TrimPrefix(server.URL, "http")
		client := NewClient(wsURL, "test-password")
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		require.NoError(t, client.ConnectWithReconnect(ctx))
		defer client.Close()

		client.connMu.Lock()
		client.backoff = 10 * time.Millisecond
		client.connMu.Unlock()

		close(dropFirst)

		select {
		case <-reconnectStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("automatic reconnect never started dialing")
		}

		// Explicit Connect completes while the automatic reconnect handshake is still in flight.
		require.NoError(t, client.Connect(ctx))
		require.Equal(t, "conn-explicit", client.Hello().Server.ConnID)

		// Let the stale automatic reconnect finish its handshake.
		close(releaseReconnect)
		time.Sleep(100 * time.Millisecond)

		assert.False(t, explicitClosed.Load(), "stale reconnect must not close the active explicit connection")
		assert.Equal(t, "conn-explicit", client.Hello().Server.ConnID)
		require.NoError(t, client.Health(ctx))
	})
}
