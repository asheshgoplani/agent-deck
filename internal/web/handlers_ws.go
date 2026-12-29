package web

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/menudata"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"github.com/gorilla/websocket"
	"golang.org/x/time/rate"
)

// tmuxSessionNotFoundHint is the banner text the web terminal shows when the
// session has no tmux session (never started, stopped, or killed). It names
// the controls the banner and the work head really have, on desktop and on
// phones: the banner's own "Restart session" button and the Restart button
// above the terminal. (It used to send users to a sidebar icon phones do not
// have and to the `r` key, which renames.)
const tmuxSessionNotFoundHint = "The tmux session for this entry is not running. Use Restart session below, or Restart above the terminal, to start a fresh tmux session."

type wsClientMessage struct {
	Type string `json:"type"`
	Data string `json:"data,omitempty"`
	Cols int    `json:"cols,omitempty"`
	Rows int    `json:"rows,omitempty"`
}

type wsServerMessage struct {
	Type      string    `json:"type"` // status, error
	Event     string    `json:"event,omitempty"`
	Code      string    `json:"code,omitempty"`
	Message   string    `json:"message,omitempty"`
	Hint      string    `json:"hint,omitempty"` // #782: actionable next step for terminal-fatal errors
	SessionID string    `json:"sessionId,omitempty"`
	Profile   string    `json:"profile,omitempty"`
	ReadOnly  bool      `json:"readOnly,omitempty"`
	Time      time.Time `json:"time,omitempty"`
}

var wsUpgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	CheckOrigin:     allowWSOrigin,
}

// WebSocket keepalive tunables. The terminal socket sends protocol-level pings
// every wsPingPeriod and tears the connection down if no pong (or any message)
// arrives within wsPongWait, so a vanished peer can't leave the read loop —
// and its tmux/SSH attach bridge — blocked forever. Overridable in tests.
var (
	wsPongWait   = 60 * time.Second
	wsPingPeriod = (wsPongWait * 9) / 10
)

// remoteWSLimits bounds inbound message size and input throughput on remote
// SSH-PTY terminal WebSockets. Stored per Server so tests can tighten limits
// without racing on package globals.
type remoteWSLimits struct {
	maxMessageBytes  int64
	inputRatePerSec  rate.Limit
	inputRateBurst   int
	inputBytesPerSec rate.Limit
	inputBytesBurst  int
	inputMaxWait     time.Duration
}

func defaultRemoteWSLimits() remoteWSLimits {
	return remoteWSLimits{
		maxMessageBytes:  64 << 10,
		inputRatePerSec:  rate.Limit(120),
		inputRateBurst:   240,
		inputBytesPerSec: rate.Limit(64 << 10),
		inputBytesBurst:  128 << 10,
		inputMaxWait:     2 * time.Second,
	}
}

type terminalWSOpts struct {
	closeOnBridgeExit bool
	blockInput        bool
	enforceLimits     bool
	onDone            func()
}

// waitWSLimit applies bounded backpressure for bursts up to maxWait so large
// chunked pastes are paced rather than silently truncated, while immediately
// rejecting payloads exceeding burst or sustained floods exceeding maxWait.
func waitWSLimit(lim *rate.Limiter, n int, maxWait time.Duration, cancel <-chan struct{}) (allowed, canceled bool) {
	if n <= 0 {
		return true, false
	}
	if n > lim.Burst() {
		return false, false
	}
	res := lim.ReserveN(time.Now(), n)
	if !res.OK() {
		return false, false
	}
	delay := res.Delay()
	if delay <= 0 {
		return true, false
	}
	if delay > maxWait {
		res.Cancel()
		return false, false
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true, false
	case <-cancel:
		res.Cancel()
		return false, true
	}
}

func allowWSOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}

	originURL, err := url.Parse(origin)
	if err != nil || originURL.Host == "" {
		return false
	}

	return strings.EqualFold(originURL.Host, r.Host)
}

