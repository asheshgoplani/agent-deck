package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

// The voice home cache belongs to the deck: with AGENT_DECK_HOME set it is
// kept under that home, so two decks with the same profile name and voice
// settings never read each other's cached home session. Without it the
// path is the user cache dir as before.
func TestVoiceHomeCachePath_FollowsAgentDeckHome(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	unsetHome(t)
	userCache, err := os.UserCacheDir()
	if err != nil {
		t.Skipf("no user cache dir: %v", err)
	}
	if got, want := voiceHomeCachePath("work"), filepath.Join(userCache, "agent-deck", "voice-home-work.json"); got != want {
		t.Errorf("unset: path = %q, want %q", got, want)
	}

	homeA, homeB := t.TempDir(), t.TempDir()
	t.Setenv(agentpaths.HomeEnv, homeA)
	gotA := voiceHomeCachePath("work")
	if !strings.HasPrefix(gotA, homeA+string(filepath.Separator)) {
		t.Errorf("override: path = %q, want it under %q", gotA, homeA)
	}
	t.Setenv(agentpaths.HomeEnv, homeB)
	gotB := voiceHomeCachePath("work")
	if !strings.HasPrefix(gotB, homeB+string(filepath.Separator)) {
		t.Errorf("override: path = %q, want it under %q", gotB, homeB)
	}
	if gotA == gotB {
		t.Errorf("two homes share the voice home cache %q", gotA)
	}
}
