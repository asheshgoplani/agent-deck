package tmux

import (
	"context"
	"os"
	"sync"
	"syscall"
	"time"
)

// processStartCache remembers the start times ProcessStartTime read through
// the `ps` fallback, so a live process is not re-read with an exec on every
// status pass (#3656: every TUI and `web` ran `ps -p <pid> -o lstart=` about
// every 1.9s for each restarted session, for as long as it lived).
//
// A cached start time is returned only while it still names the same process:
//
//   - where the OS offers a cheap, exact per-incarnation fact without an exec
//     (processStartFingerprint: the kernel's start time via sysctl on macOS),
//     the entry is valid while that fact is unchanged, so a pid that changed
//     hands is read again at once;
//   - where it does not, the entry is valid while the pid is alive
//     (kill(pid, 0)) and for at most processStartCacheTTL, which bounds how
//     long a reused pid could be taken for the old process.
//
// A /proc read is never cached: it is already cheap and exact. An error is
// never cached, and it drops the pid's entry. The cache holds at most
// processStartCacheMax pids; past that the oldest entry is dropped.
type processStartCache struct {
	mu      sync.Mutex
	entries map[int]processStartEntry
}

type processStartEntry struct {
	start string
	// fingerprint is processStartFingerprint's value when start was read;
	// hasFingerprint is false when it could not be read then.
	fingerprint    string
	hasFingerprint bool
	readAt         time.Time
}

var processStartTimes = &processStartCache{entries: map[int]processStartEntry{}}

// processStartCacheMax bounds the cache. One entry is one restarted session
// whose new process is still alive, so a few hundred is far above real use.
var processStartCacheMax = 256

// processStartCacheTTL bounds an entry that has no fingerprint to check.
var processStartCacheTTL = 30 * time.Second

// processStartFingerprint returns a cheap token for the process holding pid
// now that changes when the pid changes hands, or ok=false when the OS gives
// none without an exec. A seam for tests.
var processStartFingerprint = processStartFingerprintOS

// processStartAlive reports whether pid names a live process (a seam for
// tests). EPERM means it exists but belongs to another user.
var processStartAlive = func(pid int) bool {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = proc.Signal(syscall.Signal(0))
	return err == nil || err == syscall.EPERM
}

// processStartNow is the clock (a seam for tests).
var processStartNow = time.Now

// read returns the start time of the process holding pid now; see
// processStartCache for when a cached value is used.
func (c *processStartCache) read(pid int) (string, error) {
	fingerprint, hasFingerprint := processStartFingerprint(pid)
	now := processStartNow()

	c.mu.Lock()
	entry, ok := c.entries[pid]
	c.mu.Unlock()
	if ok && entry.validFor(pid, fingerprint, hasFingerprint, now) {
		return entry.start, nil
	}

	start, viaPS, err := readProcessIdentitySource(context.Background(), pid)

	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil || !viaPS {
		delete(c.entries, pid)
		return start, err
	}
	if _, exists := c.entries[pid]; !exists && len(c.entries) >= processStartCacheMax {
		c.evictOldestLocked()
	}
	c.entries[pid] = processStartEntry{
		start:          start,
		fingerprint:    fingerprint,
		hasFingerprint: hasFingerprint,
		readAt:         now,
	}
	return start, nil
}

// validFor reports whether e still names the process holding pid, given the
// fingerprint read now.
func (e processStartEntry) validFor(pid int, fingerprint string, hasFingerprint bool, now time.Time) bool {
	if e.hasFingerprint || hasFingerprint {
		// Exact check: both reads must have one, and they must match. A
		// fingerprint that could not be read now (the process is gone, say)
		// re-reads, as does an entry that had none.
		return e.hasFingerprint && hasFingerprint && e.fingerprint == fingerprint
	}
	age := now.Sub(e.readAt)
	return age >= 0 && age < processStartCacheTTL && processStartAlive(pid)
}

func (c *processStartCache) evictOldestLocked() {
	oldestPID, found := 0, false
	var oldest time.Time
	for pid, e := range c.entries {
		if !found || e.readAt.Before(oldest) {
			oldestPID, oldest, found = pid, e.readAt, true
		}
	}
	if found {
		delete(c.entries, oldestPID)
	}
}

// reset empties the cache (for tests).
func (c *processStartCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = map[int]processStartEntry{}
}

func (c *processStartCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}
