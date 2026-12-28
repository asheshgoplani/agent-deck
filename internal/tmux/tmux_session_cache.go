package tmux

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/logging"
)

// serverAlive tracks whether the tmux server is responsive.
// When the server is dead, all subprocess calls take ~3s to fail.
// This flag short-circuits expensive status loops to prevent UI freezes.
var (
	serverAliveMu   sync.RWMutex
	serverAliveVal  = true
	serverAliveTime time.Time
)

// IsServerAlive returns whether the tmux server was recently reachable.
// Result is cached for 5 seconds to avoid redundant checks.
func IsServerAlive() bool {
	serverAliveMu.RLock()
	if !serverAliveTime.IsZero() && time.Since(serverAliveTime) < 5*time.Second {
		alive := serverAliveVal
		serverAliveMu.RUnlock()
		return alive
	}
	serverAliveMu.RUnlock()

	ctx, cancel := context.WithTimeout(context.Background(), tmuxPollTimeout)
	defer cancel()
	out, err := commandCombinedOutput(tmuxExecContext(ctx, DefaultSocketName(), "list-sessions", "-F", "#{session_name}"))
	alive := err == nil || (!strings.Contains(string(out), "server exited") &&
		!strings.Contains(string(out), "lost server") &&
		ctx.Err() != context.DeadlineExceeded)

	// "no server running" with quick response is fine - server just has no sessions
	if err != nil && strings.Contains(string(out), "no server running") {
		alive = true
	}

	serverAliveMu.Lock()
	serverAliveVal = alive
	serverAliveTime = time.Now()
	serverAliveMu.Unlock()

	if !alive {
		perfLog.Warn("tmux_server_dead")
	}
	return alive
}

// Session cache - reduces subprocess spawns from O(n) to O(1) per tick
// Instead of calling `tmux has-session` and `tmux display-message` for each session,
// we call `tmux list-sessions` ONCE and cache both existence and activity timestamps
var (
	sessionCacheMu   sync.RWMutex
	sessionCacheData map[string]int64 // session_name -> activity_timestamp (0 if not in cache)
	sessionCacheTime time.Time
	// True only when the latest publish listed the default socket itself: retained or other-socket entries prove no absence.
	sessionCacheListsDefault bool
	// sessionCacheEpoch is the pollStateEpoch at publish time. The session
	// listing cache only answers from this snapshot while it still matches,
	// so a local start/kill/respawn invalidates it immediately.
	sessionCacheEpoch uint64
)

// sessionCacheTTL is the single TTL governing both sessionExistsFromCache
// and sessionActivityFromCache. 2 seconds = 4 ticks at 500ms. Both readers
// MUST consult this constant — splitting the TTL between them produces the
// "session is alive but has no activity" parity bug (#886 family).
const sessionCacheTTL = 2 * time.Second

// sessionCacheStale reports whether the shared session cache is past TTL
// or empty. Caller must hold sessionCacheMu (read or write). Centralizing
// the check ensures both existence and activity readers expire the cache
// together — see arch-review S2 for why two divergent in-line checks
// caused #886-class drift.
func sessionCacheStale() bool {
	return sessionCacheData == nil || time.Since(sessionCacheTime) > sessionCacheTTL
}

