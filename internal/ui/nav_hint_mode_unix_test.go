//go:build unix

package ui

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// isolateNavHintHome points HOME and XDG_DATA_HOME at a temp dir and turns
// off the _test profile bypass so the nav-hint sentinel code runs. It
// returns the sentinel's path.
func isolateNavHintHome(t *testing.T) string {
	t.Helper()
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("XDG_DATA_HOME", filepath.Join(tmpHome, ".local", "share"))
	t.Setenv("AGENTDECK_PROFILE", "")
	if err := os.Unsetenv("AGENTDECK_PROFILE"); err != nil {
		t.Fatal(err)
	}
	old := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(old) })
	return filepath.Join(tmpHome, ".local", "share", "agent-deck", navHintSentinelName)
}

// The nav-hint sentinel lives in the agent-deck data dir, whose top-level
// files the stats security probe checks for modes wider than 0600. Before
// the fix it was written 0644, so the first TUI or web start after the
// security baseline raised a high, new, unsafe secret_file_mode signal for
// agent-deck's own marker. It is written 0600 now.
func TestNavHint_SentinelWrittenPrivate(t *testing.T) {
	sentinel := isolateNavHintHome(t)
	if navHintAlreadyShown() {
		t.Fatal("precondition: sentinel should not exist")
	}
	markNavHintShown()
	fi, err := os.Lstat(sentinel)
	if err != nil {
		t.Fatalf("sentinel not written: %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("sentinel mode = %04o, want 0600", got)
	}
}

// A sentinel an older release left 0644 is tightened to 0600 when the hint
// check sees it, and it still counts as shown.
func TestNavHint_ExistingWideSentinelTightened(t *testing.T) {
	sentinel := isolateNavHintHome(t)
	if err := os.MkdirAll(filepath.Dir(sentinel), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sentinel, []byte("seeded\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sentinel, 0o644); err != nil {
		t.Fatal(err)
	}
	if !navHintAlreadyShown() {
		t.Fatal("an existing sentinel must count as shown")
	}
	fi, err := os.Lstat(sentinel)
	if err != nil {
		t.Fatal(err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("existing sentinel mode = %04o after the check, want 0600", got)
	}
}
