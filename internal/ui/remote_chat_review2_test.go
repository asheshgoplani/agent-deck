package ui

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/remotechat"
)

// Stage 4 review round 1, Fable findings (#3404).

// An old remote does not take the composer away: typing goes on (a q is
// text, not "close"), a queued message stays cancellable, and Enter on an
// empty composer opens Terminal.
func TestRemoteChat_OldRemoteKeepsComposerAndList(t *testing.T) {
	h, _ := buildRemoteChatHome(t, &chatFakeRemote{tlErr: remotechat.ErrUnsupported})
	h, _ = pressChat(t, h, "alt+c")
	h = typeChat(t, h, "quick")
	waitChat(t, "the unsupported status", func() bool { return chatEngine(t, h).Status().Unsupported })
	_ = h.remoteChatView.HandleTick(remoteChatTickMsg{gen: h.remoteChatView.tickGen})
	h = typeChat(t, h, " question")
	if !h.remoteChatView.IsVisible() || h.remoteChatView.input.Value() != "quick question" {
		t.Fatalf("typing after the old-remote status: visible %v, composer %q", h.remoteChatView.IsVisible(), h.remoteChatView.input.Value())
	}
	if view := stripAnsi(h.View()); !strings.Contains(view, "too old") {
		t.Fatalf("no old-remote banner:\n%s", view)
	}
	h, _ = pressChat(t, h, "enter")
	store := chatStore(t, h, "run-1")
	if intents, _ := store.List(); len(intents) != 1 {
		t.Fatalf("Enter with text did not queue it: %+v", intents)
	}
	// The engine tries it and the old remote refuses at the probe: it is
	// back to unsent (cancellable) at once.
	waitChat(t, "the refused send", func() bool {
		in, _ := store.List()
		return len(in) == 1 && in[0].State == remotechat.StateLocalUnsent && chatEngine(t, h).Status().Pending == 1
	})
	chatEngine(t, h).SetPaused(true) // no further try races the key below
	waitChat(t, "unsent while paused", func() bool {
		in, _ := store.List()
		return len(in) == 1 && in[0].State == remotechat.StateLocalUnsent
	})
	h, _ = pressChat(t, h, "tab", "x")
	if intents, _ := store.List(); len(intents) != 0 {
		t.Fatalf("the queued message could not be cancelled: %+v", intents)
	}
}

// The frame never grows past the screen, with an error and a notice
// showing in a long chat, in list mode with messages above and below.
func TestRemoteChat_FrameFitsHeight(t *testing.T) {
	h, _ := buildRemoteChatHome(t, &chatFakeRemote{block: true})
	store := chatStore(t, h, "run-1")
	var rows []json.RawMessage
	for i := 0; i < 200; i++ {
		rows = append(rows, json.RawMessage(fmt.Sprintf(`{"id":"r%d","kind":"assistant","ts":"2026-12-09T10:00:%02dZ","body":"line one\nline two"}`, i, i%60)))
	}
	if err := store.Apply(remotechat.Page{Turns: rows, Cursor: "c1", Reset: true}); err != nil {
		t.Fatal(err)
	}
	h, _ = pressChat(t, h, "alt+c")
	chatEngine(t, h).SetPaused(true)
	for i := 0; i < 3; i++ {
		h = typeChat(t, h, fmt.Sprintf("m%d", i))
		h, _ = pressChat(t, h, "enter")
	}
	v := h.remoteChatView
	for _, height := range []int{24, 30, 40} {
		v.SetSize(100, height)
		v.reload()
		v.status.Err = "ssh: connection refused"
		v.notice = "something happened"
		v.listMode, v.sel = true, len(v.messages)-2
		if n := len(strings.Split(strings.TrimRight(v.View(), "\n"), "\n")); n > height {
			t.Errorf("height %d: the frame has %d lines", height, n)
		}
	}
}

// After shutdown collected the engines, opening a chat starts none.
func TestRemoteChat_NoEngineAfterShutdown(t *testing.T) {
	h, _ := buildRemoteChatHome(t, &chatFakeRemote{block: true})
	h.closeRemoteChats()
	h, _ = pressChat(t, h, "alt+c")
	if n := chatEngineCount(h); n != 0 {
		t.Fatalf("%d engines started after shutdown", n)
	}
}
