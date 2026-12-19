package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func launchColorEnv(t *testing.T) []string {
	t.Helper()
	if testing.Short() {
		t.Skip("subprocess CLI test skipped in short mode")
	}
	// Capture what a hook can read while the first new-session is still
	// in progress, before launch can save any post-start updates.
	bin := t.TempDir()
	const fakeTmux = `#!/bin/sh
case " $* " in
  *" has-session "*) exit 1 ;;
  *" new-session "*) "$DECK_BIN" list --json > "$HOME/at-start.json" ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(fakeTmux), 0o755); err != nil {
		t.Fatal(err)
	}
	return []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"), "DECK_BIN=" + channelsCLIBinary(t)}
}

func TestLaunchColorAtFirstStart(t *testing.T) {
	env := launchColorEnv(t)
	for _, color := range []string{" #2f86D6 ", "203"} {
		home := t.TempDir()
		out, stderr, code := runAgentDeckEnv(t, home, "", env, "launch", t.TempDir(), "-c", "shell", "--no-wait", "--color", color)
		if code != 0 {
			t.Fatalf("launch --color %q: exit %d: %s%s", color, code, out, stderr)
		}
		snapshot, err := os.ReadFile(filepath.Join(home, "at-start.json"))
		if err != nil {
			t.Fatal(err)
		}
		for when, data := range map[string]string{"at start": string(snapshot), "after launch": readSessionsJSON(t, home)} {
			var rows []struct{ Color string }
			if err := json.Unmarshal([]byte(data), &rows); err != nil || len(rows) != 1 || rows[0].Color != strings.TrimSpace(color) {
				t.Fatalf("%s: want one session with color %q, got %s (decode error: %v)", when, strings.TrimSpace(color), data, err)
			}
		}
	}
}

func TestLaunchColorRejectsInvalidBeforeCreation(t *testing.T) {
	home := t.TempDir()
	project := filepath.Join(home, "project")
	out, stderr, code := runAgentDeckEnv(t, home, "", launchColorEnv(t), "launch", project, "--create-dir", "--json", "--color", "#bad")
	if code == 0 || !strings.Contains(out+stderr, "invalid color") {
		t.Fatalf("expected invalid color error, got exit %d: %s%s", code, out, stderr)
	}
	if _, err := os.Stat(project); !os.IsNotExist(err) {
		t.Fatalf("invalid color must not create the project directory: %v", err)
	}
}