// RefreshSessionCache updates the cache of existing tmux sessions and their activity
// Call this ONCE per tick, then use Session.Exists() and Session.GetWindowActivity()
// which read from cache. This reduces 30+ subprocess spawns to just 1 per tick cycle.
//
// Tries PipeManager first (zero subprocess), falls back to subprocess.
//
// NOTE: We use window_activity (not session_activity) because window_activity updates
// when there's actual terminal output, while session_activity only updates on
// session-level events. This is critical for detecting when Claude is actively working.
func RefreshSessionCache() {
	finish := logging.TraceOp(perfLog, "refresh_session_cache", 100*time.Millisecond)
	defer finish()

	// Capture the poll generation before the listing is acquired. If this
	// process changes tmux session state while the listing is in flight, the
	// answer is obsolete and must not be published under the new generation
	// (a pre-kill listing trusted after the kill).
	acquiredEpoch := pollStateEpoch.Load()

	// Try control mode pipe first (zero subprocess)
	if pm := GetPipeManager(); pm != nil {
		if activities, windows, listed, err := pm.refreshAllActivitiesBySocket(); err == nil && len(activities) > 0 {
			// Publish under the cache lock so a generation bump cannot land
			// between the check and the writes.
			socketPaneCacheMu.Lock()
			if pollStateEpoch.Load() == acquiredEpoch {
				sessionCacheMu.Lock()
				sessionCacheData = activities
				sessionCacheTime = time.Now()
				sessionCacheListsDefault = listed[DefaultSocketName()]
				sessionCacheEpoch = acquiredEpoch
				sessionCacheMu.Unlock()

				windowCacheMu.Lock()
				windowCacheData = windows
				windowCacheTime = time.Now()
				windowCacheMu.Unlock()
			}
			socketPaneCacheMu.Unlock()
			return
		}
		// Pipe failed: log it so we can verify zero subprocess usage
		statusLog.Debug("refresh_cache_subprocess_fallback")
	}

	// Subprocess fallback: list-windows -a (3s timeout to prevent freeze when
	// server is dead), unless PrefetchInventory already listed it.
	socket := DefaultSocketName()
	started := time.Now()
	listingTTL := sessionCacheTTL
	listing, prefetched := takeInventory(socket, inventoryWindows)
	if prefetched && listing.epochSet {
		// The prefetched listing was acquired before this call. Validate its
		// publication against that acquisition generation, not a later one: a
		// local start/kill between the prefetch and this read must make it
		// obsolete.
		acquiredEpoch = listing.epoch
	}
	if !prefetched {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		cmd := tmuxExecContext(ctx, socket, "list-windows", "-a", "-F", listWindowsFormat)
		listing.out, listing.err = commandOutput(cmd)
		listing.expired = ctx.Err() != nil
		listing.at = time.Now()
	} else {
		// Order kills against the start of the command, but keep the
		// prefetched listing's original deadline relative to its answer.
		started = listing.at
		if !listing.started.IsZero() {
			started = listing.started
			listingTTL += listing.at.Sub(started)
		}
		// A prefetched listing is older than the moment it is read. A cache
		// already published from a newer listing (another refresh ran in
		// between) keeps its answer: the older one would bring back a
		// session killed, or drop one created, since.
		sessionCacheMu.RLock()
		newer := sessionCacheTime.After(listing.at)
		sessionCacheMu.RUnlock()
		if newer {
			return
		}
	}
	output, err := listing.out, listing.err
	if err != nil && !listing.expired && noteNoServer(socket, err) {
		return // ambiguous refusal: leave the old listing to expire
	}
	// "no server running" is an authoritative empty listing, not a failed
	// one. Caching it as invalid sent every session's status check to its
	// own has-session fork each pass (~37 forks/s with 492 dead rows).
	if err != nil && !listing.expired && isEmptyTmuxServerResult(err) {
		output, err = nil, nil
	}
	if err != nil {
		sessionCacheMu.Lock()
		sessionCacheData = nil
		sessionCacheTime = time.Time{}
		sessionCacheListsDefault = false
		sessionCacheEpoch = 0
		sessionCacheMu.Unlock()
		// A poller must not reuse a snapshot whose session cache is gone.
		forgetPollSnapshot()
		return
	}

	newSessionCache, newWindowCache := parseListWindowsOutput(string(output))

	// Stamped with the time tmux answered, so a prefetched listing expires
	// when its own command's would have. Server evidence is kept even if the
	// display publication is dropped (see mergeAndPublishSocketPaneCachesWith).
	recordServerListing(socket, newSessionCache, started, listingTTL)
	// Drop the publication if the generation changed while the listing was
	// acquired.
	socketPaneCacheMu.Lock()
	if pollStateEpoch.Load() == acquiredEpoch {
		sessionCacheMu.Lock()
		sessionCacheData = newSessionCache
		sessionCacheTime = listing.at
		sessionCacheListsDefault = socket == DefaultSocketName()
		sessionCacheEpoch = acquiredEpoch
		sessionCacheMu.Unlock()

		windowCacheMu.Lock()
		windowCacheData = newWindowCache
		windowCacheTime = listing.at
		windowCacheMu.Unlock()
	}
	socketPaneCacheMu.Unlock()
}

