package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

// A pane must resolve the same AGENT_DECK_HOME as the deck that made it: the
// agent's hooks run `agent-deck hook-handler` in that pane, and a handler that
// fell back to ~/.agent-deck would write its status to the other deck. The
// tmux server here is started WITHOUT the variable first (the shared default
// socket, or a deck restarted with a new home), so the pane cannot get it by
// inheriting the server's environment.
func TestAgentDeckHome_PaneGetsTheHomeFromAServerStartedWithoutIt(t *testing.T) {
	skipIfNoTmuxBinary(t)
	t.Setenv(agentpaths.HomeEnv, "")
	writeToolsEnvConfig(t, "[launch]\ninject_identity = false\n")

	// Bring the isolated tmux server up while the variable is unset.
	first := NewInstanceWithTool("server without home", t.TempDir(), "shell")
	t.Cleanup(func() { _ = first.Kill() })
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}

	deck := filepath.Join(t.TempDir(), "deck")
	out := filepath.Join(t.TempDir(), "env.out")
	script := filepath.Join(t.TempDir(), "envprobe")
	body := "#!/bin/sh\nenv | grep '^AGENT_DECK_HOME=' >> '" + out + "'\necho '---' >> '" + out + "'\nexec sleep 600\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(agentpaths.HomeEnv, deck)
	if err := os.MkdirAll(deck, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deck, "config.toml"),
		[]byte("[launch]\ninject_identity = false\n\n[tools.envprobe]\ncommand = \""+script+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ClearUserConfigCache()
	t.Cleanup(ClearUserConfigCache)
	if GetToolDef("envprobe") == nil {
		t.Fatal("[tools.envprobe] not loaded from AGENT_DECK_HOME")
	}

	inst := NewInstanceWithTool("home probe", t.TempDir(), "envprobe")
	inst.Command = script
	t.Cleanup(func() { _ = inst.Kill() })
	if err := inst.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(15 * time.Second)
	for {
		data, _ := os.ReadFile(out)
		if strings.Contains(string(data), "---\n") {
			if !strings.Contains(string(data), "AGENT_DECK_HOME="+deck+"\n") {
				t.Fatalf("pane env lacks AGENT_DECK_HOME=%s; got:\n%s", deck, data)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the probe never ran; got:\n%s", data)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
