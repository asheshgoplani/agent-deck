package tmux

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

// Stored pane frames are scoped to the deck: with AGENT_DECK_HOME set the
// frame directory below the runtime dir names the home's digest, so decks
// that capture panes of a socket with the same name never share frames.
// Without the override it is the same directory as before.
func TestPaneFrameDirUnder_ScopedPerHome(t *testing.T) {
	rt := t.TempDir()
	if err := os.Chmod(rt, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(agentpaths.HomeEnv, "")
	_ = os.Unsetenv(agentpaths.HomeEnv)
	plain := filepath.Join(rt, "agent-deck", "pane-frames")
	if got := paneFrameDirUnder(rt); got != plain {
		t.Fatalf("unset: got %q, want %q", got, plain)
	}
	t.Setenv(agentpaths.HomeEnv, "relative/deck")
	if got := paneFrameDirUnder(rt); got != plain {
		t.Fatalf("relative (inactive) home: got %q, want %q", got, plain)
	}

	homeA, homeB := "/tmp/decks/a", "/tmp/decks/b"
	t.Setenv(agentpaths.HomeEnv, homeA)
	dirA := paneFrameDirUnder(rt)
	t.Setenv(agentpaths.HomeEnv, homeB)
	dirB := paneFrameDirUnder(rt)
	for home, dir := range map[string]string{homeA: dirA, homeB: dirB} {
		if dir == "" || dir == plain {
			t.Errorf("home %s: frame dir %q is not scoped", home, dir)
		}
		if !strings.Contains(filepath.Base(dir), agentpaths.HomeDigest(home)) {
			t.Errorf("home %s: frame dir %q lacks the home digest", home, dir)
		}
		if filepath.Dir(dir) != filepath.Join(rt, "agent-deck") {
			t.Errorf("home %s: frame dir %q not below the private agent-deck runtime dir", home, dir)
		}
	}
	if dirA == dirB {
		t.Errorf("two homes share frame dir %q", dirA)
	}
}
