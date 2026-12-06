package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// Regression for #782: a terminal-fatal attach error reached the web UI as a
// bare `[error:CODE]` frame with no actionable hint, so the client could only
// spam the opaque code on every reconnect instead of rendering guidance.
func TestRegression_Issue782_AttachErrorFramesCarryHint(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantCode string
		wantHint string
	}{
		{"issue782 tmux session gone", ErrTmuxSessionNotFound, "TMUX_SESSION_NOT_FOUND", tmuxSessionNotFoundHint},
		{"issue782 wrapped tmux session gone", fmt.Errorf("attach agentdeck_x: %w", ErrTmuxSessionNotFound), "TMUX_SESSION_NOT_FOUND", tmuxSessionNotFoundHint},
		{"issue782 generic attach failure", errors.New("pty: boom"), "TERMINAL_ATTACH_FAILED", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := NewServer(Config{ListenAddr: "127.0.0.1:0", Profile: "work"})
			srv.menuData = &fakeMenuDataLoader{snapshot: &MenuSnapshot{
				Profile: "work",
				Items: []MenuItem{
					{Type: MenuItemTypeSession, Session: &MenuSession{ID: "sess-782", TmuxSession: "agentdeck_782"}},
				},
			}}
			recordTmuxAttach(t, func(string) error { return tc.err })

			ts := httptest.NewServer(srv.Handler())
			defer ts.Close()
			conn, _, err := websocket.DefaultDialer.Dial(wsURL(ts.URL, "/ws/session/sess-782"), nil)
			if err != nil {
				t.Fatalf("dial: %v", err)
			}
			defer conn.Close()
			_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))

			for {
				msgType, payload, err := conn.ReadMessage()
				if err != nil {
					t.Fatalf("read before error frame: %v", err)
				}
				if msgType != websocket.TextMessage {
					continue
				}
				var raw map[string]any
				if err := json.Unmarshal(payload, &raw); err != nil {
					continue
				}
				if raw["type"] != "error" {
					continue
				}
				if raw["code"] != tc.wantCode {
					t.Fatalf("code = %v, want %s (frame %s)", raw["code"], tc.wantCode, payload)
				}
				hint, _ := raw["hint"].(string)
				if hint == "" {
					t.Fatalf("error frame has no hint for the web UI to render: %s", payload)
				}
				if tc.wantHint != "" && hint != tc.wantHint {
					t.Fatalf("hint = %q, want %q", hint, tc.wantHint)
				}
				if raw["sessionId"] != "sess-782" {
					t.Fatalf("sessionId = %v, want sess-782", raw["sessionId"])
				}
				return
			}
		})
	}
}