// listWindowsFormat is the `list-windows -a` format parseListWindowsOutput
// reads.
var listWindowsFormat = tmuxFmt("#{session_name}", "#{window_activity}", "#{window_index}", "#{window_id}", "#{window_name}")

// parseListWindowsOutput parses the output of `tmux list-windows -a` with the
// extended format tmuxFmt("#{session_name}", "#{window_activity}",
// "#{window_index}", "#{window_id}", "#{window_name}"). window_name is last
// so a tmuxFieldSep inside it survives SplitN.
// Returns session-level max activity and per-session window info.
func parseListWindowsOutput(output string) (map[string]int64, map[string][]WindowInfo) {
	sessionCache := make(map[string]int64)
	windowCache := make(map[string][]WindowInfo)

	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, tmuxFieldSep, 5)
		if len(parts) < 2 {
			continue
		}
		name := parts[0]
		var activity int64
		_, _ = fmt.Sscanf(parts[1], "%d", &activity)

		// Session-level: keep max activity
		if existing, ok := sessionCache[name]; !ok || activity > existing {
			sessionCache[name] = activity
		}

		// Window-level: only if we have index, id and name fields
		if len(parts) == 5 {
			var idx int
			_, _ = fmt.Sscanf(parts[2], "%d", &idx)
			windowCache[name] = append(windowCache[name], WindowInfo{
				Index:    idx,
				ID:       parts[3],
				Name:     parts[4],
				Activity: activity,
			})
		}
	}

	return sessionCache, windowCache
}

// RefreshExistingSessions is an alias for RefreshSessionCache for backwards compatibility
func RefreshExistingSessions() {
	RefreshSessionCache()
}

// HasSessionOnSocket probes for a session on an explicit tmux server. Pass
// Instance.TmuxSocketName (or Session.SocketName) verbatim; empty means the
// user's default server.
func HasSessionOnSocket(socketName, name string) bool {
	return tmuxSessionExistsOnSocket(socketName, name)
}

// Per-socket session cache — backs ExistsCached() for sessions that live on an
// ISOLATED socket (SocketName != DefaultSocketName()).
//
// The shared sessionCache above describes DefaultSocketName() only, and #755
// forbids answering an isolated-socket session from it (a same-named entry is a
// different session). PipeManager only holds control connections for wanted
// (focused/attached) sessions. So without this cache, ExistsCached() had no
// source of truth at all for an isolated-socket session and returned false on
// every tick forever — silently starving those sessions of EnsureConfigured /
// SyncSessionIDsToTmux and of COLORFGBG theme propagation.
//
// Refresh is stale-while-revalidate and keyed by SOCKET: one `list-sessions`
// subprocess per distinct socket per TTL, spawned on a background goroutine.
// Readers never block and never spawn — preserving the invariant that made
// ExistsCached() safe for loops that walk every session each tick. Socket count
// is O(1)-ish (a handful), never O(sessions), so this cannot recreate the
// subprocess storm.
const socketSessionCacheTTL = 5 * time.Second

type socketSessionsEntry struct {
	names       map[string]struct{}
	refreshedAt time.Time
	refreshing  bool
	warm        bool // a probe has completed at least once (success or failure)
	listed      bool // the last probe succeeded, so names is a real listing
}

var (
	socketSessionCacheMu sync.Mutex
	socketSessionCache   = map[string]*socketSessionsEntry{}

	// listSessionsOnSocket is a package var so tests can exercise the cache
	// without a live tmux server.
	listSessionsOnSocket = defaultListSessionsOnSocket
)

// ListSessionNamesOnSocket returns the set of live session names on one tmux
// socket using a SINGLE bounded `list-sessions`. It is the socket-complete
// alternative to probing each session with `has-session`: callers that need
// liveness for N sessions should group them by socket and call this once per
// distinct socket (O(sockets) subprocesses instead of O(sessions)).
//
// It always takes a fresh listing. Callers that need a fresh answer — the
// status pass, the reviver, and session cleanup — rely on this and must not
// see a stale set. Reuse is an explicit opt-in: call ListSessionNamesOnSocketReused
// with a maximum age when a caller can tolerate an answer up to that old.
//
// An error means the probe was indeterminate (timed out). Callers MUST treat
// that as "assume alive" — never as "no sessions" — or a briefly-wedged server
// will look like a pile of dead sessions. A successful probe returning an empty
// set is authoritative (server present, no sessions / no server running).
func ListSessionNamesOnSocket(socketName string) (map[string]struct{}, error) {
	// A caller may deliberately scope this result to a single sweep
	// (e.g. the reviver's confirm pass). Only cache publishers assign TTLs.
	return listSessionsOnSocket(strings.TrimSpace(socketName))
}

