package session

import (
	"bufio"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
)

// AgyTurn is a single correlated final response from a fresh, exclusive
// --no-server stream. Neither a hook nor the display transcript is evidence.
type AgyTurn struct {
	Conversation string
	Reply        string
	verified     bool
}

type streamStep struct {
	Conversation string            `json:"conversation_id"`
	Index        *int              `json:"step_index"`
	State        string            `json:"state"`
	Kind         string            `json:"step_type"`
	Text         string            `json:"text_delta"`
	Calls        []json.RawMessage `json:"tool_calls"`
}

type agyEvent struct {
	Event        string `json:"event"`
	Conversation string `json:"conversation_id"`
	Init         *struct {
		CWD string `json:"cwd"`
	} `json:"init"`
	Step   *streamStep `json:"step_update"`
	Result *struct {
		Conversation string `json:"conversation_id"`
		Status       string `json:"status"`
		Turns        int    `json:"num_turns"`
		Response     string `json:"response"`
	} `json:"result"`
}

// AgyCompletion consumes the private stdout of exactly one successful process.
// Baseline is always -1. Require step 0, one tool-free model step, matching
// streamed text and a terminal SUCCESS echoing this attempt's random challenge.
// This challenge provides correlation, never authority over other attempts.
func AgyCompletion(r io.Reader, attempt, expectedCWD string) (AgyTurn, error) {
	bad := errors.New("unconfirmed Antigravity turn")
	if _, err := hex.DecodeString(attempt); len(attempt) != 32 || err != nil || !filepath.IsAbs(expectedCWD) {
		return AgyTurn{}, bad
	}
	const maxStream = 2 << 20
	input := &io.LimitedReader{R: r, N: maxStream + 1}
	scan := bufio.NewScanner(input)
	scan.Buffer(nil, maxStream)
	var text strings.Builder
	var turn AgyTurn
	var user, done bool
	for scan.Scan() {
		var ev agyEvent
		if turn.verified || json.Unmarshal(scan.Bytes(), &ev) != nil {
			return AgyTurn{}, bad
		}
		switch ev.Event {
		case "init":
			if turn.Conversation != "" || ev.Init == nil || ev.Init.CWD != expectedCWD || ev.Conversation == "" || antigravityValidConversationID(ev.Conversation) != ev.Conversation {
				return AgyTurn{}, bad
			}
			turn.Conversation = ev.Conversation
		case "step_update":
			s := ev.Step
			if s == nil || s.Index == nil || turn.Conversation == "" || s.Conversation != turn.Conversation || len(s.Calls) != 0 || done {
				return AgyTurn{}, bad
			}
			if !user {
				if *s.Index != 0 || s.Kind != "user_input" || s.State != "DONE" {
					return AgyTurn{}, bad
				}
				user = true
				continue
			}
			if *s.Index != 1 || s.Kind != "agent_response" || (s.State != "ACTIVE" && s.State != "DONE") {
				return AgyTurn{}, bad
			}
			text.WriteString(s.Text)
			done = s.State == "DONE"
		case "result":
			final := ev.Result
			if !done || final == nil || final.Conversation != turn.Conversation || final.Turns != 1 || final.Status != "SUCCESS" || strings.TrimSpace(text.String()) != strings.TrimSpace(final.Response) {
				return AgyTurn{}, bad
			}
			reply, ok := strings.CutPrefix(strings.TrimSpace(final.Response), attempt)
			if !ok || len(reply) == 0 || strings.IndexAny(reply, " \n\t\r") != 0 || strings.TrimSpace(reply) == "" {
				return AgyTurn{}, bad
			}
			turn.Reply = strings.TrimSpace(reply)
			turn.verified = true
		default:
			return AgyTurn{}, bad
		}
	}
	if !turn.verified || scan.Err() != nil || input.N == 0 {
		return AgyTurn{}, bad
	}
	return turn, nil
}
