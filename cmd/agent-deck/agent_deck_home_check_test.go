//go:build unix

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func unsafeAgentDeckHome(t *testing.T) string {
	t.Helper()
	deck := filepath.Join(t.TempDir(), "deck")
	if err := os.Mkdir(deck, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(deck, 0o777); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(deck, 0o700) })
	return deck
}

// migrate-paths validates the home before it reports there is nothing to
// migrate: an unsafe home is an error, not a success.
func TestMigratePathsCommand_RefusesUnsafeAgentDeckHome(t *testing.T) {
	setupMigratePathsCommandHome(t)
	t.Setenv("AGENT_DECK_HOME", unsafeAgentDeckHome(t))
	var stdout, stderr bytes.Buffer
	if code := runMigratePaths(nil, &stdout, &stderr); code == 0 {
		t.Fatalf("runMigratePaths exit = 0 for a world-writable home\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "world-writable") {
		t.Fatalf("stderr does not name the refusal:\n%s", stderr.String())
	}
	if strings.Contains(stdout.String(), "nothing to migrate") {
		t.Fatalf("stdout claims success for an unsafe home:\n%s", stdout.String())
	}
}

// Every command fails fast on an unsafe active home, before the first
// config load; without an override nothing is checked or printed.
func TestAgentDeckHome_StartupCheck(t *testing.T) {
	setupMigratePathsCommandHome(t)

	for _, value := range []string{"", "relative/deck"} {
		t.Setenv("AGENT_DECK_HOME", value)
		var stderr bytes.Buffer
		if code := checkHomeAtStartup(&stderr); code != 0 || stderr.Len() != 0 {
			t.Fatalf("AGENT_DECK_HOME=%q: code %d stderr %q; want 0 and silence", value, code, stderr.String())
		}
	}

	t.Setenv("AGENT_DECK_HOME", filepath.Join(t.TempDir(), "fresh"))
	var stderr bytes.Buffer
	if code := checkHomeAtStartup(&stderr); code != 0 || stderr.Len() != 0 {
		t.Fatalf("safe home: code %d stderr %q; want 0 and silence", code, stderr.String())
	}

	t.Setenv("AGENT_DECK_HOME", unsafeAgentDeckHome(t))
	stderr.Reset()
	code := checkHomeAtStartup(&stderr)
	if code != 1 {
		t.Fatalf("unsafe home: exit code %d, want 1", code)
	}
	if got := stderr.String(); !strings.HasPrefix(got, "Error: ") || !strings.Contains(got, "world-writable") {
		t.Fatalf("unsafe home: stderr %q; want an \"Error: ...world-writable\" line", got)
	}
}
