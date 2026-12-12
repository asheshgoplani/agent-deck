package ui

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/remotechat"
)

// Stage 4 review round 1 (#3404).

// A frame draws only the messages on screen: the cache holds up to 2000
// rows, and View runs after every key and tick.
func TestRemoteChat_ViewDrawsOnlyVisibleMessages(t *testing.T) {
	h, _ := buildRemoteChatHome(t, &chatFakeRemote{block: true})
	store := chatStore(t, h, "run-1")
	rows := make([]json.RawMessage, 0, 2000)
	body := strings.Repeat("words and more words ", 50)
	for i := 0; i < 2000; i++ {
		rows = append(rows, json.RawMessage(fmt.Sprintf(`{"id":"r%d","kind":"assistant","ts":"2026-12-09T10:%02d:%02dZ","body":%q}`, i, (i/60)%60, i%60, body)))
	}
	if err := store.Apply(remotechat.Page{Turns: rows, Cursor: "c1", Reset: true}); err != nil {
		t.Fatal(err)
	}
	h, _ = pressChat(t, h, "alt+c")
	h.remoteChatView.reload()
	remoteChatRenders = 0
	_ = h.remoteChatView.View()
	_ = h.remoteChatView.View()
	if n := remoteChatRenders; n > 2*h.remoteChatView.visibleLines() {
		t.Fatalf("two frames drew %d messages; the screen shows at most %d lines", n, h.remoteChatView.visibleLines())
	}
	if !strings.Contains(h.remoteChatView.View(), "r1999") && !strings.Contains(h.remoteChatView.View(), "words") {
		t.Fatal("the newest message is not on screen")
	}
}

// A second e while an edit is open must not lose the draft put aside.
func TestRemoteChat_SecondEditKeepsDraft(t *testing.T) {
	h, _ := buildRemoteChatHome(t, &chatFakeRemote{block: true})
	h, _ = pressChat(t, h, "alt+c")
	chatEngine(t, h).SetPaused(true)
	for _, m := range []string{"one", "two"} {
		h = typeChat(t, h, m)
		h, _ = pressChat(t, h, "enter")
	}
	h = typeChat(t, h, "my draft")
	h, _ = pressChat(t, h, "tab", "e") // edits "two"
	h = typeChat(t, h, " changed")
	h, _ = pressChat(t, h, "tab", "k", "e") // tries to edit "one" meanwhile
	h, _ = pressChat(t, h, "tab", "esc")    // cancel the edit
	if got := h.remoteChatView.input.Value(); got != "my draft" {
		t.Fatalf("draft after a second e and Esc = %q, want %q", got, "my draft")
	}
}

// x on the message being edited ends the edit and puts the draft back.
func TestRemoteChat_CancelWhileEditingEndsEdit(t *testing.T) {
	h, _ := buildRemoteChatHome(t, &chatFakeRemote{block: true})
	h, _ = pressChat(t, h, "alt+c")
	chatEngine(t, h).SetPaused(true)
	h = typeChat(t, h, "one")
	h, _ = pressChat(t, h, "enter")
	h = typeChat(t, h, "my draft")
	h, _ = pressChat(t, h, "tab", "e", "tab", "x")
	if v := h.remoteChatView; v.editingID != "" || v.input.Value() != "my draft" {
		t.Fatalf("after x on the edited message: editing %q, composer %q", v.editingID, v.input.Value())
	}
}

// An edit that lost the race with the engine keeps its text, as a new
// message, and the draft comes back after it is sent.
func TestRemoteChat_EditLostRaceKeepsText(t *testing.T) {
	h, _ := buildRemoteChatHome(t, &chatFakeRemote{block: true})
	h, _ = pressChat(t, h, "alt+c")
	chatEngine(t, h).SetPaused(true)
	h = typeChat(t, h, "first")
	h, _ = pressChat(t, h, "enter")
	h = typeChat(t, h, "my draft")
	h, _ = pressChat(t, h, "tab", "e")
	store := chatStore(t, h, "run-1")
	// The engine got there first and handed it off.
	in, err := store.ClaimNext("other-tui", time.Minute)
	if err != nil || in == nil {
		t.Fatalf("claim: %v", err)
	}
	if _, err := store.HandOff(in.ID, "s-1"); err != nil {
		t.Fatal(err)
	}
	h = typeChat(t, h, " fixed")
	h, _ = pressChat(t, h, "enter")
	if v := h.remoteChatView; v.editingID != "" || v.input.Value() != "first fixed" {
		t.Fatalf("after the lost edit: editing %q, composer %q", v.editingID, v.input.Value())
	}
	h, _ = pressChat(t, h, "enter")
	intents, _ := store.List()
	if len(intents) != 2 || intents[1].Text != "first fixed" {
		t.Fatalf("the corrected text was not queued as a new message: %+v", intents)
	}
	if got := h.remoteChatView.input.Value(); got != "my draft" {
		t.Fatalf("draft after sending = %q, want %q", got, "my draft")
	}
}

// The close key closes from the composer too (the textarea binds alt+c).
func TestRemoteChat_CloseKeyFromComposer(t *testing.T) {
	h, _ := buildRemoteChatHome(t, &chatFakeRemote{block: true})
	h, _ = pressChat(t, h, "alt+c")
	h = typeChat(t, h, "hello world")
	h, _ = pressChat(t, h, "alt+c")
	if h.remoteChatView.IsVisible() {
		t.Fatal("alt+c in the composer did not close the chat")
	}
	if d, err := chatStore(t, h, "run-1").Draft(); err != nil || d != "hello world" {
		t.Fatalf("draft = %q, %v", d, err)
	}
}

// The I insert mode types into the remote pane too: the chat waits.
func TestRemoteChat_PausedInInsertMode(t *testing.T) {
	h, _ := buildRemoteChatHome(t, &chatFakeRemote{block: true})
	writeXDGTestConfig(t, homeDirFromEnv(t), "[remotes.dev]\nhost = \"alice@dev.example\"\nprofile = \"work\"\n")
	h, _ = pressChat(t, h, "alt+c", "esc")
	if _, err := chatStore(t, h, "run-1").Add("later"); err != nil {
		t.Fatal(err)
	}
	h, _ = pressChat(t, h, "alt+c")
	h, _ = pressChat(t, h, "esc")
	e := chatEngine(t, h)
	h.insertOpenKeySender = func(insertTargetRef) (insertKeySender, error) {
		return &fakeInsertKeySender{}, nil
	}
	if !h.SelectRemoteSession("dev", "run-1") || !h.enterInsertMode() {
		t.Fatal("precondition: insert mode on run-1")
	}
	if !e.Status().Paused {
		t.Fatal("the chat engine is not paused in insert mode on its session")
	}
	h.exitInsertMode()
	if e.Status().Paused {
		t.Fatal("the chat engine stayed paused after insert mode")
	}
}
