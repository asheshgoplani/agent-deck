package tmux

import (
	"context"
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

func TestReadProcessIdentity_StalledReadHonoursCallerBudget(t *testing.T) {
	stallProcStat(t)
	processProbeTimeout = time.Hour // only the caller's budget can end the read
	budget, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	var err error
	withinOrFail(t, 2*time.Second, "readProcessIdentity", func() {
		_, err = readProcessIdentity(budget, 4242)
	})
	if err == nil {
		t.Fatal("a read cut off by the caller's budget must be an error")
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
