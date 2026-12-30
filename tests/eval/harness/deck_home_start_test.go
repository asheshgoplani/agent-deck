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
		{"shared hook removal", "deck", []string{"hooks", "uninstall"}, "not supported with AGENT_DECK_HOME yet"},
		{"shared hook setup", "deck", []string{"add", "--install-codex-hooks", "--help"}, "not supported with AGENT_DECK_HOME yet"},
		{"socket alias", "deck", []string{"add", "-socket-name=outside"}, "not supported with AGENT_DECK_HOME yet"},
		{"unknown flag", "deck", []string{"--bogus"}, "unknown"},
		{"group update", "deck", []string{"-g", "example", "update", "--help"}, "not supported with AGENT_DECK_HOME yet"},
		{"update", "deck", []string{"update", "--help"}, "not supported with AGENT_DECK_HOME yet"},
		{"sandbox", "deck", []string{"add", "--sandbox", "--help"}, "not supported with AGENT_DECK_HOME yet"},
		{"ssh", "deck", []string{"add", "--ssh=example", "--help"}, "not supported with AGENT_DECK_HOME yet"},
		{"unknown", "deck", []string{"nonexistent-command"}, "unknown command"},
		{"relative", "relative", []string{"status", "--json"}, "absolute"},
		{"relative help", "relative", []string{"agents", "--help"}, "absolute"},
		{"nested", "missing/deck", []string{"status", "--json"}, "AGENT_DECK_HOME"},
		{"overlap", ".agent-deck", []string{"status", "--json"}, "AGENT_DECK_HOME"},
		{"preview", "deck", []string{"uninstall", "--dry-run"}, "not supported with AGENT_DECK_HOME yet"},
		{"migration", "deck", []string{"migrate-paths", "--dry-run"}, "not supported with AGENT_DECK_HOME yet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			root := filepath.Join(home, tc.root)
			if tc.root == "relative" {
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
	for _, arg := range []string{"help", "--help", "version", "--version", "status --help", "-help", "--h", "status -help", "session list --help", "status --json --h"} {
		home := t.TempDir()
		cmd := exec.CommandContext(t.Context(), bin, strings.Fields(arg)...)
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

func TestSeparateDeckUnsupportedConfig(t *testing.T) {
	bin, err := buildAgentDeck()
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{"[tmux]\nlaunch_as='service'", "[tmux]\nsocket_name='test'", "[instances]\ndashboard_in_tmux=true", ""} {
		home := t.TempDir()
		root := filepath.Join(home, "deck")
		if err := os.Mkdir(root, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "config.toml"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), bin, "status", "--json")
		cmd.Dir = home
		cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "AGENT_DECK_HOME=" + root, "AGENTDECK_SKIP_UPDATE_CHECK=1"}
		if data == "" {
			cmd.Env = append(cmd.Env, "AGENT_DECK_DASHBOARD_HOSTED=1")
		}
		if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "not supported with AGENT_DECK_HOME yet") {
			t.Errorf("%q: %v %.140s", data, err, out)
		}
		if files, err := os.ReadDir(root); err != nil || len(files) != 1 {
			t.Errorf("%q changed deck: %v %v", data, files, err)
		}
	}
}

func TestSeparateDeckRemotes(t *testing.T) {
	bin, err := buildAgentDeck()
	if err != nil {
		t.Fatal(err)
	}
	home, root := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "config.toml"), []byte("[remotes.example]\nhost='user@example.invalid'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "ssh"), []byte("#!/bin/sh\necho called > \"$HOME/calls\"\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"triggers", "--host", "all"}, {"session", "move", "missing", "--from-remote", "example"}, {"needs-me"}} {
		cmd := exec.CommandContext(t.Context(), bin, args...)
		cmd.Dir = home
		cmd.Env = []string{"HOME=" + home, "PATH=" + home, "AGENT_DECK_HOME=" + root, "AGENTDECK_SKIP_UPDATE_CHECK=1"}
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "not supported with AGENT_DECK_HOME yet") {
			t.Errorf("missing refusal %v: %.150s", args, out)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "calls")); !os.IsNotExist(err) {
		t.Error("ssh was called")
	}
}

func TestSeparateDeckRemoteCommands(t *testing.T) {
	bin, err := buildAgentDeck()
	if err != nil {
		t.Fatal(err)
	}
	commands := []string{
		"remote", "remote example list", "remote-agent", "connect example", "needs-me", "agents",
		"agents --no-remote --no-remote=false", "agents -no-remote -no-remote=0", "agents -- --no-remote",
		"triggers --host all", "triggers -host=example", "voice relay --to example", "voice mirror-in",
		"secret push example host", "secrets push example host", "recall pull example", "recall import --host example",
		"recall search x --all-remotes", "recall search x -remote=example", "session focus --remote example web",
		"add --ssh example", "add -remote-path /tmp", "launch --ssh=example", "events publish --from-remote",
		"provider connect example", "provider disconnect example", "provider test example",
		"launch --provider example .", "launch -provider=example .", "add --sandbox-image example",
	}
	for _, verb := range strings.Fields("add destroy remove rm pause resume list ls sessions drain attach rename update exec clear-chat-cache") {
		commands = append(commands, "remote "+verb+" example")
	}
	for _, verb := range []string{"move", "mv"} {
		for _, flag := range []string{"--from-remote", "--to-remote", "-from-remote", "-to-remote"} {
			commands = append(commands, "session "+verb+" web "+flag+"=example")
		}
	}
	for _, line := range commands {
		t.Run(line, func(t *testing.T) {
			home := t.TempDir()
			root := filepath.Join(home, "new")
			cmd := exec.CommandContext(t.Context(), bin, strings.Fields(line)...)
			cmd.Dir = home
			cmd.Env = []string{"HOME=" + home, "PATH=" + home, "AGENT_DECK_HOME=" + root, "AGENTDECK_SKIP_UPDATE_CHECK=1"}
			out, err := cmd.CombinedOutput()
			files, statErr := os.ReadDir(home)
			if err == nil || !strings.Contains(string(out), "not supported with AGENT_DECK_HOME yet") || statErr != nil || len(files) != 0 {
				t.Errorf("want early refusal without writes, got %v %.140s, entries %d", err, out, len(files))
			}
		})
	}
}

func TestSeparateDeckLocalAgents(t *testing.T) {
	bin, err := buildAgentDeck()
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range []string{"--json --no-remote", "--no-remote=true", "-no-remote=1", "--help"} {
		home := t.TempDir()
		// Keep SSH off PATH while providing the required tmux version probe.
		if err := os.WriteFile(filepath.Join(home, "tmux"), []byte("#!/bin/sh\n[ \"$1\" = -V ] || exit 1\necho tmux 3.2\n"), 0700); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), bin, append([]string{"agents"}, strings.Fields(args)...)...)
		cmd.Dir = home
		cmd.Env = []string{"HOME=" + home, "PATH=" + home, "AGENT_DECK_HOME=" + filepath.Join(home, "new"), "AGENTDECK_SKIP_UPDATE_CHECK=1"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: %v %.140s", args, err, out)
		}
	}
}
