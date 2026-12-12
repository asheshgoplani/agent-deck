package ui

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/remotechat"
)

// Stage 4 round-3 review follow-ups (#3404).

func loseEditRace(t *testing.T, h *Home, store *remotechat.Store) {
	t.Helper()
	in, err := store.ClaimNext("other-tui", time.Minute)
	if err != nil || in == nil {
		t.Fatalf("claim: %v", err)
	}
	if _, err := store.HandOff(in.ID, "s-"+in.ID[len(in.ID)-4:]); err != nil {
		t.Fatal(err)
	}
}

// Two lost edit races in a row keep both drafts put aside.
func TestRemoteChat_TwoLostEditsKeepTheDraft(t *testing.T) {
	h, _ := buildRemoteChatHome(t, &chatFakeRemote{block: true})
	h, _ = pressChat(t, h, "alt+c")
	chatEngine(t, h).SetPaused(true)
	store := chatStore(t, h, "run-1")
	for _, m := range []string{"one", "two"} {
		h = typeChat(t, h, m)
		h, _ = pressChat(t, h, "enter")
	}
	h = typeChat(t, h, "DRAFT")
	h, _ = pressChat(t, h, "tab", "k", "e") // edit "one"
	loseEditRace(t, h, store)
	h = typeChat(t, h, "!")
	h, _ = pressChat(t, h, "enter")    // lost: "one!" stays in the composer
	h, _ = pressChat(t, h, "tab", "e") // edit "two" (the last unsent)
	loseEditRace(t, h, store)
	h = typeChat(t, h, "?")
	h, _ = pressChat(t, h, "enter") // lost again: "two?" in the composer
	h, _ = pressChat(t, h, "enter") // send "two?"
	got := h.remoteChatView.input.Value()
	for _, want := range []string{"DRAFT", "one!"} {
		if !strings.Contains(got, want) {
			t.Fatalf("composer after both races = %q, lost %q", got, want)
		}
	}
}

// d on the held message being edited ends the edit.
func TestRemoteChat_DismissWhileEditingEndsEdit(t *testing.T) {
	h, _ := buildRemoteChatHome(t, &chatFakeRemote{block: true})
	h, _ = pressChat(t, h, "alt+c")
	chatEngine(t, h).SetPaused(true)
	store := chatStore(t, h, "run-1")
	h = typeChat(t, h, "held one")
	h, _ = pressChat(t, h, "enter")
	in, err := store.ClaimNext("other-tui", time.Minute)
	if err != nil || in == nil {
		t.Fatalf("claim: %v", err)
	}
	if _, err := store.Hold(in.ID, "other-tui", "refused"); err != nil {
		t.Fatal(err)
	}
	h.remoteChatView.reload()
	h, _ = pressChat(t, h, "tab", "e")
	if h.remoteChatView.editingID != in.ID {
		t.Fatalf("precondition: editing %q, want %q", h.remoteChatView.editingID, in.ID)
	}
	h, _ = pressChat(t, h, "tab", "d")
	if intents, _ := store.List(); len(intents) != 0 {
		t.Fatalf("precondition: not dismissed: %+v", intents)
	}
	if v := h.remoteChatView; v.editingID != "" {
		t.Fatalf("the edit of the dismissed message is still open (%q)", v.editingID)
	}
}

// Pausing a session that is already paused never resumes it in between.
func TestRemoteChat_RepauseNeverResumes(t *testing.T) {
	h, _ := buildRemoteChatHome(t, &chatFakeRemote{block: true})
	h, _ = pressChat(t, h, "alt+c")
	var mu sync.Mutex
	var calls []bool
	old := setChatEnginePaused
	setChatEnginePaused = func(e *remotechat.Engine, p bool) {
		mu.Lock()
		calls = append(calls, p)
		mu.Unlock()
		old(e, p)
	}
	t.Cleanup(func() { setChatEnginePaused = old })
	h.pauseRemoteChatForAttach("dev", "run-1")
	h.pauseRemoteChatForAttach("dev", "run-1")
	mu.Lock()
	got := append([]bool(nil), calls...)
	mu.Unlock()
	for _, p := range got {
		if !p {
			t.Fatalf("pause calls = %v: resumed between two pauses", got)
		}
	}
	h.endRemoteChatAttachPause()
	if chatEngine(t, h).Status().Paused {
		t.Fatal("still paused after the pause ended")
	}
}
