package tmux

import (
	"fmt"
	"os/exec"
	"testing"
	"time"
)

// TestGetEnvironment_HostOwnedKeyCachedLonger is #3657: an idle TUI's status
// pass read CLAUDE_SESSION_ID for every Claude session again each time the
// 30 s hit cache expired, about one show-environment per session per 30 s
// (0.64/s per TUI in the report). Only agent-deck's own SetEnvironment writes
// that variable, and it drops the entry, so a found value is now trusted for
// hostOwnedEnvCacheTTL (5 min). Other variables keep envCacheTTL.
func TestGetEnvironment_HostOwnedKeyCachedLonger(t *testing.T) {
	skipIfNoTmuxBinary(t)
	realTmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not available")
	}
	name := fmt.Sprintf("agentdeck_envttl_%d", time.Now().UnixNano())
	if out, err := exec.Command(realTmux, "new-session", "-d", "-s", name, "sleep", "60").CombinedOutput(); err != nil {
		t.Fatalf("new-session: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command(realTmux, "kill-session", "-t", name).Run() })
	for _, kv := range [][2]string{{"CLAUDE_SESSION_ID", "abc"}, {"AGENTDECK_TEST_OTHER", "x"}} {
		if out, err := exec.Command(realTmux, "set-environment", "-t", name, kv[0], kv[1]).CombinedOutput(); err != nil {
			t.Fatalf("set-environment: %v: %s", err, out)
		}
	}

	forkLog := installTmuxCountingShim(t, realTmux)
	s := &Session{Name: name}
	age := func(key string, by time.Duration) {
		s.envCacheMu.Lock()
		e := s.envCache[key]
		e.time = time.Now().Add(-by)
		s.envCache[key] = e
		s.envCacheMu.Unlock()
	}
	read := func(key, want string) {
		t.Helper()
		if got, err := s.GetEnvironment(key); err != nil || got != want {
			t.Fatalf("GetEnvironment(%s) = %q, %v; want %q", key, got, err, want)
		}
	}

	read("CLAUDE_SESSION_ID", "abc")
	// A Session past its first envYoungWindow (a long-lived one).
	s.envCacheMu.Lock()
	s.envCacheSince = time.Now().Add(-time.Hour)
	e0 := s.envCache["CLAUDE_SESSION_ID"]
	e0.young = false
	s.envCache["CLAUDE_SESSION_ID"] = e0
	s.envCacheMu.Unlock()
	// Ten idle status passes, 30 s apart: still the first read.
	for i := 0; i < 10; i++ {
		age("CLAUDE_SESSION_ID", envCacheTTL+time.Second)
		read("CLAUDE_SESSION_ID", "abc")
	}
	if got := countShimForks(t, forkLog); got != 1 {
		t.Fatalf("10 passes past the 30 s TTL ran show-environment %d times for CLAUDE_SESSION_ID, want 1", got)
	}

	// Past the 5 min host-owned TTL it is read again.
	age("CLAUDE_SESSION_ID", 5*time.Minute+time.Second)
	read("CLAUDE_SESSION_ID", "abc")
	if got := countShimForks(t, forkLog); got != 2 {
		t.Fatalf("after the long TTL: %d forks, want 2", got)
	}

	// This process's SetEnvironment drops the entry: the next read is fresh.
	if err := s.SetEnvironment("CLAUDE_SESSION_ID", "def"); err != nil {
		t.Fatal(err)
	}
	read("CLAUDE_SESSION_ID", "def")
	if got := countShimForks(t, forkLog); got != 4 { // set-environment + show-environment
		t.Fatalf("after SetEnvironment: %d forks, want 4", got)
	}

	// Any other variable keeps the 30 s TTL.
	read("AGENTDECK_TEST_OTHER", "x")
	age("AGENTDECK_TEST_OTHER", envCacheTTL+time.Second)
	read("AGENTDECK_TEST_OTHER", "x")
	if got := countShimForks(t, forkLog); got != 6 {
		t.Fatalf("other variable past 30 s: %d forks, want 6", got)
	}
}

// TestGetEnvironment_FreshSessionKeepsShortTTL is the #3657 review race.
// Another process's SetField commits the db first and writes the pane env
// after. A reload in that gap builds a new Session whose first read sees the
// old id; with the 5 min host-owned TTL it would be trusted for minutes. A
// value read in a Session's first envYoungWindow keeps the 30 s TTL.
func TestGetEnvironment_FreshSessionKeepsShortTTL(t *testing.T) {
	skipIfNoTmuxBinary(t)
	realTmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not available")
	}
	name := fmt.Sprintf("agentdeck_envyoung_%d", time.Now().UnixNano())
	if out, err := exec.Command(realTmux, "new-session", "-d", "-s", name, "sleep", "60").CombinedOutput(); err != nil {
		t.Fatalf("new-session: %v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command(realTmux, "kill-session", "-t", name).Run() })
	setEnv := func(v string) {
		if out, err := exec.Command(realTmux, "set-environment", "-t", name, "CLAUDE_SESSION_ID", v).CombinedOutput(); err != nil {
			t.Fatalf("set-environment: %v: %s", err, out)
		}
	}
	setEnv("old")

	s := &Session{Name: name} // as built by a storage reload: empty cache
	if got, _ := s.GetEnvironment("CLAUDE_SESSION_ID"); got != "old" {
		t.Fatalf("first read = %q, want old", got)
	}
	setEnv("new") // the other process finishes its pane write
	s.envCacheMu.Lock()
	e := s.envCache["CLAUDE_SESSION_ID"]
	e.time = time.Now().Add(-envCacheTTL - time.Second)
	s.envCache["CLAUDE_SESSION_ID"] = e
	s.envCacheMu.Unlock()
	if got, _ := s.GetEnvironment("CLAUDE_SESSION_ID"); got != "new" {
		t.Fatalf("read 31 s after a first read made right after a reload = %q, want new: the stale id was trusted for the 5 min host-owned TTL", got)
	}
}
