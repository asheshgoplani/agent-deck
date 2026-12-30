package harness

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSeparateDeckTmuxVersion(t *testing.T) {
	bin, err := buildAgentDeck()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		version        string
		configured, ok bool
	}{
		{"master", false, true}, {"openbsd-7.6", false, false}, {"3.1", false, false}, {"3.2", false, true}, {"next-3.4", false, true}, {"", false, false}, {"unknown", false, false}, {"3.1c", true, false}, {"3.2", true, true},
	} {
		t.Run(fmt.Sprintf("%s/configured=%t", tc.version, tc.configured), func(t *testing.T) {
			home := t.TempDir()
			deck := filepath.Join(home, "deck")
			fake := func(name, version string) string {
				p := filepath.Join(home, name)
				body := "#!/bin/sh\n[ \"$1\" = -V ] || exit 1\necho 'tmux " + version + "'\n"
				if version == "" {
					body = "#!/bin/sh\nexit 1\n"
				}
				if err := os.WriteFile(p, []byte(body), 0700); err != nil {
					t.Fatal(err)
				}
				return p
			}
			if tc.configured {
				fake("tmux", "3.1")
				if !tc.ok {
					fake("tmux", "3.4")
				}
				if err := os.Mkdir(deck, 0700); err != nil {
					t.Fatal(err)
				}
				// Exercise the same aliasing as a macOS temporary directory.
				alias := filepath.Join(home, "linked")
				if err := os.Symlink(deck, alias); err != nil {
					t.Fatal(err)
				}
				deck = alias
				resolved, err := filepath.EvalSymlinks(deck)
				if err != nil {
					t.Fatal(err)
				}
				sum := sha256.Sum256([]byte(resolved))
				cfg := fmt.Sprintf("[tmux.binaries]\n%q = %q\n", "ad-"+base64.RawURLEncoding.EncodeToString(sum[:24]), fake("selected", tc.version))
				if err := os.WriteFile(filepath.Join(deck, "config.toml"), []byte(cfg), 0600); err != nil {
					t.Fatal(err)
				}
			} else {
				fake("tmux", tc.version)
			}
			cmd := exec.CommandContext(t.Context(), bin, "session", "start", "missing")
			cmd.Dir = home
			cmd.Env = []string{"HOME=" + home, "PATH=" + home + ":" + os.Getenv("PATH"), "AGENT_DECK_HOME=" + deck, "AGENTDECK_SKIP_UPDATE_CHECK=1"}
			out, err := cmd.CombinedOutput()
			if tc.ok {
				if err == nil || !strings.Contains(string(out), "missing") {
					t.Fatalf("%v: %.200s", err, out)
				}
				return
			}
			if err == nil || !strings.Contains(string(out), "3.2") || !strings.Contains(string(out), tc.version) {
				t.Errorf("want version refusal, got %v %.200s", err, out)
			}
			if tc.configured {
				if entries, _ := os.ReadDir(deck); len(entries) != 1 {
					t.Errorf("refusal changed deck: %v", entries)
				}
			} else if _, err := os.Stat(deck); !os.IsNotExist(err) {
				t.Error("refusal created deck")
			}
		})
	}
}

func TestSeparateDeckFlagValues(t *testing.T) {
	bin, err := buildAgentDeck()
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"add", "-t", "--host", "--help"},
		{"launch", "--message", "--host=web", "--help"},
		{"launch", "-m", "--sandbox", "--help"},
		{"session", "fork", "--title", "--ssh", "--help"},
		{"session", "start", "-m", "--remote", "--help"},
	} {
		home := t.TempDir()
		cmd := exec.CommandContext(t.Context(), bin, args...)
		cmd.Dir = home
		cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "AGENT_DECK_HOME=" + filepath.Join(home, "deck"), "AGENTDECK_SKIP_UPDATE_CHECK=1"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%q %v %.180s", args, err, out)
		}
	}
}

func TestSeparateDeckNoPane(t *testing.T) {
	bin, err := buildAgentDeck()
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"status", "--json"}, {"list", "--json"}, {"session", "output", "missing"}, {"session", "stop", "missing"}, {"hook-handler"}, {"session", "handoff", "missing"}, {"session", "switch", "missing", "--no-start"}, {"session", "move", "missing", "--no-restart"}, {"add", "."}, {"add", "--attach=false", "."}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			home := t.TempDir()
			if err := os.WriteFile(filepath.Join(home, "tmux"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), bin, args...)
			cmd.Dir = home
			cmd.Env = []string{"HOME=" + home, "PATH=" + home + ":" + os.Getenv("PATH"), "AGENT_DECK_HOME=" + filepath.Join(home, "deck"), "AGENTDECK_SKIP_UPDATE_CHECK=1"}
			out, err := cmd.CombinedOutput()
			if strings.Contains(string(out), "requires tmux") || (err != nil && (args[0] == "status" || args[0] == "list" || args[0] == "add")) {
				t.Errorf("%v %.200s", err, out)
			}
		})
	}
}

func TestSeparateDeckPaneCommands(t *testing.T) {
	bin, err := buildAgentDeck()
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{nil, {"launch", "."}, {"try", "."}, {"add", ".", "--attach"}, {"session", "restart", "missing"}, {"session", "fork", "missing"}, {"session", "switch-account", "missing", "other"}, {"mcp", "attach", "missing", "--restart"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			home := t.TempDir()
			deck := filepath.Join(home, "deck")
			if err := os.WriteFile(filepath.Join(home, "tmux"), []byte("#!/bin/sh\necho 'tmux 3.1'\n"), 0700); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), bin, args...)
			cmd.Dir = home
			cmd.Env = []string{"HOME=" + home, "PATH=" + home + ":" + os.Getenv("PATH"), "AGENT_DECK_HOME=" + deck, "AGENTDECK_SKIP_UPDATE_CHECK=1"}
			if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "requires tmux 3.2") {
				t.Errorf("%v %.200s", err, out)
			}
			if _, err := os.Stat(deck); !os.IsNotExist(err) {
				t.Error("refusal created deck")
			}
		})
	}
}
