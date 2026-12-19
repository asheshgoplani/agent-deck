package tmux

import (
	"sync"
	"time"
)

// A successful listing protects one server until its own deadline. This is
// independent of both the merged display cache and the set of sockets that
// the last refresh covered (which can prove a session absent). In particular
// retaining A in a refresh of B must neither drop A nor refresh its age.
type serverListing struct {
	names             map[string]struct{}
	observed, expires time.Time
}

var (
	serverListingMu sync.Mutex
	serverListings  = make(map[string]serverListing) // resolved socket path
)

// Only call this for a successful, socket-complete listing, including an
// authoritative empty one. Keep our own set so a kill never mutates a map
// shared with readers or a retained pane snapshot.
func recordServerListing[V any](socket string, sessions map[string]V, at time.Time, ttl time.Duration) {
	path := serverPIDKey(SocketPathFor(socket))
	names := make(map[string]struct{}, len(sessions))
	for name := range sessions {
		names[name] = struct{}{}
	}
	serverListingMu.Lock()
	defer serverListingMu.Unlock()
	if serverListings[path].observed.After(at) {
		return
	}
	serverListings[path] = serverListing{names: names, observed: at, expires: at.Add(ttl)}
	if len(serverListings) > 256 {
		now := time.Now()
		for key, listing := range serverListings {
			if now.Sub(listing.observed) > socketSessionCacheTTL {
				delete(serverListings, key)
			}
		}
	}
}

func hasListedSessions(path string) bool {
	serverListingMu.Lock()
	defer serverListingMu.Unlock()
	listing := serverListings[path]
	return len(listing.names) > 0 && time.Now().Before(listing.expires)
}

// A kill supersedes any older, prefetched listing without renewing the
// remaining sessions. A later successful listing can add the name again.
func retireListedSession(socket, name string) {
	path := serverPIDKey(SocketPathFor(socket))
	serverListingMu.Lock()
	defer serverListingMu.Unlock()
	listing := serverListings[path]
	delete(listing.names, name)
	listing.observed = time.Now()
	serverListings[path] = listing
}
