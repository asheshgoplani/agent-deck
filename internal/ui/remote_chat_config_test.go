package ui

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/remotechat"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// The TUI opens a chat's store with [remote] chat_cache_rows (#3404).
func TestRemoteChat_UsesConfiguredCacheRows(t *testing.T) {
	h, _ := buildRemoteChatHome(t, &chatFakeRemote{block: true})
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)
	if err := session.SaveUserConfig(&session.UserConfig{Remote: session.RemoteAttachSettings{ChatCacheRows: 100}}); err != nil {
		t.Fatal(err)
	}
	session.ClearUserConfigCache()
	h, _ = pressChat(t, h, "alt+c")
	h.remoteChat.mu.Lock()
	e := h.remoteChat.engines[remotechat.Key{Remote: "dev", Profile: "work", Session: "run-1"}]
	h.remoteChat.mu.Unlock()
	if e == nil {
		t.Fatal("no engine for dev/run-1")
	}
	var rows []json.RawMessage
	for i := 0; i < 150; i++ {
		rows = append(rows, json.RawMessage(fmt.Sprintf(`{"id":"r%d","kind":"user"}`, i)))
	}
	if err := e.store.Apply(remotechat.Page{Turns: rows, Cursor: "c1", Reset: true}); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := e.store.Rows(); len(got) != 100 {
		t.Fatalf("the cache keeps %d rows, want the configured 100", len(got))
	}
}
