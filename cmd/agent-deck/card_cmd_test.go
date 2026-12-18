package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/cards"
)

func TestCardCLI(t *testing.T) {
	for _, cmd := range []string{"answer", "approve", "deliver", "deny"} {
		if err := runCard([]string{cmd}, &bytes.Buffer{}); err == nil {
			t.Fatal(cmd)
		}
	}
	requests := make(chan cards.Request, 5)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/api/card-requests" || r.Header.Get("X-Card-Session") != "test-session" || r.Header.Get("Origin") != "http://"+r.Host || r.Header.Get("Authorization") != "" {
			t.Error("wrong request")
		}
		var req cards.Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		requests <- req
		switch req.Action {
		case "open":
			fmt.Fprintln(w, `{"id":"test","state":"pending"}`)
		case "status":
			fmt.Fprintln(w, `{"id":"test","state":"approved","choice":"Blue"}`)
		case "cancel":
			fmt.Fprintln(w, `{"id":"test","state":"cancelled"}`)
		case "list":
			fmt.Fprintln(w, `[]`)
		default:
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	t.Setenv("AGENTDECK_CARD_PORT", strings.TrimPrefix(server.URL, "http://127.0.0.1:"))
	t.Setenv("AGENTDECK_CARD_TOKEN", "test-session")
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"open", "--type", "region", "--field", "project=docs", "--json"}, "pending"},
		{[]string{"wait", "test", "--json"}, "Blue"},
		{[]string{"list"}, "[]"},
		{[]string{"cancel", "test"}, "cancelled"},
	} {
		var out bytes.Buffer
		if err := runCard(test.args, &out); err != nil || !strings.Contains(out.String(), test.want) {
			t.Fatal(test.args, err, out.String())
		}
	}
	if r := <-requests; r.Type != "region" || r.Fields["project"] != "docs" {
		t.Fatal(r)
	}
	if r := <-requests; r.Action != "status" || r.ID != "test" {
		t.Fatal(r)
	}
}

// card ask/wait exit codes: 0 approved, 2 denied, 3 expired or cancelled,
// 1 error (including a failed secret save).
func TestCardExitCodes(t *testing.T) {
	var final string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req cards.Request
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Action == "open" && req.Type == "secret" {
			http.Error(w, "secret cards refused: this card service runs as the same unix user (uid 1000) as agent sessions (TMUX is set), so any agent could read the vault session or the keychain entry back. Run the card service in its own account: see docs/cards.md#separate-account", http.StatusBadRequest)
			return
		}
		if req.Action == "open" {
			fmt.Fprintln(w, `{"id":"test","state":"pending"}`)
			return
		}
		fmt.Fprintln(w, final)
	}))
	defer server.Close()
	t.Setenv("AGENTDECK_CARD_PORT", strings.TrimPrefix(server.URL, "http://127.0.0.1:"))
	t.Setenv("AGENTDECK_CARD_TOKEN", "test-session")
	for _, tc := range []struct {
		final string
		code  int
	}{
		{`{"id":"test","state":"approved"}`, 0},
		{`{"id":"test","state":"denied","reason":"later"}`, 2},
		{`{"id":"test","state":"expired"}`, 3},
		{`{"id":"test","state":"cancelled"}`, 3},
		{`{"id":"test","state":"cancelled","error":"sink failed"}`, 1},
	} {
		final = tc.final
		for _, args := range [][]string{{"ask", "--title", "x"}, {"wait", "test"}} {
			var out bytes.Buffer
			err := runCard(args, &out)
			if got := cardExitCode(err); got != tc.code || !strings.Contains(out.String(), `"state"`) {
				t.Errorf("%v with %s: exit %d (%v), want %d; out %q", args, tc.final, got, err, tc.code, out.String())
			}
		}
	}
	// open, list and cancel succeed with 0 whatever the state.
	final = `{"id":"test","state":"cancelled"}`
	if err := runCard([]string{"cancel", "test"}, &bytes.Buffer{}); cardExitCode(err) != 0 {
		t.Fatal(err)
	}
	err := runCard([]string{"ask", "--type", "secret", "--sink", "keychain", "--title", "x"}, &bytes.Buffer{})
	if cardExitCode(err) != 1 || err == nil || !strings.Contains(err.Error(), "docs/cards.md#separate-account") {
		t.Fatalf("shared-uid refusal must reach the agent: %v", err)
	}
	if !strings.Contains(cardUsage, "Exit codes") {
		t.Fatal("usage must document exit codes")
	}
}
