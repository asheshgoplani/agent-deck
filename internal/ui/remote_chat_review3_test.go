package ui

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// Stage 4 review round 2 (#3404).

// The draft put aside by a lost edit belongs to its chat: the next chat
// opened in the same view must not get it.
func TestRemoteChat_RestoreDraftStaysWithItsChat(t *testing.T) {
	h, _ := buildRemoteChatHome(t, &chatFakeRemote{block: true})
	h, _ = pressChat(t, h, "alt+c")
	chatEngine(t, h).SetPaused(true)
	h = typeChat(t, h, "first")
	h, _ = pressChat(t, h, "enter")
	h = typeChat(t, h, "secret for A")
	h, _ = pressChat(t, h, "tab", "e")
	storeA := chatStore(t, h, "run-1")
	in, err := storeA.ClaimNext("other-tui", time.Minute)
	if err != nil || in == nil {
		t.Fatalf("claim: %v", err)
	}
	if _, err := storeA.HandOff(in.ID, "s-1"); err != nil {
		t.Fatal(err)
	}
	h = typeChat(t, h, " fixed")
	h, _ = pressChat(t, h, "enter") // lost: the correction stays as a new message
	h, _ = pressChat(t, h, "esc")   // close chat A
	if !h.SelectRemoteSession("dev", "old-1") {
		t.Fatal("precondition: old-1")
	}
	h, _ = pressChat(t, h, "alt+c")
	if got := h.remoteChatView.input.Value(); got != "" {
		t.Fatalf("chat B opened with %q in its composer", got)
	}
	h = typeChat(t, h, "hello B")
	h, _ = pressChat(t, h, "esc")
	if d, _ := chatStore(t, h, "old-1").Draft(); d != "hello B" {
		t.Fatalf("chat B's draft = %q, want %q", d, "hello B")
	}
}

// An edit that meets a short claim (the engine is trying the message
// right now) stays open; once the message is back to unsent, Enter saves
// the edit instead of making a second message.
func TestRemoteChat_EditDuringShortClaimStaysOpen(t *testing.T) {
	h, _ := buildRemoteChatHome(t, &chatFakeRemote{block: true})
	h, _ = pressChat(t, h, "alt+c")
	chatEngine(t, h).SetPaused(true)
	h = typeChat(t, h, "first")
	h, _ = pressChat(t, h, "enter")
	h, _ = pressChat(t, h, "tab", "e")
	store := chatStore(t, h, "run-1")
	in, err := store.ClaimNext("other-tui", time.Minute)
	if err != nil || in == nil {
		t.Fatalf("claim: %v", err)
	}
	h = typeChat(t, h, " fixed")
	h, _ = pressChat(t, h, "enter")
	if h.remoteChatView.editingID == "" {
		t.Fatal("the edit was closed while the message was only claimed")
	}
	if _, err := store.Release(in.ID, "other-tui", false); err != nil {
		t.Fatal(err)
	}
	_, _ = pressChat(t, h, "enter")
	intents, _ := store.List()
	if len(intents) != 1 || intents[0].Text != "first fixed" {
		t.Fatalf("after the claim ended: %+v, want one message %q", intents, "first fixed")
	}
}

// Zero-width runes have no display width, so width cuts never bound
// them: a remote row of them must still cost little to draw.
func TestRemoteChat_BodyBoundsZeroWidthText(t *testing.T) {
	text := "a" + strings.Repeat("́", 200000) + "\n" + strings.Repeat("­", 200000)
	lines := bodyLines(text, 80)
	n := 0
	for _, l := range lines {
		n += utf8.RuneCountInString(l)
	}
	if limit := 80 * remoteChatMaxBodyLines * 4; n > limit {
		t.Fatalf("the drawn body holds %d runes, want at most %d", n, limit)
	}
}

// A close key rebound to a printable character is typed in the composer;
// outside it, it still closes the view.
func TestRemoteChat_PrintableCloseKeyIsTyped(t *testing.T) {
	h, _ := buildRemoteChatHome(t, &chatFakeRemote{block: true})
	h, _ = pressChat(t, h, "alt+c")
	h.remoteChatView.SetCloseKey("C")
	h = typeChat(t, h, "Cat")
	if !h.remoteChatView.IsVisible() || h.remoteChatView.input.Value() != "Cat" {
		t.Fatalf("visible %v, composer %q", h.remoteChatView.IsVisible(), h.remoteChatView.input.Value())
	}
	h, _ = pressChat(t, h, "tab", "C")
	if h.remoteChatView.IsVisible() {
		t.Fatal("C in the list did not close the view")
	}
}