func (s *Server) handleSessionWS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeAPIError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}

	if !s.authorizeWSRequest(r) {
		writeAPIError(w, http.StatusUnauthorized, "UNAUTHORIZED", "unauthorized")
		return
	}

	const prefix = "/ws/session/"
	sessionID := strings.TrimPrefix(r.URL.Path, prefix)
	if sessionID == "" || strings.Contains(sessionID, "/") {
		writeAPIError(w, http.StatusBadRequest, "INVALID_REQUEST", "session id is required")
		return
	}
	// sessionID is attacker-controlled (raw URL path segment); every log call
	// below must use this sanitized copy, never sessionID itself, so a crafted
	// CRLF/control-char id can't forge fake log lines (go/log-injection).
	logSessionID := logging.SanitizeValue(sessionID)

	// Resolve the session from the cached snapshot first. LoadMenuSnapshot
	// can hold the menu-data lock for a full inline refresh (seconds on a
	// busy host with many sessions), and the terminal open only needs the
	// tmux target. Unknown ids are read from storage without that refresh,
	// so new sessions and the 404 path do not wait for it either (#2663).
	var (
		menuSession *MenuSession
		profile     string
		err         error
	)
	if cached, ok := s.menuData.(interface{ CachedMenuSnapshot() *MenuSnapshot }); ok {
		snapshot := cached.CachedMenuSnapshot()
		if menuSession = snapshot.SessionByID(sessionID); menuSession != nil {
			profile = snapshot.Profile
		}
	}
	fromCache := menuSession != nil
	if !fromCache {
		menuSession, profile, err = menudata.ResolveMenuSession(s.menuData, sessionID)
		if err != nil {
			writeAPIError(w, http.StatusInternalServerError, "INTERNAL_ERROR", "failed to load session data")
			return
		}
		if menuSession == nil {
			writeAPIError(w, http.StatusNotFound, "NOT_FOUND", "session not found")
			return
		}
	}

	var attach func(*wsConnWriter) (*tmuxPTYBridge, *wsServerMessage)
	if menuSession.TmuxSession != "" {
		ignoreSize := r.URL.Query().Get("ignore-size") == "1"
		attach = func(writer *wsConnWriter) (*tmuxPTYBridge, *wsServerMessage) {
			attachFn := attachTmuxPTYBridge
			if ignoreSize {
				attachFn = attachSizeIgnoringTmuxPTYBridge
			}
			bridge, err := attachFn(menuSession.TmuxSession, menuSession.TmuxSocketName, sessionID, writer)
			if err != nil && fromCache && errors.Is(err, ErrTmuxSessionNotFound) {
				// The cached snapshot can name a tmux session that was replaced
				// since it was published (restart/start recreate the tmux session
				// under a new name, possibly from the CLI or TUI). Re-resolve
				// from storage and retry once if the target changed.
				freshSession, _, loadErr := menudata.ResolveMenuSession(s.menuData, sessionID)
				if loadErr == nil && freshSession != nil && freshSession.TmuxSession != "" &&
					(freshSession.TmuxSession != menuSession.TmuxSession ||
						freshSession.TmuxSocketName != menuSession.TmuxSocketName) {
					menuSession = freshSession
					bridge, err = attachFn(menuSession.TmuxSession, menuSession.TmuxSocketName, sessionID, writer)
				}
			}
			if err != nil {
				logging.ForComponent(logging.CompWeb).Error("terminal_attach_failed",
					slog.String("session_id", logSessionID),
					slog.String("tmux_session", menuSession.TmuxSession),
					slog.String("error", err.Error()))
				code, message, hint := terminalAttachFailure(err)
				return nil, &wsServerMessage{
					Type:      "error",
					Code:      code,
					Message:   message,
					Hint:      hint,
					SessionID: sessionID,
					Time:      time.Now().UTC(),
				}
			}
			return bridge, nil
		}
	}

	s.serveTerminalWS(w, r, sessionID, profile, logSessionID, attach, terminalWSOpts{
		blockInput: s.cfg.ReadOnly,
	})
}

