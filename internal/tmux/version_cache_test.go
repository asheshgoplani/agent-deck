package tmux

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeCountingTmux installs a fake tmux in dir that prints "tmux <ver>" and
// logs one line per run, and returns a func reading the run count.
func writeCountingTmux(t *testing.T, dir, ver string) func() int {
	t.Helper()
	script := "#!/bin/sh\necho run >> \"${0%/*}/runs\"\necho 'tmux " + ver + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return func() int {
		raw, _ := os.ReadFile(filepath.Join(dir, "runs"))
		return strings.Count(string(raw), "\n")
	}
}

// TestTmuxVersionProbe_CachedAcrossProcesses is #3657: each short-lived
// agent-deck command ran `tmux -V` once. The version probe now reads a cache
// file keyed by the binary's path, size and mtime, so N probes of an
// unchanged binary run tmux once, and a replaced binary is probed again.
func TestTmuxVersionProbe_CachedAcrossProcesses(t *testing.T) {
	dir := t.TempDir()
	runs := writeCountingTmux(t, dir, "3.8")
	t.Setenv("PATH", dir)

	// Each defaultTmuxVersionProbe call is what one new process does (the
	// per-executable memory cache sits above it).
	for i := 0; i < 5; i++ {
		raw, err := defaultTmuxVersionProbe()
		if err != nil || raw != "tmux 3.8" {
			t.Fatalf("probe %d = %q, %v; want \"tmux 3.8\"", i, raw, err)
		}
	}
	if got := runs(); got != 1 {
		t.Fatalf("5 probes of an unchanged tmux ran `tmux -V` %d times, want 1", got)
	}

	// An upgrade replaces the binary: probe again, then cache the new answer.
	writeCountingTmux(t, dir, "3.9")
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(filepath.Join(dir, "tmux"), later, later); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if raw, err := defaultTmuxVersionProbe(); err != nil || raw != "tmux 3.9" {
			t.Fatalf("probe after upgrade = %q, %v; want \"tmux 3.9\"", raw, err)
		}
	}
	if got := runs(); got != 2 {
		t.Fatalf("`tmux -V` ran %d times in all, want 2 (one per binary)", got)
	}
}

// TestTmuxVersionProbe_UnparseableNotCached keeps a broken or odd binary's
// answer out of the cache, so it is asked again next time.
func TestTmuxVersionProbe_UnparseableNotCached(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\necho run >> \"${0%/*}/runs\"\necho 'not tmux'\n"
	if err := os.WriteFile(filepath.Join(dir, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	for i := 0; i < 2; i++ {
		if _, err := defaultTmuxVersionProbe(); err != nil {
			t.Fatal(err)
		}
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "runs"))
	if got := strings.Count(string(raw), "\n"); got != 2 {
		t.Fatalf("unparseable answer: `tmux -V` ran %d times, want 2", got)
	}
}
