package harness

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSeparateDeckStartup(t *testing.T) {
	bin, err := buildAgentDeck()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, root string
		args       []string
		want       string
	}{
		{"socket alias", "deck", []string{"add", "-socket-name=outside"}, "not supported with AGENT_DECK_HOME yet"},
		{"unknown", "deck", []string{"nonexistent-command"}, "unknown command"},
		{"relative", "relative", []string{"status", "--json"}, "absolute"},
		{"nested", "missing/deck", []string{"status", "--json"}, "AGENT_DECK_HOME"},
		{"overlap", ".agent-deck", []string{"status", "--json"}, "AGENT_DECK_HOME"},
		{"preview", "deck", []string{"uninstall", "--dry-run"}, "not supported with AGENT_DECK_HOME yet"},
		{"migration", "deck", []string{"migrate-paths", "--dry-run"}, "not supported with AGENT_DECK_HOME yet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			root := filepath.Join(home, tc.root)
			if tc.name == "relative" {
				root = tc.root
			}
			cmd := exec.CommandContext(t.Context(), bin, tc.args...)
			cmd.Dir = home
			cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "AGENT_DECK_HOME=" + root, "AGENTDECK_SKIP_UPDATE_CHECK=1"}
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), tc.want) {
				t.Errorf("want refusal containing %q, got %v %.240s", tc.want, err, out)
			}
			if files, err := os.ReadDir(home); err != nil || len(files) != 0 {
				t.Errorf("refusal changed home: %v %v", files, err)
			}
		})
	}
}

func TestSeparateDeckStatusIsolated(t *testing.T) {
	bin, err := buildAgentDeck()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	deck := filepath.Join(home, "other")
	cmd := exec.CommandContext(t.Context(), bin, "status", "--json")
	cmd.Dir = home
	cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "AGENT_DECK_HOME=" + deck, "AGENTDECK_SKIP_UPDATE_CHECK=1"}
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "total") {
		t.Fatalf("status: %v %.240s", err, out)
	}
	if info, err := os.Stat(deck); err != nil || info.Mode().Perm() != 0700 {
		t.Fatal("normal start must create a private directory")
	}
	for _, dir := range []string{".agent-deck", ".config/agent-deck", ".cache/agent-deck", ".local/share/agent-deck"} {
		if _, err := os.Lstat(filepath.Join(home, dir)); !os.IsNotExist(err) {
			t.Errorf("created ordinary path %s", dir)
		}
	}
}

func TestSeparateDeckInformation(t *testing.T) {
	bin, err := buildAgentDeck()
	if err != nil {
		t.Fatal(err)
	}
	for _, arg := range []string{"help", "--help", "version", "--version"} {
		home := t.TempDir()
		cmd := exec.CommandContext(t.Context(), bin, arg)
		cmd.Dir = home
		cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "AGENT_DECK_HOME=" + filepath.Join(home, "absent"), "AGENTDECK_SKIP_UPDATE_CHECK=1"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: %v %.140s", arg, err, out)
		}
		if files, err := os.ReadDir(home); err != nil || len(files) != 0 {
			t.Errorf("%s changed home: %v %v", arg, files, err)
		}
	}
}
