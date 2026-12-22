package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// TestSessionSendGuardedDraft_RefusesNonComposerTool verifies that
// `session send --draft --require-input-prompt` refuses a plain shell session
// immediately with exit 2 and types nothing into its pane.
func TestSessionSendGuardedDraft_RefusesNonComposerTool(t *testing.T) {
	home := t.TempDir()
	binDir := t.TempDir()
	tmuxLog := filepath.Join(t.TempDir(), "tmux.log")
	tmuxScript := "#!/bin/sh\n" +
		"printf '%s\\n' \"$*\" >> \"$TEST_TMUX_LOG\"\n" +
		"case \"$*\" in\n" +
		"  *has-session*) exit 0 ;;\n" +
		"  *display-message*) printf '%%1\\n'; exit 0 ;;\n" +
		"  *capture-pane*) printf '$ \\n'; exit 0 ;;\n" +
		"esac\n" +
		"exit 0\n"
	if err := os.WriteFile(filepath.Join(binDir, "tmux"), []byte(tmuxScript), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_TMUX_LOG", tmuxLog)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("AGENTDECK_PROFILE", "default")
	session.ClearUserConfigCache()
	t.Cleanup(session.ClearUserConfigCache)

	st, err := session.NewStorageWithProfile("default")
	if err != nil {
		t.Fatal(err)
	}
	inst := session.NewInstanceWithTool("plain-shell", home, "shell")
	if err := st.SaveWithGroups([]*session.Instance{inst}, nil); err != nil {
		t.Fatal(err)
	}

	stdout, stderr, code := runAgentDeck(t, home, "session", "send", "--draft", "--require-input-prompt", "--json", "--", inst.ID, "echo pwned\n")
	if code != 2 {
		t.Fatalf("exit code = %d, want 2; stdout=%q stderr=%q", code, stdout, stderr)
	}
	combined := stdout + stderr
	if !strings.Contains(combined, "no verified draft composer") {
		t.Fatalf("expected refusal explaining no verified draft composer, got: %q", combined)
	}
	if data, err := os.ReadFile(tmuxLog); err == nil {
		for _, bad := range []string{"send-keys", "load-buffer", "paste-buffer"} {
			if strings.Contains(string(data), bad) {
				t.Fatalf("guarded --draft wrote %q to a shell pane:\n%s", bad, data)
			}
		}
	}
}
