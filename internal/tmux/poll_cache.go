package tmux

import (
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Bounded in-process caches for the remaining tmux polling (#3657).
//
// The poll snapshot in poll_snapshot.go answers the status sweep's session,
// window, pane and attached-client listings from one tmux client per poll.
// Three things still ran their own client on a cadence:
//
//   - ListSessionNamesOnSocket ran `list-sessions` even right after that
//     snapshot had listed every session;
//   - RefreshStatusBarImmediate ran `list-clients` before refreshing each
//     attached client's status line;
//   - the notification/key-binding paths re-applied the same tmux state.
//
// Each entry here carries a fingerprint of the state it was recorded for.
// A hit requires both a live TTL and an unchanged fingerprint, and explicit
// state changes (session start/kill/respawn, bind/unbind) bump the poll
// generation or invalidate the entry so a real change is visible on the next
// read instead of waiting out the TTL. Every cache is bounded so a process
// that sees many sockets or clients cannot grow its maps without limit.

// pollCacheNow is the clock every poll cache consults. Tests move it forward
// instead of sleeping.
var pollCacheNow = time.Now

type pollCacheEntry struct {
	fingerprint string
	payload     []byte
	at          time.Time
}

// pollCache is a small bounded key -> (fingerprint, payload) cache with a TTL.
type pollCache struct {
	mu         sync.Mutex
	ttl        time.Duration
	maxEntries int
	entries    map[string]pollCacheEntry
}

func newPollCache(ttl time.Duration, maxEntries int) *pollCache {
	if maxEntries <= 0 {
		maxEntries = 1
	}
	return &pollCache{
		ttl:        ttl,
		maxEntries: maxEntries,
		entries:    make(map[string]pollCacheEntry),
	}
}

// get returns a copy of key's payload only when the entry is no older than
// maxAge (capped at the cache TTL) and was recorded under fingerprint. An
// expired or mismatched entry is dropped so stale state cannot resurface after
// the caller records a new value.
func (c *pollCache) get(key, fingerprint string, maxAge time.Duration) ([]byte, bool) {
	if c == nil || c.ttl <= 0 {
		return nil, false
	}
	limit := c.ttl
	if maxAge > 0 && maxAge < limit {
		limit = maxAge
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	if pollCacheNow().Sub(e.at) >= limit || e.fingerprint != fingerprint {
		delete(c.entries, key)
		return nil, false
	}
	if e.payload == nil {
		return nil, true
	}
	out := make([]byte, len(e.payload))
	copy(out, e.payload)
	return out, true
}

// put stores a copy of payload under key and fingerprint, evicting the oldest
// entry when the cache is full. The entry is timestamped now; listings that
// take time to acquire should use putAt with their acquisition start time so
// a slow call cannot renew its own freshness.
func (c *pollCache) put(key, fingerprint string, payload []byte) {
	c.putAt(key, fingerprint, payload, pollCacheNow())
}

// putAt stores payload recorded at the given acquisition time.
func (c *pollCache) putAt(key, fingerprint string, payload []byte, at time.Time) {
	if c == nil {
		return
	}
	var cp []byte
	if payload != nil {
		cp = make([]byte, len(payload))
		copy(cp, payload)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.entries[key]; !exists && len(c.entries) >= c.maxEntries {
		var (
			oldestKey string
			oldestAt  time.Time
			found     bool
		)
		for k, e := range c.entries {
			if !found || e.at.Before(oldestAt) {
				oldestKey, oldestAt, found = k, e.at, true
			}
		}
		if found {
			delete(c.entries, oldestKey)
		}
	}
	c.entries[key] = pollCacheEntry{fingerprint: fingerprint, payload: cp, at: at}
}

func (c *pollCache) invalidate(key string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	delete(c.entries, key)
	c.mu.Unlock()
}

func (c *pollCache) clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.entries = make(map[string]pollCacheEntry)
	c.mu.Unlock()
}

// pollStateEpoch changes whenever this process changes tmux session state
// (start, kill, respawn, duplicate sweep). Cache entries record the epoch
// they were captured under, so a change invalidates every entry even inside
// its TTL.
var pollStateEpoch atomic.Uint64

func init() {
	// Zero is reserved as "unset" for test helpers that construct refresh
	// results without a generation. Real acquisitions must never be zero,
	// otherwise the very first refresh would skip the generation check in
	// mergeAndPublishSocketPaneCaches.
	pollStateEpoch.Store(1)
}

func pollStateFingerprint() string {
	return strconv.FormatUint(pollStateEpoch.Load(), 10)
}

const (
	// sessionNamesCacheTTL bounds a list-sessions answer for sockets other
	// than the default one (whose session set is already published by the
	// poll snapshot). Short enough that an external session change is picked
	// up within a poll cycle, while repeated passes in one process share it.
	sessionNamesCacheTTL = 2 * time.Second
	// sessionNamesCacheMaxEntries bounds the per-socket listing cache.
	sessionNamesCacheMaxEntries = 8
)

var sessionNamesCache = newPollCache(sessionNamesCacheTTL, sessionNamesCacheMaxEntries)

func sessionNamesCacheKey(socket string) string {
	// The same socket name can resolve under a different TMUX_TMPDIR/$TMUX
	// (tests and isolated servers do this); key by the resolved identity.
	return strings.TrimSpace(socket) + "\x00" + os.Getenv("TMUX_TMPDIR") + "\x00" + os.Getenv("TMUX")
}

func encodeSessionNames(names map[string]struct{}) []byte {
	sorted := make([]string, 0, len(names))
	for name := range names {
		sorted = append(sorted, name)
	}
	sort.Strings(sorted)
	return []byte(strings.Join(sorted, "\n"))
}

func decodeSessionNames(payload []byte) map[string]struct{} {
	names := make(map[string]struct{})
	for _, line := range strings.Split(string(payload), "\n") {
		if line != "" {
			names[line] = struct{}{}
		}
	}
	return names
}

// InvalidatePollCaches drops every cached poll/listing answer and makes the
// next poll take a fresh tmux snapshot. Exported for callers that mutate the
// tmux server outside the Session methods (sandbox create/kill, direct Exec).
func InvalidatePollCaches() {
	pollStateEpoch.Add(1)
	forgetPollSnapshot()
	sessionNamesCache.clear()
}

// noteSessionStateChanged invalidates the polling caches after this process
// changed tmux session state on socket.
func noteSessionStateChanged(socket string) {
	pollStateEpoch.Add(1)
	forgetPollSnapshot()
	sessionNamesCache.invalidate(sessionNamesCacheKey(socket))
}