// ListSessionNamesOnSocketReused answers like ListSessionNamesOnSocket but
// first consults the bounded listing cache. A cached answer is returned only
// when it is no older than maxAge and was recorded under the current poll
// generation; otherwise a fresh `list-sessions` is taken and stored. maxAge <= 0
// disables reuse and always takes a fresh listing.
//
// This is the explicit reuse path for callers that can tolerate an answer up
// to maxAge old (e.g. idle background refreshes). Callers that need a fresh
// answer must keep calling ListSessionNamesOnSocket.
func ListSessionNamesOnSocketReused(socketName string, maxAge time.Duration) (map[string]struct{}, error) {
	socket := strings.TrimSpace(socketName)
	if maxAge <= 0 {
		return listSessionsOnSocket(socket)
	}
	// The default socket's session set was just published by the batched poll
	// snapshot (or RefreshSessionCache); reusing it avoids a second
	// `list-sessions` client on an idle refresh (#3657). The published epoch
	// must still match: a local start/kill/respawn bumps pollStateEpoch and
	// makes the old listing unusable immediately.
	if socket == DefaultSocketName() {
		if names, ok := sessionNamesFromPublishedCache(maxAge); ok {
			return names, nil
		}
	}
	key := sessionNamesCacheKey(socket)
	fp := pollStateFingerprint()
	if payload, ok := sessionNamesCache.get(key, fp, maxAge); ok {
		return decodeSessionNames(payload), nil
	}
	// Timestamp the entry with the acquisition start, not the store time, so
	// a slow list-sessions cannot renew its own freshness past maxAge.
	acquiredAt := pollCacheNow()
	names, err := listSessionsOnSocket(socket)
	if err != nil {
		return nil, err
	}
	sessionNamesCache.putAt(key, fp, encodeSessionNames(names), acquiredAt)
	return names, nil
}

// sessionNamesFromPublishedCache returns the default socket's own session-
// name set from the fresh published snapshot, or ok=false when the cache is
// cold, stale, from another server, predates a local state change, is older
// than maxAge, or the default socket has no published per-socket listing. It
// reads the default socket's per-socket entry (not the merged sessionCacheData)
// so a session on another socket cannot count as alive on the default socket.
func sessionNamesFromPublishedCache(maxAge time.Duration) (map[string]struct{}, bool) {
	socketPaneCacheMu.Lock()
	entry, ok := socketPaneCacheData[DefaultSocketName()]
	if !ok || entry.sessions == nil {
		socketPaneCacheMu.Unlock()
		return nil, false
	}
	names := make(map[string]struct{}, len(entry.sessions))
	for name := range entry.sessions {
		names[name] = struct{}{}
	}
	updatedAt, epoch := entry.updatedAt, entry.epoch
	socketPaneCacheMu.Unlock()

	// Validate against this socket entry's own metadata. A separate
	// RefreshSessionCache can refresh the global session cache without
	// touching this socket's rows; that must not make stale rows look fresh.
	if epoch != 0 {
		if epoch != pollStateEpoch.Load() {
			return nil, false
		}
	} else if updatedAt.IsZero() {
		// Legacy entry with no per-socket metadata at all: fall back to the
		// global publication proof.
		sessionCacheMu.RLock()
		fresh := !sessionCacheStale() && sessionCacheListsDefault && sessionCacheEpoch == pollStateEpoch.Load()
		updatedAt = sessionCacheTime
		sessionCacheMu.RUnlock()
		if !fresh {
			return nil, false
		}
	}
	if updatedAt.IsZero() {
		return nil, false
	}
	age := paneRefreshNow().Sub(updatedAt)
	if age > sessionCacheTTL {
		return nil, false
	}
	if maxAge > 0 && age > maxAge {
		return nil, false
	}
	return names, true
}

