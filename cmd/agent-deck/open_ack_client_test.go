package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/events"
)

func TestOpenAckReportsClientAndHost(t *testing.T) {
	parallelSubprocessTest(t)
	home := t.TempDir()
	id := addOpenTestSession(t, home, "Report writer")
	stats := openTestBusDir(t, home)

	cases := []struct {
		name       string
		ackPayload map[string]any
		jsonMode   bool
		wantText   string
		wantClient string
		wantHost   string
	}{
		{
			name: "text with app_id and host",
			ackPayload: map[string]any{
				"opened": true,
				"app_id": "mac-studio-app",
				"host":   "mac-studio",
			},
			wantText: "Opened in AgentDeck (session Report writer, client mac-studio-app, host mac-studio)",
		},
		{
			name: "text with client and mac",
			ackPayload: map[string]any{
				"opened": true,
				"client": "AgentDeck",
				"mac":    "laptop.local",
			},
			wantText: "Opened in AgentDeck (session Report writer, client AgentDeck, host laptop.local)",
		},
		{
			name: "text with app_id only",
			ackPayload: map[string]any{
				"opened": true,
				"app_id": "mac-1",
			},
			wantText: "Opened in AgentDeck (session Report writer, client mac-1)",
		},
		{
			name: "text with host only",
			ackPayload: map[string]any{
				"opened": true,
				"host":   "studio",
			},
			wantText: "Opened in AgentDeck (session Report writer, host studio)",
		},
		{
			name: "text legacy ack without client or host",
			ackPayload: map[string]any{
				"opened": true,
			},
			wantText: "Opened in AgentDeck (session Report writer)",
		},
		{
			name: "text sanitizes ANSI and newlines from ack labels",
			ackPayload: map[string]any{
				"opened": true,
				"client": "\x1b[31mfake\x1b[0m\nspoof",
				"host":   "box\r\nline",
			},
			wantText: "Opened in AgentDeck (session Report writer, client fake spoof, host box line)",
		},
		{
			name: "json includes client and host",
			ackPayload: map[string]any{
				"opened": true,
				"app_id": "mac-studio-app",
				"host":   "mac-studio",
			},
			jsonMode:   true,
			wantClient: "mac-studio-app",
			wantHost:   "mac-studio",
		},
		{
			name: "json includes client and mac",
			ackPayload: map[string]any{
				"opened": true,
				"client": "AgentDeck",
				"mac":    "laptop.local",
			},
			jsonMode:   true,
			wantClient: "AgentDeck",
			wantHost:   "laptop.local",
		},
	}

	env := []string{"AGENTDECK_INSTANCE_ID=" + id, "SSH_CONNECTION=fake-remote 1 2 3"}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			curStats := openTestBusDir(t, home)
			responder, err := events.Open(curStats.Dir)
			if err != nil {
				t.Fatal(err)
			}
			defer responder.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			sub, err := responder.Subscribe(ctx, curStats.Cursor)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			defer func() { cancel(); <-done }()
			go func() {
				defer close(done)
				for frame := range sub.Frames() {
					if frame.Kind == events.KindMacappOpen && frame.SessionID == id {
						payload := make(map[string]any, len(tc.ackPayload)+1)
						for k, v := range tc.ackPayload {
							payload[k] = v
						}
						payload["open_event_id"] = frame.EventID
						responder.Publish(events.KindMacappOpenAck, frame.SessionID, payload)
						return
					}
				}
			}()

			args := []string{"open", "https://example.com/report"}
			if tc.jsonMode {
				args = append(args, "--json")
			}
			stdout, stderr, code := runAgentDeckEnv(t, home, "", env, args...)
			if code != 0 {
				t.Fatalf("open failed: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
			}
			if !tc.jsonMode {
				got := strings.TrimSpace(stdout)
				if got != tc.wantText {
					t.Errorf("stdout = %q, want %q", got, tc.wantText)
				}
				return
			}
			var decoded map[string]any
			if err := json.Unmarshal([]byte(stdout), &decoded); err != nil {
				t.Fatalf("invalid json %q: %v", stdout, err)
			}
			if decoded["status"] != "opened" {
				t.Errorf("status = %v, want opened", decoded["status"])
			}
			if got, _ := decoded["client"].(string); got != tc.wantClient {
				t.Errorf("json client = %q, want %q (raw=%s)", got, tc.wantClient, stdout)
			}
			if got, _ := decoded["host"].(string); got != tc.wantHost {
				t.Errorf("json host = %q, want %q (raw=%s)", got, tc.wantHost, stdout)
			}
		})
	}
	_ = stats
}
