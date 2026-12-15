package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// setupUninstallHomeOverride builds a temp HOME + XDG sandbox (no binaries,
// no brew on PATH) plus a valid AGENT_DECK_HOME that holds a mix of
// agent-deck artifacts and files agent-deck never wrote. It returns the
// home, the artifact paths and the unrelated paths.
func setupUninstallHomeOverride(t *testing.T) (deckHome string, artifacts, unrelated []string) {
	t.Helper()
	setupTask6XDGEnv(t)

	deckHome = filepath.Join(t.TempDir(), "deck-home")
	if err := os.MkdirAll(deckHome, 0o700); err != nil {
		t.Fatalf("mkdir deck home: %v", err)
	}
	t.Setenv("AGENT_DECK_HOME", deckHome)

	mustWrite(t, filepath.Join(deckHome, "config.toml"), "[tmux]\n")
	mustWrite(t, filepath.Join(deckHome, "profiles", "default", "state.db"), "state")
	mustWrite(t, filepath.Join(deckHome, "logs", "session.log"), "log")
	mustWrite(t, filepath.Join(deckHome, "debug.log"), "debug")
	mustWrite(t, filepath.Join(deckHome, "sessions.json.bak"), "{}")
	artifacts = []string{
		filepath.Join(deckHome, "config.toml"),
		filepath.Join(deckHome, "profiles"),
		filepath.Join(deckHome, "logs"),
		filepath.Join(deckHome, "debug.log"),
		filepath.Join(deckHome, "sessions.json.bak"),
	}

	mustWrite(t, filepath.Join(deckHome, "notes.txt"), "mine")
	mustWrite(t, filepath.Join(deckHome, "my-project", "main.go"), "package main\n")
	unrelated = []string{
		filepath.Join(deckHome, "notes.txt"),
		filepath.Join(deckHome, "my-project"),
		filepath.Join(deckHome, "my-project", "main.go"),
	}
	return deckHome, artifacts, unrelated
}

// removalLines returns the "  • <label>: <path>" lines of the uninstall
// summary: what the run says it removes.
func removalLines(out string) []string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "  • ") {
			lines = append(lines, line)
		}
	}
	return lines
}

func lineNamesPath(line, path string) bool {
	return strings.HasSuffix(line, " "+path) || strings.HasSuffix(line, ": "+path)
}

// TestUninstallHomeOverride_DryRunNeverListsHomeOrUnrelatedFiles is the
// regression test for Codex finding 2: with AGENT_DECK_HOME set, the home
// itself was a removal candidate, so uninstall would RemoveAll a workspace
// that also holds the user's own files.
func TestUninstallHomeOverride_DryRunNeverListsHomeOrUnrelatedFiles(t *testing.T) {
	deckHome, artifacts, unrelated := setupUninstallHomeOverride(t)

	out := captureStdoutForTask6(t, func() {
		handleUninstall([]string{"--dry-run", "--keep-tmux-config"})
	})
	removals := removalLines(out)

	for _, line := range removals {
		if lineNamesPath(line, deckHome) {
			t.Errorf("dry run lists the AGENT_DECK_HOME itself for removal: %q\n%s", line, out)
		}
		for _, p := range unrelated {
			if lineNamesPath(line, p) {
				t.Errorf("dry run lists unrelated file %s for removal: %q\n%s", p, line, out)
			}
		}
	}
	for _, p := range artifacts {
		found := false
		for _, line := range removals {
			if lineNamesPath(line, p) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("dry run does not list agent-deck artifact %s for removal:\n%s", p, out)
		}
	}
	if !strings.Contains(out, "notes.txt") || !strings.Contains(out, "my-project") {
		t.Errorf("dry run should say which unrecognized entries stay in the home:\n%s", out)
	}
	if !strings.Contains(out, "Dry run complete. No changes made.") {
		t.Errorf("dry run did not complete:\n%s", out)
	}
	for _, p := range append(append([]string{deckHome}, artifacts...), unrelated...) {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("dry run changed %s: %v", p, err)
		}
	}
}

// TestUninstallHomeOverride_RemovesOnlyArtifacts runs a real uninstall (-y:
// no prompts, no backup; data removal on) and checks that agent-deck
// artifacts are gone while the home, the user's files and the target of an
// artifact-named symlink survive.
func TestUninstallHomeOverride_RemovesOnlyArtifacts(t *testing.T) {
	deckHome, artifacts, unrelated := setupUninstallHomeOverride(t)

	outside := filepath.Join(t.TempDir(), "outside-hooks")
	marker := filepath.Join(outside, "marker.txt")
	mustWrite(t, marker, "keep")
	hooksLink := filepath.Join(deckHome, "hooks")
	if err := os.Symlink(outside, hooksLink); err != nil {
		t.Fatalf("symlink hooks: %v", err)
	}

	out := captureStdoutForTask6(t, func() {
		handleUninstall([]string{"-y", "--keep-tmux-config"})
	})

	info, err := os.Lstat(deckHome)
	if err != nil || !info.IsDir() {
		t.Fatalf("uninstall must keep the AGENT_DECK_HOME directory %s (lstat err=%v)\n%s", deckHome, err, out)
	}
	for _, p := range unrelated {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("uninstall removed unrelated %s: %v\n%s", p, err, out)
		}
	}
	for _, p := range append(artifacts, hooksLink) {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("uninstall should remove agent-deck artifact %s, lstat err=%v\n%s", p, err, out)
		}
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("symlink target outside the home must survive: %v\n%s", err, out)
	}
	if !strings.Contains(out, "you may remove it yourself") {
		t.Errorf("uninstall should tell the user the home was kept and they may remove it:\n%s", out)
	}
}

// TestUninstallDataCandidates_HomeOverrideIsNotARemovalTarget: the preview
// candidates under an override name the home once, as a home whose
// contents are filtered, never as a config/data/cache/legacy dir that a
// real uninstall would remove whole.
func TestUninstallDataCandidates_HomeOverrideIsNotARemovalTarget(t *testing.T) {
	deckHome, _, _ := setupUninstallHomeOverride(t)

	candidates := uninstallDataCandidates()
	if len(candidates) != 1 {
		t.Fatalf("want one candidate for the home, got %+v", candidates)
	}
	c := candidates[0]
	if c.path != deckHome || isUninstallDataLocation(c.itemType) {
		t.Fatalf("home candidate = %+v: must be the home and not a whole-dir removal type", c)
	}
}

// The voice home cache lives directly in a custom home
// (voiceHomeCachePath), so uninstall must recognize it as agent-deck's.
func TestUninstallHomeOverride_RecognizesVoiceHomeCache(t *testing.T) {
	for _, name := range []string{"voice-home-default.json", "voice-home-work.json"} {
		if !isUninstallHomeArtifact(name) {
			t.Errorf("isUninstallHomeArtifact(%q) = false, want true", name)
		}
	}
}
