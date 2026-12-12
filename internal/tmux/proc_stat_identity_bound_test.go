package tmux

import (
	"context"
	"errors"
	"testing"
	"time"
)

// stallProcStat makes every /proc/<pid>/stat read block until the test ends,
// as a read can on a host with tasks stuck in uninterruptible sleep.
func stallProcStat(t *testing.T) {
	t.Helper()
	release := make(chan struct{})
	prevRead, prevTimeout := readProcStatFile, processProbeTimeout
	readProcStatFile = func(int) ([]byte, error) {
		<-release
		return nil, context.Canceled
	}
	processProbeTimeout = 50 * time.Millisecond
	t.Cleanup(func() {
		close(release)
		readProcStatFile, processProbeTimeout = prevRead, prevTimeout
	})
}

// withinOrFail runs f and fails (instead of hanging the suite) when it does
// not return in time.
func withinOrFail(t *testing.T, limit time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(limit):
		t.Fatalf("%s did not return within %s: the /proc/<pid>/stat read is unbounded", what, limit)
	}
}

func TestReadProcessIdentity_StalledProcStatReadIsBounded(t *testing.T) {
	stallProcStat(t)
	var err error
	withinOrFail(t, 2*time.Second, "readProcessIdentity", func() {
		_, err = readProcessIdentity(context.Background(), 4242)
	})
	if err == nil {
		t.Fatal("a stalled read must surface as an error, not an identity")
	}
}

// The /proc read is bounded by its own cap, not by the caller's budget: a
// healthy read takes microseconds, and the sweeps re-check identity before the
// SIGKILL after their budget may be spent. Refusing then would let a client
// that ignored SIGTERM survive, which the unbounded read never did.
func TestReadProcessIdentity_SpentBudgetStillReadsProcStat(t *testing.T) {
	prev := readProcStatFile
	readProcStatFile = func(int) ([]byte, error) {
		return []byte("4242 (some (comm)) S 1 4242 4242 0 -1 4194304 1 0 0 0 0 0 0 0 20 0 1 0 987654 1 1"), nil
	}
	t.Cleanup(func() { readProcStatFile = prev })
	budget, cancel := context.WithCancel(context.Background())
	cancel()
	got, err := readProcessIdentity(budget, 4242)
	if err != nil || got != "987654" {
		t.Fatalf("readProcessIdentity with a spent budget = %q, %v; want \"987654\", nil", got, err)
	}
}

// The #3367 escalation guard reads the identity with no deadline of its own.
// A stalled read must fail closed: no identity, and no permission to signal.
func TestEscalationGuard_StalledProcStatReadFailsClosed(t *testing.T) {
	stallProcStat(t)
	withinOrFail(t, 2*time.Second, "captureEscalationIdentity", func() {
		if got := captureEscalationIdentity(4242); got != "" {
			t.Errorf("captureEscalationIdentity = %q, want \"\" when the read stalls", got)
		}
	})
	withinOrFail(t, 2*time.Second, "stillSameIncarnation", func() {
		if stillSameIncarnation(context.Background(), 4242, "12345") {
			t.Error("stillSameIncarnation must refuse when the identity read stalls")
		}
	})
}

// A stall that outlasts many probes must not pile up one blocked thread per
// probe: past the cap, reads fail at once (no identity, no signal) and the
// in-flight count drains when the kernel lets the stalled reads go.
func TestReadProcStatWithin_CapsAbandonedReads(t *testing.T) {
	waitNoReadsInFlight(t) // reads stalled by earlier tests drain asynchronously
	release := make(chan struct{})
	prevRead, prevTimeout, prevCap := readProcStatFile, processProbeTimeout, maxStalledProcStatReads
	readProcStatFile = func(int) ([]byte, error) {
		<-release
		return nil, context.Canceled
	}
	processProbeTimeout = 20 * time.Millisecond
	maxStalledProcStatReads = 3
	released := false
	t.Cleanup(func() {
		if !released {
			close(release)
		}
		readProcStatFile, processProbeTimeout, maxStalledProcStatReads = prevRead, prevTimeout, prevCap
	})

	for i := 0; i < 3; i++ {
		if _, err := readProcStatWithin(4242); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("read %d: err = %v, want a deadline miss", i, err)
		}
	}
	processProbeTimeout = time.Hour // a capped read must not wait at all
	var err error
	withinOrFail(t, 2*time.Second, "capped readProcStatWithin", func() {
		_, err = readProcStatWithin(4242)
	})
	if !errors.Is(err, errProcStatReadsStalled) {
		t.Fatalf("err = %v, want errProcStatReadsStalled once the cap is reached", err)
	}
	withinOrFail(t, 2*time.Second, "capped readProcessIdentity", func() {
		if _, err := readProcessIdentity(context.Background(), 4242); err == nil {
			t.Error("a capped read must fail closed with no identity")
		}
	})

	close(release)
	released = true
	waitNoReadsInFlight(t)
}

func waitNoReadsInFlight(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for procStatReadsInFlight.Load() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("in-flight /proc/<pid>/stat reads = %d, want 0", procStatReadsInFlight.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
}
