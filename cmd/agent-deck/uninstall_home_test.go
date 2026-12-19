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

// assertHomeUntouched fails unless the home and every given path in it
// still exist.
func assertHomeUntouched(t *testing.T, out, deckHome string, paths ...[]string) {
	t.Helper()
	info, err := os.Lstat(deckHome)
	if err != nil || !info.IsDir() {
		t.Fatalf("uninstall must keep the AGENT_DECK_HOME directory %s (lstat err=%v)\n%s", deckHome, err, out)
	}
	for _, group := range paths {
		for _, p := range group {
			if _, err := os.Lstat(p); err != nil {
				t.Errorf("uninstall removed %s from the AGENT_DECK_HOME: %v\n%s", p, err, out)
			}
		}
	}
}

// assertHomeListed fails unless out names no home path for removal, lists
// every artifact as left in place and says the home was not touched.
func assertHomeListed(t *testing.T, out, deckHome string, artifacts []string) {
	t.Helper()
	for _, line := range removalLines(out) {
		if strings.Contains(line, deckHome) {
			t.Errorf("uninstall lists a path in the AGENT_DECK_HOME for removal: %q\n%s", line, out)
		}
	}
	if strings.Contains(out, "Removing "+deckHome) || strings.Contains(out, "Removed: "+deckHome) {
		t.Errorf("uninstall reports removing something in the AGENT_DECK_HOME:\n%s", out)
	}
	if !strings.Contains(out, "remove them by hand") {
		t.Errorf("uninstall should say the agent-deck entries are left for removal by hand:\n%s", out)
	}
	for _, p := range artifacts {
		if !strings.Contains(out, "    "+p+"\n") {
			t.Errorf("uninstall should list agent-deck entry %s as left in place:\n%s", p, out)
		}
	}
	if !strings.Contains(out, deckHome+" itself and the 2 other entries in it were not touched.") {
		t.Errorf("uninstall should say the home and its other entries were not touched:\n%s", out)
	}
}

// TestUninstallHomeOverride_DryRunNeverListsHomeOrUnrelatedFiles is the
// regression test for Codex finding 2: with AGENT_DECK_HOME set, the home
// itself was a removal candidate, so uninstall would RemoveAll a workspace
// that also holds the user's own files. Nothing in the home is a removal
// candidate now; the agent-deck entries are listed as left in place.
func TestUninstallHomeOverride_DryRunNeverListsHomeOrUnrelatedFiles(t *testing.T) {
	deckHome, artifacts, unrelated := setupUninstallHomeOverride(t)

	out := captureStdoutForTask6(t, func() {
		handleUninstall([]string{"--dry-run", "--keep-tmux-config"})
	})

	assertHomeListed(t, out, deckHome, artifacts)
	if !strings.Contains(out, "Dry run complete. No changes made.") {
		t.Errorf("dry run did not complete:\n%s", out)
	}
	assertHomeUntouched(t, out, deckHome, artifacts, unrelated)
}

// TestUninstallHomeOverride_RemovesNothingInHome runs a real uninstall (-y:
// no prompts, no backup; data removal on) and checks that the home, the
// agent-deck entries in it, the user's files and the target of an
// artifact-named symlink all survive, and that the entries are listed for
// removal by hand.
func TestUninstallHomeOverride_RemovesNothingInHome(t *testing.T) {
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

	assertHomeUntouched(t, out, deckHome, artifacts, unrelated, []string{hooksLink})
	assertHomeListed(t, out, deckHome, append(artifacts, hooksLink))
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("symlink target outside the home must survive: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Uninstall complete!") {
		t.Errorf("uninstall did not complete:\n%s", out)
	}
}

// TestUninstallHomeOverride_KeepDataRemovesNothingInHome: --keep-data
// changes nothing under an override; the home is listed the same way.
func TestUninstallHomeOverride_KeepDataRemovesNothingInHome(t *testing.T) {
	deckHome, artifacts, unrelated := setupUninstallHomeOverride(t)

	out := captureStdoutForTask6(t, func() {
		handleUninstall([]string{"-y", "--keep-data", "--keep-tmux-config"})
	})

	assertHomeUntouched(t, out, deckHome, artifacts, unrelated)
	assertHomeListed(t, out, deckHome, artifacts)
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

// TestUninstallHomeOverride_RealRunKeepsRecognizedNameUserDirs: a home may
// be a workspace whose own skills/ or agents/ share a name with an
// agent-deck entry. Names alone cannot tell them apart, so a real -y run
// (no prompt, no backup, data removal on) must leave them, and everything
// else in the home, in place and print their paths for removal by hand.
func TestUninstallHomeOverride_RealRunKeepsRecognizedNameUserDirs(t *testing.T) {
	deckHome, _, _ := setupUninstallHomeOverride(t)
	userSkill := filepath.Join(deckHome, "skills", "my-skill", "SKILL.md")
	userAgent := filepath.Join(deckHome, "agents", "reviewer.md")
	mustWrite(t, userSkill, "# mine")
	mustWrite(t, userAgent, "# mine")

	out := captureStdoutForTask6(t, func() {
		handleUninstall([]string{"-y", "--keep-tmux-config"})
	})

	for _, p := range []string{userSkill, userAgent} {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("uninstall removed %s from the AGENT_DECK_HOME: %v\n%s", p, err, out)
		}
	}
	for _, p := range []string{filepath.Join(deckHome, "skills"), filepath.Join(deckHome, "agents")} {
		if !strings.Contains(out, "    "+p+"\n") {
			t.Errorf("uninstall should print %s for the user to remove by hand:\n%s", p, out)
		}
	}
}
