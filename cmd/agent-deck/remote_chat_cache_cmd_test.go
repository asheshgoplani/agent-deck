package main

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/remotechat"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// `remote clear-chat-cache <name> [session]` drops the local Chat cache of
// a remote's chats under the effective local profile (#3404 stage 5).
func TestRemoteClearChatCache(t *testing.T) {
	profileDir, err := session.GetProfileDir(session.GetEffectiveProfile(""))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(profileDir, 0o700); err != nil { // as the TUI made it
		t.Fatal(err)
	}
	var stores []*remotechat.Store
	for _, id := range []string{"run-1", "run-2"} {
		s, err := remotechat.Open(profileDir, remotechat.Key{Remote: "dev", Profile: "default", Session: id})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Apply(remotechat.Page{Turns: []json.RawMessage{json.RawMessage(`{"id":"r1","kind":"user"}`)}, Cursor: "c1"}); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveDraft("draft " + id); err != nil {
			t.Fatal(err)
		}
		stores = append(stores, s)
	}

	var out, errOut bytes.Buffer
	if code := runRemoteClearChatCache(&out, &errOut, "", []string{"--json", "dev", "run-1"}); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	var ans struct {
		Remote  string `json:"remote"`
		Session string `json:"session"`
		Cleared int    `json:"cleared"`
	}
	if err := json.Unmarshal(out.Bytes(), &ans); err != nil || ans.Cleared != 1 || ans.Remote != "dev" || ans.Session != "run-1" {
		t.Fatalf("answer %q (%v)", out.String(), err)
	}
	if rows, _, _ := stores[0].Rows(); len(rows) != 0 {
		t.Fatal("run-1 kept its rows")
	}
	if rows, _, _ := stores[1].Rows(); len(rows) != 1 {
		t.Fatal("run-2 was cleared")
	}

	out.Reset()
	if code := runRemoteClearChatCache(&out, &errOut, "", []string{"dev"}); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "1 chat on dev") { // run-1 was cleared already

		t.Fatalf("text answer %q", out.String())
	}
	if d, _ := stores[1].Draft(); d != "draft run-2" {
		t.Fatalf("draft = %q", d)
	}

	for _, args := range [][]string{{}, {"../etc"}, {"dev", "a/b"}, {"dev", "run-1", "extra"}, {"--bogus", "dev"}} {
		errOut.Reset()
		if code := runRemoteClearChatCache(&out, &errOut, "", args); code != 2 {
			t.Errorf("args %q: exit %d, want 2", args, code)
		}
	}
}
