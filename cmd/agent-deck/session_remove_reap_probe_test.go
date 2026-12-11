// session_remove_reap_probe_test.go — the never-returning half of #3351.
//
// `session remove --force` ends in Session.KillAndWait, whose synchronous reap
// (tmux.EnsurePIDsDead) probes every captured pid with `ps -p <pid> -o comm=`.
// Before #3351 that probe had no deadline at all, so a host whose /proc would
// not answer kept the CLI from ever returning: the report was a
// `session remove` that printed nothing and never exited.
//
// It lives in the CLI package, not in internal/tmux, for one deliberate reason:
// it drives the reap step through the entry point that exists on the base
// commit, so the fix can be shown red on the base and green on the head. Every
// test in the fix's own package necessarily calls the new bounded-probe API
// (procProbeTimeout, errProbeTimeout, ...), which the base cannot build.

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// A `ps` that never answers must not keep the synchronous reap — and therefore
// `session remove` — from returning. The captured pid is still unverified, so
// it is reported and left unsignalled; what may not happen is a hang.
func TestSessionRemoveSynchronousReapSurvivesAnUnanswerablePS(t *testing.T) {
	if testing.Short() {
		t.Skip("spawns a real process")
	}

	// The "captured pane descendant": alive, and ours to reap in production.
	child := exec.Command("/bin/sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatalf("start captured child: %v", err)
	}
	reaped := make(chan struct{})
	go func() {
		_, _ = child.Process.Wait()
		close(reaped)
	}()
	t.Cleanup(func() {
		_ = child.Process.Kill()
		<-reaped
	})

	// A `ps` that blocks forever, exactly like the D-state host in the report.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ps"),
		[]byte("#!/bin/sh\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatalf("write blocking ps: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	done := make(chan error, 1)
	go func() {
		// The same call and timeout Session.KillAndWait uses.
		done <- tmux.EnsurePIDsDead([]int{child.Process.Pid}, 3*time.Second)
	}()

	// Well above the probe bounds, far below "forever".
	const guard = 12 * time.Second
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("EnsurePIDsDead reported success after an unanswered `ps` probe")
		}
		if !strings.Contains(err.Error(), "death unverified") {
			t.Fatalf("want the pid reported as unverified, got %v", err)
		}
	case <-time.After(guard):
		t.Fatalf("EnsurePIDsDead did not return within %s with a `ps` that never answers: "+
			"the reap probe is unbounded again, which is the `session remove` "+
			"never-returns hang", guard)
	}

	// Unanswered is not dead: nothing may have been signalled on that basis.
	if err := syscall.Kill(child.Process.Pid, 0); err != nil {
		t.Fatalf("a pid whose probe never answered must not be signalled: %v", err)
	}
}
