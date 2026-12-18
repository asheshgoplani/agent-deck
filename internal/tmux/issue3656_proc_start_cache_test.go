package tmux

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// isolateProcessStartCache empties the cache and restores its seams after t.
func isolateProcessStartCache(t *testing.T) {
	t.Helper()
	processStartTimes.reset()
	prevFP, prevAlive, prevNow := processStartFingerprint, processStartAlive, processStartNow
	prevMax, prevTTL := processStartCacheMax, processStartCacheTTL
	t.Cleanup(func() {
		processStartFingerprint, processStartAlive, processStartNow = prevFP, prevAlive, prevNow
		processStartCacheMax, processStartCacheTTL = prevMax, prevTTL
		processStartTimes.reset()
	})
}

func mustStartTime(t *testing.T, pid int) string {
	t.Helper()
	got, err := ProcessStartTime(pid)
	if err != nil {
		t.Fatalf("ProcessStartTime(%d) error: %v", pid, err)
	}
	return got
}

// A pid that changed hands has a new fingerprint, and is read again at once.
func TestProcessStartCache_FingerprintChangeRereads(t *testing.T) {
	isolateProcessStartCache(t)
	psRuns := fakePSStartTime(t, "")
	fp := "100.000001"
	processStartFingerprint = func(int) (string, bool) { return fp, true }
	processStartAlive = func(int) bool { return true }

	for i := 0; i < 5; i++ {
		mustStartTime(t, 4242)
	}
	if got := psRuns(); got != 1 {
		t.Fatalf("ps runs with an unchanged fingerprint = %d, want 1", got)
	}
	fp = "200.000002" // the pid now names another process
	mustStartTime(t, 4242)
	if got := psRuns(); got != 2 {
		t.Fatalf("ps runs after the fingerprint changed = %d, want 2", got)
	}
}

// A fingerprint that cannot be read now (the process is gone) never trusts a
// fingerprinted entry, even while the TTL path would.
func TestProcessStartCache_LostFingerprintRereads(t *testing.T) {
	isolateProcessStartCache(t)
	psRuns := fakePSStartTime(t, "")
	ok := true
	processStartFingerprint = func(int) (string, bool) { return "100.000001", ok }
	processStartAlive = func(int) bool { return true }

	mustStartTime(t, 4242)
	ok = false
	mustStartTime(t, 4242)
	if got := psRuns(); got != 2 {
		t.Fatalf("ps runs after the fingerprint was lost = %d, want 2", got)
	}
}

// Without a fingerprint an entry lasts while the pid is alive and for at
// most processStartCacheTTL.
func TestProcessStartCache_NoFingerprintBoundByLivenessAndTTL(t *testing.T) {
	isolateProcessStartCache(t)
	psRuns := fakePSStartTime(t, "")
	processStartFingerprint = func(int) (string, bool) { return "", false }
	alive := true
	processStartAlive = func(int) bool { return alive }
	now := time.Unix(1_800_000_000, 0)
	processStartNow = func() time.Time { return now }
	processStartCacheTTL = 30 * time.Second

	mustStartTime(t, 4242)
	now = now.Add(29 * time.Second)
	mustStartTime(t, 4242)
	if got := psRuns(); got != 1 {
		t.Fatalf("ps runs inside the TTL = %d, want 1", got)
	}

	alive = false // the process died; its pid may be reused
	mustStartTime(t, 4242)
	if got := psRuns(); got != 2 {
		t.Fatalf("ps runs after the pid died = %d, want 2", got)
	}

	alive = true
	now = now.Add(30 * time.Second)
	mustStartTime(t, 4242)
	if got := psRuns(); got != 3 {
		t.Fatalf("ps runs after the TTL = %d, want 3", got)
	}
}

