package tmux

import (
	"context"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// ensureProcessesDead judges a pid (alive + allowlisted comm) before SIGTERM
// and SIGKILLs it a second later if kill(pid, 0) still succeeds. kill(pid, 0)
// cannot tell the judged process from a new one that inherited the number, so
// the SIGKILL must re-check the identity captured before SIGTERM. These tests
// change the identity between SIGTERM and SIGKILL and require the SIGKILL to be
// withheld; the control test requires it to still fire when nothing changed.

// fakeIdentityAfter swaps processIdentityOf so that pid reports its real
// identity on its first realReads reads and `later` on every read after that:
// the pid has "changed hands" at that point. The escalations read the identity
// once when they judge the pid, once before SIGTERM and once before SIGKILL, so
// realReads=1 changes it before the SIGTERM and realReads=2 during the grace.
// Every other pid goes to the real reader, so background sweeps are unaffected.
func fakeIdentityAfter(t *testing.T, pid, realReads int, later func(real string) (string, error)) {
	t.Helper()
	original := processIdentityOf
	t.Cleanup(func() { processIdentityOf = original })
	var mu sync.Mutex
	reads := 0
	processIdentityOf = func(ctx context.Context, p int) (string, error) {
		real, err := original(ctx, p)
		if p != pid || err != nil {
			return real, err
		}
		mu.Lock()
		reads++
		n := reads
		mu.Unlock()
		if n <= realReads {
			return real, nil
		}
		return later(real)
	}
}

func reusedIdentity(real string) (string, error) { return real + "-reused", nil }

// startSigtermObedientChild spawns an allowlisted child (bash) that ignores
// SIGHUP and dies on SIGTERM, so "still alive afterwards" proves no SIGTERM
// (and no SIGKILL) reached it.
func startSigtermObedientChild(t *testing.T) int {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skipf("posix signal semantics only; GOOS=%s", runtime.GOOS)
	}
	cmd := exec.Command("bash", "-c", "trap '' HUP; while :; do sleep 0.1; done")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	reaped := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(reaped)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-reaped
	})
	time.Sleep(150 * time.Millisecond)
	pid := cmd.Process.Pid
	if out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "comm=").Output(); err != nil {
		t.Skipf("ps unavailable (%v)", err)
	} else if got := strings.TrimSpace(string(out)); got != "bash" {
		t.Fatalf("setup: child comm is %q, want bash; the test would be vacuous", got)
	}
	return pid
}

// The pid's start time changes during the grace: a different process now holds
// the number. The SIGKILL must not be sent.
func TestEnsureProcessesDead_SkipsSIGKILLWhenIdentityChanges(t *testing.T) {
	pid := startSigtermImmuneChild(t)
	fakeIdentityAfter(t, pid, 2, reusedIdentity)

	deadSessionForEscalation().ensureProcessesDead([]int{pid}, nil)

	if waitForDeath(pid, survivalGrace) {
		t.Fatal("ensureProcessesDead SIGKILLed a pid whose identity changed between " +
			"SIGTERM and SIGKILL: the pid may belong to an unrelated process by then")
	}
}

// The identity cannot be read before SIGTERM (e.g. /proc hidden and ps failed).
// Nothing then ties the pid to the judged process, so the SIGKILL is refused.
func TestEnsureProcessesDead_SkipsSIGKILLWhenIdentityUnreadable(t *testing.T) {
	pid := startSigtermImmuneChild(t)
	original := processIdentityOf
	t.Cleanup(func() { processIdentityOf = original })
	processIdentityOf = func(ctx context.Context, p int) (string, error) {
		if p == pid {
			return "", exec.ErrNotFound
		}
		return original(ctx, p)
	}

	deadSessionForEscalation().ensureProcessesDead([]int{pid}, nil)

	if waitForDeath(pid, survivalGrace) {
		t.Fatal("ensureProcessesDead SIGKILLed a pid whose identity was never verified")
	}
}