func (s *Server) serveTerminalWS(
	w http.ResponseWriter,
	r *http.Request,
	sessionID string,
	profile string,
	logSessionID string,
	attach func(writer *wsConnWriter) (*tmuxPTYBridge, *wsServerMessage),
	opts terminalWSOpts,
) {
	if s.baseCtx != nil && s.baseCtx.Err() != nil {
		writeAPIError(w, http.StatusServiceUnavailable, ErrCodeInternalError, "server is shutting down")
		return
	}
	// Register with terminalWSWG BEFORE Upgrade hijacks the connection so
	// http.Server.Shutdown guarantees Add happens-before terminalWSWG.Wait.
	s.terminalWSWG.Add(1)
	defer func() {
		if opts.onDone != nil {
			opts.onDone()
		}
		s.terminalWSWG.Done()
	}()
	conn, err := wsUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	limits := s.wsLimits
	if opts.enforceLimits && limits.maxMessageBytes > 0 {
		conn.SetReadLimit(limits.maxMessageBytes)
	}
	var closeConnOnce sync.Once
	closeConn := func() {
		closeConnOnce.Do(func() { _ = conn.Close() })
	}
	defer closeConn()
	var activeBridge atomic.Pointer[tmuxPTYBridge]

	// Keepalive so dead peers are detected and the deferred bridge teardown
	// actually runs. Without this, an idle session whose client vanished
	// (network drop, mobile app killed) leaves the read loop below blocked
	// forever in ReadMessage, so `defer bridge.Close()` never fires and the
	// tmux attach client leaks. Because attached clients participate in window
	// sizing, a leaked client can then distort the shared geometry for every
	// other viewer — for example, a phone terminal may stop wrapping correctly.
	// We send protocol-level pings and require a pong within pongWait; both
	// browsers and URLSessionWebSocketTask answer pings automatically.
	pongWait, pingPeriod := wsPongWait, wsPingPeriod
	_ = conn.SetReadDeadline(time.Now().Add(pongWait))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(pongWait))
	})
	stopPing := make(chan struct{})
	pingDone := make(chan struct{})
	var baseDone <-chan struct{}
	if s.baseCtx != nil {
		baseDone = s.baseCtx.Done()
	}
	defer func() {
		closeConn()
		close(stopPing)
		<-pingDone
	}()
	go func() {
		defer close(pingDone)
		ticker := time.NewTicker(pingPeriod)
		defer ticker.Stop()
		for {
			select {
			case <-stopPing:
				return
			case <-baseDone:
				_ = conn.WriteControl(
					websocket.CloseMessage,
					websocket.FormatCloseMessage(websocket.CloseGoingAway, "server shutting down"),
					time.Now().Add(time.Second),
				)
				closeConn()
				if b := activeBridge.Load(); b != nil {
					b.shutdown()
				}
				return
			case <-ticker.C:
				// WriteControl may be called concurrently with the writer. A
				// transient send failure (e.g. brief writer-lock contention)
				// must not permanently stop pings and strand a healthy peer —
				// the read deadline is the sole liveness arbiter, so just retry
				// on the next tick. A genuinely dead conn is reaped read-side,
				// after which close(stopPing) ends this goroutine.
				_ = conn.WriteControl(websocket.PingMessage, nil,
					time.Now().Add(10*time.Second))
			}
		}
	}()

	writer := newWSConnWriter(conn)

	_ = writer.WriteJSON(wsServerMessage{
		Type:      "status",
		Event:     "connected",
		SessionID: sessionID,
		Profile:   profile,
		ReadOnly:  opts.blockInput,
		Time:      time.Now().UTC(),
	})
	_ = writer.WriteJSON(wsServerMessage{
		Type:      "status",
		Event:     "ready",
		SessionID: sessionID,
		Time:      time.Now().UTC(),
	})

	var bridge *tmuxPTYBridge
	if attach != nil {
		var errMsg *wsServerMessage
		bridge, errMsg = attach(writer)
		if errMsg != nil {
			_ = writer.WriteJSON(*errMsg)
			if opts.closeOnBridgeExit {
				_ = conn.WriteControl(
					websocket.CloseMessage,
					websocket.FormatCloseMessage(websocket.CloseInternalServerErr, "terminal attach failed"),
					time.Now().Add(2*time.Second),
				)
				return
			}
		} else if bridge != nil {
			activeBridge.Store(bridge)
			defer func() {
				closeConn()
				bridge.Close()
			}()
			_ = writer.WriteJSON(wsServerMessage{
				Type:      "status",
				Event:     "terminal_attached",
				SessionID: sessionID,
				Time:      time.Now().UTC(),
			})
			if opts.closeOnBridgeExit {
				stopWatch := make(chan struct{})
				watchDone := make(chan struct{})
				defer func() {
					closeConn()
					close(stopWatch)
					<-watchDone
				}()
				go func() {
					defer close(watchDone)
					select {
					case <-bridge.done:
						if !bridge.sessionClosedSent.Swap(true) {
							_ = writer.WriteJSON(wsServerMessage{
								Type:      "status",
								Event:     "session_closed",
								SessionID: sessionID,
								Time:      time.Now().UTC(),
							})
						}
						_ = conn.WriteControl(
							websocket.CloseMessage,
							websocket.FormatCloseMessage(websocket.CloseNormalClosure, "remote session ended"),
							time.Now().Add(2*time.Second),
						)
						closeConn()
					case <-stopWatch:
					}
				}()
			}
		}
	}

	var frameLimiter, byteLimiter *rate.Limiter
	if opts.enforceLimits {
		frameLimiter = rate.NewLimiter(limits.inputRatePerSec, limits.inputRateBurst)
		byteLimiter = rate.NewLimiter(limits.inputBytesPerSec, limits.inputBytesBurst)
	}

	for {
		_, payload, err := conn.ReadMessage()
		if err != nil {
			// A keepalive read-deadline reap surfaces as a net.Error timeout,
			// which IsUnexpectedCloseError treats as expected — so log it
			// explicitly, otherwise a dead-peer teardown leaves no trace and is
			// indistinguishable from a normal close in production logs.
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				logging.ForComponent(logging.CompWeb).Warn("websocket_keepalive_timeout",
					slog.String("session_id", logSessionID),
					slog.String("error", logging.SanitizeValue(err.Error())))
			} else if websocket.IsUnexpectedCloseError(
				err,
				websocket.CloseNormalClosure,
				websocket.CloseGoingAway,
				websocket.CloseNoStatusReceived,
			) {
				// err may be a *websocket.CloseError whose Text is the
				// peer-supplied close reason (attacker-controlled) — sanitize
				// it same as logSessionID above (go/log-injection).
				logging.ForComponent(logging.CompWeb).Warn("websocket_closed_unexpectedly",
					slog.String("session_id", logSessionID),
					slog.String("error", logging.SanitizeValue(err.Error())))
			}
			return
		}
		// A real message is also liveness — extend the deadline alongside pongs.
		_ = conn.SetReadDeadline(time.Now().Add(pongWait))

		if opts.enforceLimits {
			ok, canceled := waitWSLimit(frameLimiter, 1, limits.inputMaxWait, baseDone)
			if canceled {
				return
			}
			if !ok {
				_ = writer.WriteJSON(wsServerMessage{
					Type:      "error",
					Code:      ErrCodeRateLimited,
					Message:   "terminal message rate limit exceeded",
					SessionID: sessionID,
					Time:      time.Now().UTC(),
				})
				continue
			}
		}

		var msg wsClientMessage
		if err := json.Unmarshal(payload, &msg); err != nil {
			_ = writer.WriteJSON(wsServerMessage{
				Type:      "error",
				Code:      "INVALID_MESSAGE",
				Message:   "invalid json payload",
				SessionID: sessionID,
				Time:      time.Now().UTC(),
			})
			continue
		}

		switch msg.Type {
		case "ping":
			_ = writer.WriteJSON(wsServerMessage{
				Type:      "status",
				Event:     "pong",
				SessionID: sessionID,
				Time:      time.Now().UTC(),
			})
		case "input":
			if opts.blockInput {
				_ = writer.WriteJSON(wsServerMessage{
					Type:      "error",
					Code:      "READ_ONLY",
					Message:   "input is disabled in read-only mode",
					SessionID: sessionID,
					Time:      time.Now().UTC(),
				})
				continue
			}
			if opts.enforceLimits {
				ok, canceled := waitWSLimit(byteLimiter, len(msg.Data), limits.inputMaxWait, baseDone)
				if canceled {
					return
				}
				if !ok {
					_ = writer.WriteJSON(wsServerMessage{
						Type:      "error",
						Code:      ErrCodeRateLimited,
						Message:   "terminal input rate limit exceeded",
						SessionID: sessionID,
						Time:      time.Now().UTC(),
					})
					continue
				}
			}
			if bridge == nil {
				_ = writer.WriteJSON(wsServerMessage{
					Type:      "error",
					Code:      "NO_TERMINAL_BRIDGE",
					Message:   "terminal bridge is not attached",
					SessionID: sessionID,
					Time:      time.Now().UTC(),
				})
				continue
			}
			if err := bridge.WriteInput(msg.Data); err != nil {
				_ = writer.WriteJSON(wsServerMessage{
					Type:      "error",
					Code:      "INPUT_WRITE_FAILED",
					Message:   "failed to send input to terminal",
					SessionID: sessionID,
					Time:      time.Now().UTC(),
				})
			}
		case "resize":
			if bridge == nil {
				_ = writer.WriteJSON(wsServerMessage{
					Type:      "error",
					Code:      "NO_TERMINAL_BRIDGE",
					Message:   "terminal bridge is not attached",
					SessionID: sessionID,
					Time:      time.Now().UTC(),
				})
				continue
			}
			if err := bridge.Resize(msg.Cols, msg.Rows); err != nil {
				_ = writer.WriteJSON(wsServerMessage{
					Type:      "error",
					Code:      "RESIZE_FAILED",
					Message:   "failed to resize terminal",
					SessionID: sessionID,
					Time:      time.Now().UTC(),
				})
			}
		default:
			_ = writer.WriteJSON(wsServerMessage{
				Type:      "error",
				Code:      "UNSUPPORTED_MESSAGE",
				Message:   "supported message types: ping,input,resize",
				SessionID: sessionID,
				Time:      time.Now().UTC(),
			})
		}
	}
}

// terminalAttachFailure is what the browser is told about a failed attach.
// #782: terminal-fatal errors get an actionable hint so the WebUI can render
// guidance instead of repeating an opaque `[error:CODE]` line on every
// reconnect attempt.
func terminalAttachFailure(err error) (code, message, hint string) {
	if errors.Is(err, ErrTmuxSessionNotFound) {
		return "TMUX_SESSION_NOT_FOUND", "tmux session is not available", tmuxSessionNotFoundHint
	}
	if errors.Is(err, tmux.ErrServerNotAnswering) {
		return "TERMINAL_ATTACH_FAILED", tmux.ErrServerNotAnswering.Error() +
			". Trying again; if it stays that way, use the Restart button.", ""
	}
	return "TERMINAL_ATTACH_FAILED", "failed to attach terminal bridge", "Check the server logs for details."
}
