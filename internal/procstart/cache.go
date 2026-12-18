// Package procstart caches process start times that cost an exec to read.
//
// tmux.ProcessStartTime reads a process's start time from /proc where it can
// and from `ps -p <pid> -o lstart=` where it cannot (macOS). The status pass
// asks for the same live process every couple of seconds, so on macOS every
// TUI and `web` ran that `ps` about every 1.9s for each restarted session, for
// as long as it lived (#3656). A live process's start time cannot change, so
// Cache keeps the exec reads per pid.
package procstart

import (
	"os"
	"sync"
	"syscall"
	"time"
)

// Reader reads the start time of the process holding pid now. viaExec
// reports whether the value came from an exec (cached) rather than a cheap,
// exact read such as /proc (never cached).
type Reader func(pid int) (start string, viaExec bool, err error)

// Cache remembers the start times a Reader read with an exec, so a live
// process is not re-read on every status pass.
//
// A cached start time is returned only while it still names the same process:
//
//   - where the OS offers a cheap, exact per-incarnation fact without an exec
//     (Fingerprint: the kernel's start time via sysctl on macOS), the entry is
//     valid while that fact is unchanged, so a pid that changed hands is read
//     again at once;
//   - where it does not, the entry is valid while the pid is alive
//     (kill(pid, 0)) and for at most TTL, which bounds how long a reused pid
//     could be taken for the old process.
//
// A read that was not an exec is never cached: it is already cheap and exact.
// An error is never cached, and it drops the pid's entry. The cache holds at
// most Max pids; past that the oldest entry is dropped.
//
// The exported fields are set by New and may be replaced only before the
// cache is first used.
type Cache struct {
	// Max bounds the cache. One entry is one restarted session whose new
	// process is still alive, so a few hundred is far above real use.
	Max int
	// TTL bounds an entry that has no fingerprint to check.
	TTL time.Duration
	// Fingerprint returns a cheap token for the process holding pid now that
	// changes when the pid changes hands, or ok=false when the OS gives none
	// without an exec.
	Fingerprint func(pid int) (string, bool)
	// Alive reports whether pid names a live process.
	Alive func(pid int) bool
	// Now is the clock.
	Now func() time.Time

	mu      sync.Mutex
	entries map[int]entry
}

type entry struct {
	start string
	// fingerprint is Fingerprint's value when start was read; hasFingerprint
	// is false when it could not be read then.
	fingerprint    string
	hasFingerprint bool
	readAt         time.Time
}

// New returns a Cache with the OS fingerprint, kill(pid, 0) liveness, the
// wall clock, at most 256 entries and a 30s TTL for unfingerprinted entries.
func New() *Cache {
	return &Cache{
		Max:         256,
		TTL:         30 * time.Second,
		Fingerprint: fingerprintOS,
		Alive:       alive,
		Now:         time.Now,
		entries:     map[int]entry{},
	}
}

// alive reports whether pid names a live process. EPERM means it exists but
// belongs to another user.
func alive(pid int) bool {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = proc.Signal(syscall.Signal(0))
	return err == nil || err == syscall.EPERM
}

// Read returns the start time of the process holding pid now: the cached
// value while it still names the same process, otherwise read's.
func (c *Cache) Read(pid int, read Reader) (string, error) {
	fingerprint, hasFingerprint := c.Fingerprint(pid)
	now := c.Now()

	c.mu.Lock()
	e, ok := c.entries[pid]
	c.mu.Unlock()
	if ok && c.validFor(e, pid, fingerprint, hasFingerprint, now) {
		return e.start, nil
	}

	start, viaExec, err := read(pid)

	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil || !viaExec {
		delete(c.entries, pid)
		return start, err
	}
	if _, exists := c.entries[pid]; !exists && len(c.entries) >= c.Max {
		c.evictOldestLocked()
	}
	c.entries[pid] = entry{
		start:          start,
		fingerprint:    fingerprint,
		hasFingerprint: hasFingerprint,
		readAt:         now,
	}
	return start, nil
}

// validFor reports whether e still names the process holding pid, given the
// fingerprint read now.
func (c *Cache) validFor(e entry, pid int, fingerprint string, hasFingerprint bool, now time.Time) bool {
	if e.hasFingerprint || hasFingerprint {
		// Exact check: both reads must have one, and they must match. A
		// fingerprint that could not be read now (the process is gone, say)
		// re-reads, as does an entry that had none.
		return e.hasFingerprint && hasFingerprint && e.fingerprint == fingerprint
	}
	age := now.Sub(e.readAt)
	return age >= 0 && age < c.TTL && c.Alive(pid)
}

func (c *Cache) evictOldestLocked() {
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

// Len returns the number of cached pids.
func (c *Cache) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}