// The comm changes during the grace and is no longer on the allowlist. Here a
// real bash execs into `sleep` when it gets SIGTERM, so before SIGTERM it is
// "bash" (ours) and before SIGKILL it is "sleep" (not on isOurProcess's list).
// The allowlist is re-checked before SIGKILL, so it must survive.
func TestEnsureProcessesDead_SkipsSIGKILLWhenCommLeavesAllowlist(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skipf("posix signal semantics only; GOOS=%s", runtime.GOOS)
	}
	cmd := exec.Command("bash", "-c", "trap '' HUP; trap 'exec sleep 30' TERM; while :; do sleep 0.1; done")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	reaped := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(reaped)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-reaped
	})
	time.Sleep(150 * time.Millisecond)
	pid := cmd.Process.Pid
	if out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "comm=").Output(); err != nil {
		t.Skipf("ps unavailable (%v)", err)
	} else if got := strings.TrimSpace(string(out)); got != "bash" {
		t.Fatalf("setup: child comm is %q, want bash; the test would be vacuous", got)
	}

	deadSessionForEscalation().ensureProcessesDead([]int{pid}, nil)

	if waitForDeath(pid, survivalGrace) {
		t.Fatal("ensureProcessesDead SIGKILLed a pid whose comm left the allowlist " +
			"between SIGTERM and SIGKILL")
	}
	out, _ := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "comm=").Output()
	if got := strings.TrimSpace(string(out)); got != "sleep" {
		t.Fatalf("setup: expected the child to have exec'd into sleep, comm is %q", got)
	}
}

// Control: the same incarnation, still allowlisted, still alive after SIGTERM.
// The fix must not stop the SIGKILL that reaps SIGTERM-immune agents.
func TestEnsureProcessesDead_StillSIGKILLsSameIncarnation(t *testing.T) {
	pid := startSigtermImmuneChild(t)
	fakeIdentityAfter(t, pid, 0, func(real string) (string, error) { return real, nil })

	deadSessionForEscalation().ensureProcessesDead([]int{pid}, nil)

	if !waitForDeath(pid, 2*time.Second) {
		t.Fatal("ensureProcessesDead left a SIGTERM-immune survivor alive although " +
			"its identity never changed")
	}
}

// The pid changes hands between the judgement and the SIGTERM. The SIGTERM
// must not be sent either: the child dies on SIGTERM, so it surviving proves
// nothing was signalled.
func TestEnsureProcessesDead_SkipsSIGTERMWhenIdentityChanges(t *testing.T) {
	pid := startSigtermObedientChild(t)
	fakeIdentityAfter(t, pid, 1, reusedIdentity)

	deadSessionForEscalation().ensureProcessesDead([]int{pid}, nil)

	if waitForDeath(pid, survivalGrace) {
		t.Fatal("ensureProcessesDead SIGTERMed a pid whose identity changed after it was judged")
	}
}

// Sibling: the synchronous EnsurePIDsDead (session remove, KillAndWait) has the
// same SIGTERM->grace->SIGKILL shape and must apply the same guard.
func TestEnsurePIDsDead_SkipsSIGKILLWhenIdentityChanges(t *testing.T) {
	pid := startSigtermImmuneChild(t)
	fakeIdentityAfter(t, pid, 2, reusedIdentity)

	err := EnsurePIDsDead([]int{pid}, 2*time.Second)

	if waitForDeath(pid, survivalGrace) {
		t.Fatal("EnsurePIDsDead SIGKILLed a pid whose identity changed between SIGTERM and SIGKILL")
	}
	if err == nil {
		t.Fatal("EnsurePIDsDead reported success for a pid it did not kill")
	}
}

func TestEnsurePIDsDead_SkipsSIGTERMWhenIdentityChanges(t *testing.T) {
	pid := startSigtermObedientChild(t)
	fakeIdentityAfter(t, pid, 1, reusedIdentity)

	_ = EnsurePIDsDead([]int{pid}, 2*time.Second)

	if waitForDeath(pid, survivalGrace) {
		t.Fatal("EnsurePIDsDead SIGTERMed a pid whose identity changed after it was judged")
	}
}

// Control for the sibling: an unchanged, allowlisted SIGTERM-immune survivor is
// still SIGKILLed and reported dead.
func TestEnsurePIDsDead_StillSIGKILLsSameIncarnation(t *testing.T) {
	pid := startSigtermImmuneChild(t)
	fakeIdentityAfter(t, pid, 0, func(real string) (string, error) { return real, nil })

	if err := EnsurePIDsDead([]int{pid}, 3*time.Second); err != nil {
		t.Fatalf("EnsurePIDsDead: %v", err)
	}
	if !waitForDeath(pid, 2*time.Second) {
		t.Fatal("EnsurePIDsDead left a SIGTERM-immune survivor alive although its identity never changed")
	}
}
