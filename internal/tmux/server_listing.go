package tmux

import (
	"maps"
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
	retired           map[string]time.Time // kills newer than the last complete listing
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
	listing := serverListings[path]
	if listing.observed.After(at) {
		return
	}
	// Other in-flight listings may still predate the same kills. Forget a
	// kill only when a newer complete listing supersedes it.
	for name, killed := range listing.retired {
		if killed.After(at) {
			delete(names, name)
		} else {
			delete(listing.retired, name)
		}
	}
	listing.names, listing.observed, listing.expires = names, at, at.Add(ttl)
	serverListings[path] = listing
	pruneServerListingsLocked(listing)
}

// No listing started before this cutoff could still protect a server.
func pruneServerListingsLocked(updated serverListing) {
	if len(serverListings) > 256 || len(updated.retired) > 256 {
		cutoff := time.Now().Add(-socketSessionCacheTTL)
		for key, listing := range serverListings {
			maps.DeleteFunc(listing.retired, func(_ string, at time.Time) bool { return at.Before(cutoff) })
			if listing.observed.Before(cutoff) && len(listing.retired) == 0 {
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

// A kill supersedes only its own name, even on a socket with no listing
// yet. It neither advances the listing timestamp nor renews its lifetime.
func retireListedSession(socket, name string) {
	path := serverPIDKey(SocketPathFor(socket))
	serverListingMu.Lock()
	defer serverListingMu.Unlock()
	listing := serverListings[path]
	delete(listing.names, name)
	if listing.retired == nil {
		listing.retired = make(map[string]time.Time)
	}
	listing.retired[name] = time.Now()
	serverListings[path] = listing
	pruneServerListingsLocked(listing)
}
