package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/agentpaths"
)

// TestHomeOverride_CommandKeepsHomeMode: the home's mode is the user's
// choice and the home check already judged it (0750 has no group write, so
// it passes). A command must not tighten it the way it tightens the default
// deck's state roots.
func TestHomeOverride_CommandKeepsHomeMode(t *testing.T) {
	home := filepath.Join(t.TempDir(), "workspace")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(home, 0o750); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, status := runAgentDeckEnv(t, t.TempDir(), "", []string{agentpaths.HomeEnv + "=" + home}, "uninstall", "--dry-run")
	if status != 0 {
		t.Fatalf("uninstall --dry-run returned %d\nstdout:\n%s\nstderr:\n%s", status, stdout, stderr)
	}
	info, err := os.Stat(home)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o750 {
		t.Errorf("uninstall --dry-run changed the %s mode from 0750 to %04o\nstderr:\n%s", agentpaths.HomeEnv, got, stderr)
	}
}

// TestHomeOverride_HumanOutputNeverPrintsRawControlCharacters: a home with
// a newline in its name must never reach the terminal raw, whether the
// command prints paths under it (--help, doctor) or refuses the home.
func TestHomeOverride_HumanOutputNeverPrintsRawControlCharacters(t *testing.T) {
	home := filepath.Join(t.TempDir(), "deck\nsecond-line")
	for _, command := range []string{"--help", "doctor"} {
		t.Run(command, func(t *testing.T) {
			stdout, stderr, _ := runAgentDeckEnv(t, t.TempDir(), "", []string{agentpaths.HomeEnv + "=" + home}, command)
			if strings.Contains(stdout, home) || strings.Contains(stderr, home) {
				t.Errorf("output holds the raw home path with its newline\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
			}
		})
	}
}

// TestUninstallHomeOverride_NamesDefaultDeckLeftInPlace: uninstall under an
// override removes the shared binary and tmux block but none of the default
// deck's dirs. It must say so, naming them, instead of a bare "Uninstall
// complete!".
func TestUninstallHomeOverride_NamesDefaultDeckLeftInPlace(t *testing.T) {
	deckHome, _, _ := setupUninstallHomeOverride(t)
	home := os.Getenv("HOME")
	defaultConfig := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "agent-deck")
	defaultLegacy := filepath.Join(home, ".agent-deck")
	mustWrite(t, filepath.Join(defaultConfig, "config.toml"), "[tmux]\n")
	mustWrite(t, filepath.Join(defaultLegacy, "profiles", "default", "state.db"), "state")

	for _, args := range [][]string{{"--dry-run", "--keep-tmux-config"}, {"-y", "--keep-tmux-config"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			out := captureStdoutForTask6(t, func() {
				handleUninstall(args)
			})
			if !strings.Contains(out, "run uninstall without "+agentpaths.HomeEnv+" to remove them") {
				t.Errorf("uninstall does not say the default deck was not touched:\n%s", out)
			}
			for _, p := range []string{defaultConfig, defaultLegacy} {
				if !strings.Contains(out, p+"\n") {
					t.Errorf("uninstall does not name the default deck's %s:\n%s", p, out)
				}
				if _, err := os.Stat(p); err != nil {
					t.Errorf("uninstall removed the default deck's %s: %v", p, err)
				}
			}
			if strings.Contains(out, filepath.Join(os.Getenv("XDG_DATA_HOME"), "agent-deck")) {
				t.Errorf("uninstall names a default-deck dir that does not exist:\n%s", out)
			}
			assertHomeUntouched(t, out, deckHome)
		})
	}
}

// The watchdog (scripts/watchdog/watchdog.py) keeps its files in
// $AGENT_DECK_HOME/watchdog, so uninstall must list it as agent-deck's.
func TestUninstallHomeOverride_RecognizesWatchdogDir(t *testing.T) {
	if !isUninstallHomeArtifact("watchdog") {
		t.Error(`isUninstallHomeArtifact("watchdog") = false, want true`)
	}
}