// A failed read is never cached and drops what was cached for the pid.
func TestProcessStartCache_ErrorNotCached(t *testing.T) {
	isolateProcessStartCache(t)
	psRuns := fakePSStartTime(t, "exit 1")
	processStartFingerprint = func(int) (string, bool) { return "", false }
	processStartAlive = func(int) bool { return true }

	for i := 0; i < 3; i++ {
		if got, err := ProcessStartTime(4242); err == nil {
			t.Fatalf("ProcessStartTime with a failing ps = %q, nil; want an error", got)
		}
	}
	if got := psRuns(); got != 3 {
		t.Fatalf("ps runs with a failing ps = %d, want 3 (errors are not cached)", got)
	}
	if n := processStartTimes.len(); n != 0 {
		t.Fatalf("cache holds %d entries after failed reads, want 0", n)
	}
}

// The cache is bounded: past processStartCacheMax the oldest entry goes.
func TestProcessStartCache_Bounded(t *testing.T) {
	isolateProcessStartCache(t)
	psRuns := fakePSStartTime(t, "")
	processStartFingerprint = func(pid int) (string, bool) { return fmt.Sprint(pid), true }
	processStartAlive = func(int) bool { return true }
	now := time.Unix(1_800_000_000, 0)
	processStartNow = func() time.Time { now = now.Add(time.Second); return now }
	processStartCacheMax = 3

	for pid := 5001; pid <= 5005; pid++ {
		mustStartTime(t, pid)
	}
	if n := processStartTimes.len(); n != 3 {
		t.Fatalf("cache holds %d entries, want the cap 3", n)
	}
	mustStartTime(t, 5005) // newest: still cached
	if got := psRuns(); got != 5 {
		t.Fatalf("ps runs = %d, want 5 (the newest pid stays cached)", got)
	}
	mustStartTime(t, 5001) // oldest: evicted, read again
	if got := psRuns(); got != 6 {
		t.Fatalf("ps runs = %d, want 6 (the oldest pid was evicted)", got)
	}
}

// A /proc read is never cached: it is cheap and exact, and taken every time.
func TestProcessStartCache_ProcReadNotCached(t *testing.T) {
	isolateProcessStartCache(t)
	reads := 0
	prevRead := readProcStatFile
	readProcStatFile = func(pid int) ([]byte, error) {
		reads++
		return []byte(fmt.Sprintf("%d (claude) S 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 %d 0 0", pid, 1000+reads)), nil
	}
	t.Cleanup(func() { readProcStatFile = prevRead })

	if a, b := mustStartTime(t, 4242), mustStartTime(t, 4242); a == b {
		t.Fatalf("two /proc reads returned the same start time %q; want each read taken fresh", a)
	}
	if reads != 2 || processStartTimes.len() != 0 {
		t.Fatalf("/proc reads = %d, cache entries = %d; want 2 and 0", reads, processStartTimes.len())
	}
}

// Status passes in the TUI and web read start times from several goroutines
// at once; the cache must stay consistent under -race and still read each
// live pid once.
func TestProcessStartCache_ConcurrentReaders(t *testing.T) {
	isolateProcessStartCache(t)
	psRuns := fakePSStartTime(t, "")
	processStartFingerprint = func(pid int) (string, bool) { return fmt.Sprint(pid), true }
	processStartAlive = func(int) bool { return true }

	pids := []int{6001, 6002, 6003}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				pid := pids[i%len(pids)]
				if _, err := ProcessStartTime(pid); err != nil {
					t.Errorf("ProcessStartTime(%d) error: %v", pid, err)
					return
				}
			}
		}()
	}
	wg.Wait()
	// Goroutines that miss at the same moment may each run ps once, but no
	// pid is read more than once per goroutine, and every entry is cached.
	if got := psRuns(); got < len(pids) || got > len(pids)*8 {
		t.Fatalf("ps runs = %d, want between %d and %d", got, len(pids), len(pids)*8)
	}
	if n := processStartTimes.len(); n != len(pids) {
		t.Fatalf("cache holds %d entries, want %d", n, len(pids))
	}
}
