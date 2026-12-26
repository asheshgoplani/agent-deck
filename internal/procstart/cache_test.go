package procstart

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// countingReader stands in for the `ps` read: it returns a fixed start time
// (or err), reports an exec read, and counts its runs.
type countingReader struct {
	runs atomic.Int64
	err  error
}

func (r *countingReader) read(pid int) (string, bool, error) {
	r.runs.Add(1)
	if r.err != nil {
		return "", true, r.err
	}
	return "Fri Dec 18 10:43:10 2026", true, nil
}

func (r *countingReader) count() int { return int(r.runs.Load()) }

func mustRead(t *testing.T, c *Cache, pid int, read Reader) string {
	t.Helper()
	got, err := c.Read(pid, read)
	if err != nil {
		t.Fatalf("Read(%d) error: %v", pid, err)
	}
	return got
}

// A pid that changed hands has a new fingerprint, and is read again at once.
func TestCache_FingerprintChangeRereads(t *testing.T) {
	c := New()
	r := &countingReader{}
	fp := "100.000001"
	c.Fingerprint = func(int) (string, bool) { return fp, true }
	c.Alive = func(int) bool { return true }

	for i := 0; i < 5; i++ {
		mustRead(t, c, 4242, r.read)
	}
	if got := r.count(); got != 1 {
		t.Fatalf("reads with an unchanged fingerprint = %d, want 1", got)
	}
	fp = "200.000002" // the pid now names another process
	mustRead(t, c, 4242, r.read)
	if got := r.count(); got != 2 {
		t.Fatalf("reads after the fingerprint changed = %d, want 2", got)
	}
}

// A fingerprint that cannot be read now (the process is gone) never trusts a
// fingerprinted entry, even while the TTL path would.
func TestCache_LostFingerprintRereads(t *testing.T) {
	c := New()
	r := &countingReader{}
	ok := true
	c.Fingerprint = func(int) (string, bool) { return "100.000001", ok }
	c.Alive = func(int) bool { return true }

	mustRead(t, c, 4242, r.read)
	ok = false
	mustRead(t, c, 4242, r.read)
	if got := r.count(); got != 2 {
		t.Fatalf("reads after the fingerprint was lost = %d, want 2", got)
	}
}

// Without a fingerprint an entry lasts while the pid is alive and for at
// most TTL.
func TestCache_NoFingerprintBoundByLivenessAndTTL(t *testing.T) {
	c := New()
	r := &countingReader{}
	c.Fingerprint = func(int) (string, bool) { return "", false }
	alive := true
	c.Alive = func(int) bool { return alive }
	now := time.Unix(1_800_000_000, 0)
	c.Now = func() time.Time { return now }
	c.TTL = 30 * time.Second

	mustRead(t, c, 4242, r.read)
	now = now.Add(29 * time.Second)
	mustRead(t, c, 4242, r.read)
	if got := r.count(); got != 1 {
		t.Fatalf("reads inside the TTL = %d, want 1", got)
	}

	alive = false // the process died; its pid may be reused
	mustRead(t, c, 4242, r.read)
	if got := r.count(); got != 2 {
		t.Fatalf("reads after the pid died = %d, want 2", got)
	}

	alive = true
	now = now.Add(30 * time.Second)
	mustRead(t, c, 4242, r.read)
	if got := r.count(); got != 3 {
		t.Fatalf("reads after the TTL = %d, want 3", got)
	}
}

// A failed read is never cached and drops what was cached for the pid.
func TestCache_ErrorNotCached(t *testing.T) {
	c := New()
	r := &countingReader{err: errors.New("ps failed")}
	c.Fingerprint = func(int) (string, bool) { return "", false }
	c.Alive = func(int) bool { return true }

	for i := 0; i < 3; i++ {
		if got, err := c.Read(4242, r.read); err == nil {
			t.Fatalf("Read with a failing reader = %q, nil; want an error", got)
		}
	}
	if got := r.count(); got != 3 {
		t.Fatalf("reads with a failing reader = %d, want 3 (errors are not cached)", got)
	}
	if n := c.Len(); n != 0 {
		t.Fatalf("cache holds %d entries after failed reads, want 0", n)
	}
}

// A read that was not an exec (/proc) is never cached.
func TestCache_NonExecReadNotCached(t *testing.T) {
	c := New()
	c.Fingerprint = func(int) (string, bool) { return "100.000001", true }
	c.Alive = func(int) bool { return true }
	reads := 0
	read := func(int) (string, bool, error) {
		reads++
		return fmt.Sprint(1000 + reads), false, nil
	}

	if a, b := mustRead(t, c, 4242, read), mustRead(t, c, 4242, read); a == b {
		t.Fatalf("two /proc reads returned the same start time %q; want each read taken fresh", a)
	}
	if reads != 2 || c.Len() != 0 {
		t.Fatalf("reads = %d, cache entries = %d; want 2 and 0", reads, c.Len())
	}
}

// The cache is bounded: past Max the oldest entry goes.
func TestCache_Bounded(t *testing.T) {
	c := New()
	r := &countingReader{}
	c.Fingerprint = func(pid int) (string, bool) { return fmt.Sprint(pid), true }
	c.Alive = func(int) bool { return true }
	now := time.Unix(1_800_000_000, 0)
	c.Now = func() time.Time { now = now.Add(time.Second); return now }
	c.Max = 3

	for pid := 5001; pid <= 5005; pid++ {
		mustRead(t, c, pid, r.read)
	}
	if n := c.Len(); n != 3 {
		t.Fatalf("cache holds %d entries, want the cap 3", n)
	}
	mustRead(t, c, 5005, r.read) // newest: still cached
	if got := r.count(); got != 5 {
		t.Fatalf("reads = %d, want 5 (the newest pid stays cached)", got)
	}
	mustRead(t, c, 5001, r.read) // oldest: evicted, read again
	if got := r.count(); got != 6 {
		t.Fatalf("reads = %d, want 6 (the oldest pid was evicted)", got)
	}
}

// Status passes in the TUI and web read start times from several goroutines
// at once; the cache must stay consistent under -race and still read each
// live pid at most once per goroutine.
func TestCache_ConcurrentReaders(t *testing.T) {
	c := New()
	r := &countingReader{}
	c.Fingerprint = func(pid int) (string, bool) { return fmt.Sprint(pid), true }
	c.Alive = func(int) bool { return true }

	pids := []int{6001, 6002, 6003}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				pid := pids[i%len(pids)]
				if _, err := c.Read(pid, r.read); err != nil {
					t.Errorf("Read(%d) error: %v", pid, err)
					return
				}
			}
		}()
	}
	wg.Wait()
	// Goroutines that miss at the same moment may each read once, but no
	// pid is read more than once per goroutine, and every entry is cached.
	if got := r.count(); got < len(pids) || got > len(pids)*8 {
		t.Fatalf("reads = %d, want between %d and %d", got, len(pids), len(pids)*8)
	}
	if n := c.Len(); n != len(pids) {
		t.Fatalf("cache holds %d entries, want %d", n, len(pids))
	}
}