// defaultListSessionsOnSocket returns the set of session names on the given
// tmux socket via a single bounded `list-sessions`. A server with no sessions
// (or no server at all) is an empty set, not an error.
func defaultListSessionsOnSocket(socketName string) (map[string]struct{}, error) {
	ctx, cancel := context.WithTimeout(context.Background(), hasSessionProbeTimeout)
	defer cancel()

	started := time.Now() // before the client runs: a kill during it is newer
	out, err := commandOutput(tmuxExecContext(ctx, socketName, "list-sessions", "-F", listSessionsFormat))
	names, err := sessionNamesFromListing(socketName, tmuxListing{out: out, err: err, expired: ctx.Err() == context.DeadlineExceeded})
	if err == nil {
		// The names stay the caller's own; only the proof that a server runs
		// on this socket is shared (#3634).
		recordServerListing(socketName, names, started, socketSessionCacheTTL)
	}
	return names, err
}

// listSessionsFormat is the `list-sessions` format sessionNamesFromListing
// reads.
const listSessionsFormat = "#{session_name}"

// sessionNamesFromListing is the session-name set of a `list-sessions`
// listing on socketName, with ListSessionNamesOnSocket's error contract.
func sessionNamesFromListing(socketName string, l tmuxListing) (map[string]struct{}, error) {
	out, err := l.out, l.err
	if err != nil {
		// "no server running" / "no sessions" are legitimate empty results; any
		// other failure (timeout, exec error) is reported so the caller keeps
		// the previous entry instead of flapping every session to "gone".
		if l.expired {
			return nil, context.DeadlineExceeded
		}
		if noteNoServer(socketName, err) {
			return nil, err
		}
		if isEmptyTmuxServerResult(err) {
			return map[string]struct{}{}, nil
		}
		return nil, err
	}

	names := map[string]struct{}{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			names[line] = struct{}{}
		}
	}
	return names, nil
}

// isEmptyTmuxServerResult distinguishes tmux's expected empty-server exits
// from launch, permission, and other probe failures. exec.Cmd.Output stores
// the command's stderr on ExitError; err.Error() alone does not include it.
func isEmptyTmuxServerResult(err error) bool {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return false
	}
	stderr := strings.ToLower(strings.TrimSpace(string(exitErr.Stderr)))
	// "error connecting to <path> (<reason>)" is never an empty result, not
	// even for ENOENT: a missing socket file is indistinguishable from a live
	// server whose socket was unlinked (tmp cleaners) or that lives under
	// another TMUX_TMPDIR. Reporting it as empty would mark healthy sessions
	// absent, so it stays unknown. The prefix check also keeps a socket path
	// that merely contains "no server running" from matching below.
	if strings.HasPrefix(stderr, "error connecting to ") {
		return false
	}
	// A refused connect to a socket a server still holds is not an empty
	// server either: on macOS a busy, live server refuses (#3634). Reporting
	// it as empty would prove every session on the socket absent.
	if IsRefusedSocketDiagnostic(string(exitErr.Stderr)) {
		return false
	}
	return strings.Contains(stderr, "no server running") || strings.Contains(stderr, "no sessions")
}

// sessionExistsOnSocketCached answers "is <name> live on <socketName>?" from
// the per-socket cache, never blocking. On a cold or stale entry it kicks a
// single background refresh for that socket (at most one in flight per socket)
// and answers from whatever it currently knows: false when cold.
func sessionExistsOnSocketCached(socketName, name string) bool {
	exists, _ := sessionOnSocketFromCache(socketName, name)
	return exists
}

// sessionOnSocketFromCache is sessionExistsOnSocketCached plus whether a fresh listing backs the answer.
func sessionOnSocketFromCache(socketName, name string) (exists, fresh bool) {
	socket := strings.TrimSpace(socketName)

	socketSessionCacheMu.Lock()
	defer socketSessionCacheMu.Unlock()

	entry, ok := socketSessionCache[socket]
	if !ok {
		entry = &socketSessionsEntry{names: map[string]struct{}{}}
		socketSessionCache[socket] = entry
	}

	stale := !entry.warm || time.Since(entry.refreshedAt) > socketSessionCacheTTL
	if stale && !entry.refreshing {
		entry.refreshing = true
		// Snapshot the lister under the lock: the background goroutine must not
		// read the package var concurrently with a test swapping it.
		go refreshSocketSessionCache(socket, listSessionsOnSocket)
	}

	_, exists = entry.names[name]
	return exists, !stale && entry.listed
}

