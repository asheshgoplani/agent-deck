package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDoctorNamesSandboxesWithOldSeedMount(t *testing.T) {
	home, bin := t.TempDir(), t.TempDir()
	script := `#!/bin/sh
case "$1" in
ps) printf 'agent-deck-old-1\nagent-deck-new-2\n' ;;
inspect) printf '/agent-deck-old-1\t/h/.claude/sandbox\t/h/.claude/sandbox/.home-seeds/.claude.json\n/agent-deck-new-2\t/h/.claude/sandbox\t/h/data/sandbox-seeds/agent-deck-new-2/.claude.json\n' ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	stdout, stderr, code := runAgentDeck(t, home, "doctor")
	if code != 0 {
		t.Fatalf("exit %d: %s %s", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "WARNING sandbox: container agent-deck-old-1 ") || strings.Contains(stdout, "agent-deck-new-2") {
		t.Fatalf("want only the old container named: %s", stdout)
	}
}
