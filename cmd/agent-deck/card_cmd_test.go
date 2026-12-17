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
