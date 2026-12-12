package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAntigravityCLIAccountSource(t *testing.T) {
	t.Setenv("AGENT_DECK_HOME", "")
	withTempHomeAndConfig(t, `
[profiles.work.claude]
config_dir = "~/.claude-work"
[profiles.second.antigravity]
data_dir = "~/second"
`)
	t.Setenv("AGENTDECK_ACCOUNT", "work")
	if got, err := resolveCLIAccountSlot("", "antigravity", "agy", false); err != nil || got != "" {
		t.Errorf("inherited Claude-only slot: got %q, %v, want no slot", got, err)
	}
	if _, err := resolveCLIAccountSlot("work", "antigravity", "agy", false); err == nil || !strings.Contains(err.Error(), "Antigravity data_dir") {
		t.Errorf("explicit --account work must require data_dir, got %v", err)
	}
	t.Setenv("AGENTDECK_ACCOUNT", "second")
	if got, err := resolveCLIAccountSlot("", "antigravity", "agy", false); err != nil || got != "second" {
		t.Errorf("inherited Antigravity slot: got %q, %v", got, err)
	}
}

func TestAntigravitySkillDataDirPrecedence(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "skills", "agent-deck", "references", "config-reference.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(raw), "## [antigravity] Section")
	section, _, _ = strings.Cut(section, "\n## ")
	for _, want := range []string{"profiles.<name>.antigravity.data_dir", "--account", "ANTIGRAVITY_DATA_DIR", "active profile", "[antigravity].data_dir", "~/.gemini/antigravity-cli"} {
		var found bool
		_, section, found = strings.Cut(section, want)
		if !found {
			t.Fatalf("Antigravity reference missing or misordered %q", want)
		}
	}
}
