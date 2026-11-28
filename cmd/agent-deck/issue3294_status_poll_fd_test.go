package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/send"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

// openStateDBDescriptors counts this process's open descriptors on the
// profile's state database or its -wal/-shm sidecars.
func openStateDBDescriptors(t *testing.T, dbPath string) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skipf("no /proc/self/fd on this platform: %v", err)
	}
	want, err := filepath.EvalSymlinks(dbPath)
	if err != nil {
		want = dbPath
	}
	n := 0
	for _, e := range entries {
		target, err := os.Readlink(filepath.Join("/proc/self/fd", e.Name()))
		if err != nil {
			continue
		}
		if target == want || target == want+"-wal" || target == want+"-shm" || strings.HasPrefix(target, want+"-journal") {
			n++
		}
	}
	return n
}

// TestIssue3294BusyStatusPollKeepsStateDBDescriptorsBounded: a queued send
// polls fetchHookDrivenStatus for as long as its target stays busy. Each poll
// opened the profile's store and never closed it, so a worker waiting on a
// busy Codex target held thousands of state.db descriptors (#3294). The
// descriptor count must not grow with the number of polls.
func TestIssue3294BusyStatusPollKeepsStateDBDescriptorsBounded(t *testing.T) {
	profile := "issue3294_fd"
	inst := setupDeferTest(t, profile)
	seedDeferHookFile(t, inst.ID, "UserPromptSubmit", inst.ClaudeSessionID, "running")

	dbPath, err := session.GetDBPathForProfile(profile)
	if err != nil {
		t.Fatalf("db path: %v", err)
	}

	// One poll first, so lazily opened process-wide handles are in the baseline.
	if _, err := fetchHookDrivenStatus(profile, inst.Title); err != nil {
		t.Fatalf("first poll: %v", err)
	}
	before := openStateDBDescriptors(t, dbPath)

	const polls = 40
	for i := 0; i < polls; i++ {
		got, err := fetchHookDrivenStatus(profile, inst.Title)
		if err != nil {
			t.Fatalf("poll %d: %v", i, err)
		}
		if !send.StatusIsBusy(got) {
			t.Fatalf("poll %d: status %q, want the busy target to stay busy", i, got)
		}
	}

	after := openStateDBDescriptors(t, dbPath)
	if after > before {
		t.Fatalf("state.db descriptors grew from %d to %d over %d busy polls; each status lookup must close its store", before, after, polls)
	}
}