// refreshSocketSessionCache re-lists one socket off the caller's goroutine and
// replaces its entry. A probe error (timeout) leaves the previous name set in
// place so a briefly-wedged server does not flap every session to "not found";
// a successful probe is authoritative, including an empty result.
func refreshSocketSessionCache(socket string, list func(string) (map[string]struct{}, error)) {
	// A kill can finish while the listing is in flight.
	started := time.Now()
	names, err := list(socket)
	now := time.Now()
	if err == nil {
		recordServerListing(socket, names, started, socketSessionCacheTTL)
	}

	socketSessionCacheMu.Lock()
	defer socketSessionCacheMu.Unlock()

	entry, ok := socketSessionCache[socket]
	if !ok {
		entry = &socketSessionsEntry{names: map[string]struct{}{}}
		socketSessionCache[socket] = entry
	}
	entry.refreshing = false
	entry.refreshedAt = now
	entry.warm = true
	entry.listed = err == nil
	if err == nil {
		entry.names = names
	}
}

// ResetSocketSessionCacheForTest clears the per-socket cache between tests.
func ResetSocketSessionCacheForTest() {
	socketSessionCacheMu.Lock()
	defer socketSessionCacheMu.Unlock()
	socketSessionCache = map[string]*socketSessionsEntry{}
}

// sessionExistsFromCache checks if a session exists using the cached data
// Returns (exists, cacheValid) - if cache is stale/empty, cacheValid is false
func sessionExistsFromCache(name string) (bool, bool) {
	sessionCacheMu.RLock()
	defer sessionCacheMu.RUnlock()

	if sessionCacheStale() {
		return false, false
	}

	_, exists := sessionCacheData[name]
	return exists, true
}

// defaultSocketListingFromCache is sessionExistsFromCache, fresh only when the listing covered the default socket.
func defaultSocketListingFromCache(name string) (exists, fresh bool) {
	sessionCacheMu.RLock()
	defer sessionCacheMu.RUnlock()

	if sessionCacheStale() || !sessionCacheListsDefault {
		return false, false
	}
	_, exists = sessionCacheData[name]
	return exists, true
}

// forgetKilledSession removes only the named session from the evidence
// used by serverKnownRunning. Killing the last session normally exits tmux
// but leaves its socket behind. A subsequent restart must be able to start
// the first server again, while any surviving sessions still need -N.
func forgetKilledSession(socket, name string) {
	socket = strings.TrimSpace(socket)
	retireListedSession(socket, name)
	forgetNoServerProof(socket)

	socketSessionCacheMu.Lock()
	if entry := socketSessionCache[socket]; entry != nil {
		delete(entry.names, name)
	}
	socketSessionCacheMu.Unlock()
}

// registerSessionInCache adds a newly created session to the cache
// This prevents the race condition where a new session isn't found
// because the cache was refreshed before the session was created
func registerSessionInCache(name string) {
	// Capture the generation at the start of the local mutation so a
	// concurrent state change cannot make this stamp newer than the
	// operation it describes.
	ep := pollStateEpoch.Load()
	sessionCacheMu.Lock()
	defer sessionCacheMu.Unlock()

	// Initialize cache if nil
	if sessionCacheData == nil {
		sessionCacheData = make(map[string]int64)
	}

	// Add session with current time as activity
	sessionCacheData[name] = time.Now().Unix()
	sessionCacheEpoch = ep
}

// sessionActivityFromCache gets session activity timestamp from cache
// Returns (activity, cacheValid) - if cache is stale/empty, cacheValid is false
func sessionActivityFromCache(name string) (int64, bool) {
	sessionCacheMu.RLock()
	defer sessionCacheMu.RUnlock()

	if sessionCacheStale() {
		return 0, false
	}

	activity, exists := sessionCacheData[name]
	if !exists {
		return 0, false // Session not in cache (doesn't exist)
	}
	return activity, true
}
