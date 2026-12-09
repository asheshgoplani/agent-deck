package tmux

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// One tmux client per socket for the listings a CLI status pass asks every
// socket for. A `list --json` pass used to start up to four clients per
// socket, one after the other: list-sessions (stopped-row liveness,
// session.CLIStatusCandidates), list-windows -a and list-panes -a (the cache
// warm-up of RefreshSessionCache and RefreshPaneInfoCache, default socket
// only) and list-clients (viewers). Each costs a fork, an exec and a server
// connection (3-5 ms); tmux runs `a ; b ; c` in one client, so
// PrefetchInventory asks for all of them at once and parks each listing
// here. The usual readers take their part (once) instead of starting their
// own client, and parse it, publish it and judge its errors exactly as they
// do their own output: same parsers, same TTLs (the caches are stamped with
// the time the listing was taken), same "unknown" for a failed or timed-out
// listing and the same authoritative empty answer for "no server running".
//
// A part that was never prefetched, was already taken or is older than
// inventoryMaxAge is not there, and the reader runs its own command as
// before, so a slow pass (the rewarm after a slow capture prime) still lists
// afresh.
type inventoryPart int

const (
	inventorySessions inventoryPart = iota // list-sessions
	inventoryWindows                       // list-windows -a (session cache)
	inventoryPanes                         // list-panes -a (pane-info cache)
	inventoryViewers                       // list-clients
	inventoryPartCount
)

// inventoryPrefix starts every line a part's -F format prints, so the
// combined output splits back into the parts. A tmux client with no attached
// client rewrites control bytes, newline included, to "_" (see tmuxFieldSep),
// so no field can start a line of its own and fake another part's prefix.
var inventoryPrefix = [inventoryPartCount]string{
	inventorySessions: "ad-s|",
	inventoryWindows:  "ad-w|",
	inventoryPanes:    "ad-p|",
	inventoryViewers:  "ad-c|",
}

// inventoryMaxAge is how long a prefetched part may wait for its reader. It
// is the session cache TTL: a session or pane listing published any older
// would already be stale.
const inventoryMaxAge = sessionCacheTTL

// tmuxListing is the outcome of one listing command: its stdout, its error,
// whether its deadline expired, and when it finished.
type tmuxListing struct {
	out     []byte
	err     error
	expired bool
	at      time.Time
}

var (
	inventoryMu sync.Mutex
	inventory   = map[string]map[inventoryPart]tmuxListing{}
)

// PrefetchInventory lists, with one tmux client per socket, what a listing
// pass is about to ask each of sockets: its sessions when sessionsOn reports
// the socket needs them (stopped rows), its viewers, and on the default
// socket the session and pane-info cache warm-up. Sockets are asked one
// after the other, as the separate listings were, so a socket never sees
// more than one of these clients at a time (#3089).
func PrefetchInventory(sockets []string, sessionsOn func(socket string) bool) {
	seen := map[string]bool{}
	for _, socket := range sockets {
		socket = strings.TrimSpace(socket)
		if seen[socket] {
			continue
		}
		seen[socket] = true
		parts := []inventoryPart{inventoryViewers}
		if sessionsOn != nil && sessionsOn(socket) {
			parts = append(parts, inventorySessions)
		}
		if socket == DefaultSocketName() && GetPipeManager() == nil {
			parts = append(parts, inventoryWindows, inventoryPanes)
		}
		prefetchInventory(socket, parts)
	}
}

// PrefetchCacheWarmInventory lists the default socket's windows and panes
// with one client for the RefreshSessionCache + RefreshPaneInfoCache pair
// that follows, unless PrefetchInventory already did. With a PipeManager the
// pair answers from its control pipes and nothing is listed here.
func PrefetchCacheWarmInventory() {
	if GetPipeManager() != nil {
		return
	}
	prefetchInventory(DefaultSocketName(), []inventoryPart{inventoryWindows, inventoryPanes})
}

// prefetchInventory runs one client for the parts of socket that are not
// already waiting, and parks what it learned.
func prefetchInventory(socket string, parts []inventoryPart) {
	socket = strings.TrimSpace(socket)
	inventoryMu.Lock()
	var missing []inventoryPart
	for _, part := range parts {
		if l, ok := inventory[socket][part]; !ok || time.Since(l.at) > inventoryMaxAge {
			missing = append(missing, part)
		}
	}
	inventoryMu.Unlock()
	if len(missing) == 0 {
		return
	}

	var args []string
	for i, part := range missing {
		if i > 0 {
			args = append(args, ";")
		}
		args = append(args, inventoryCommand(part)...)
	}
	ctx, cancel := context.WithTimeout(context.Background(), tmuxPollTimeout)
	defer cancel()
	out, err := commandOutput(tmuxExecContext(ctx, socket, args...))
	expired := err != nil && ctx.Err() != nil
	at := time.Now()

	var listings map[inventoryPart]tmuxListing
	switch {
	case err == nil:
		// Every command ran (tmux stops a sequence at the first failure).
		listings = splitInventoryOutput(out, missing, at)
	case expired || inventoryConnectFailed(err):
		// No command ran or none finished: each part fails exactly as its
		// own client would have, and its reader judges the error as before
		// (a timeout is unknown, "no server running" an empty server).
		listings = make(map[inventoryPart]tmuxListing, len(missing))
		for _, part := range missing {
			listings[part] = tmuxListing{err: err, expired: expired, at: at}
		}
	default:
		// A command in the sequence failed and the rest never ran, and the
		// output does not say which: park nothing, so each reader asks tmux
		// on its own as it did before.
		return
	}

	inventoryMu.Lock()
	defer inventoryMu.Unlock()
	if inventory[socket] == nil {
		inventory[socket] = map[inventoryPart]tmuxListing{}
	}
	for part, l := range listings {
		inventory[socket][part] = l
	}
}

// inventoryCommand is the tmux command of part, with its reader's -F format
// behind the part's line prefix.
func inventoryCommand(part inventoryPart) []string {
	pfx := inventoryPrefix[part]
	switch part {
	case inventorySessions:
		return []string{"list-sessions", "-F", pfx + listSessionsFormat}
	case inventoryWindows:
		return []string{"list-windows", "-a", "-F", pfx + listWindowsFormat}
	case inventoryPanes:
		return []string{"list-panes", "-a", "-F", pfx + listPanesFormat}
	default:
		return []string{"list-clients", "-F", pfx + viewerFormat}
	}
}

// splitInventoryOutput hands every line of a combined listing to the part
// whose prefix starts it, without the prefix, so each part's text is what
// its own command would have printed.
func splitInventoryOutput(out []byte, parts []inventoryPart, at time.Time) map[inventoryPart]tmuxListing {
	var text [inventoryPartCount]strings.Builder
	for _, line := range strings.Split(string(out), "\n") {
		for _, part := range parts {
			if rest, ok := strings.CutPrefix(line, inventoryPrefix[part]); ok {
				text[part].WriteString(rest)
				text[part].WriteByte('\n')
				break
			}
		}
	}
	listings := make(map[inventoryPart]tmuxListing, len(parts))
	for _, part := range parts {
		listings[part] = tmuxListing{out: []byte(text[part].String()), at: at}
	}
	return listings
}

// inventoryConnectFailed reports a client that never reached a server, so
// that every command of its sequence would have failed with the same error:
// tmux prints "no server running on <socket>" or "error connecting to
// <socket> (<reason>)" before it sends any command (client.c).
func inventoryConnectFailed(err error) bool {
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		return false
	}
	stderr := strings.TrimSpace(string(exitErr.Stderr))
	return strings.HasPrefix(stderr, "no server running on ") || strings.HasPrefix(stderr, "error connecting to ")
}

// takeInventory removes and returns socket's prefetched part, when one is
// waiting and young enough.
func takeInventory(socket string, part inventoryPart) (tmuxListing, bool) {
	socket = strings.TrimSpace(socket)
	inventoryMu.Lock()
	defer inventoryMu.Unlock()
	l, ok := inventory[socket][part]
	if !ok {
		return tmuxListing{}, false
	}
	delete(inventory[socket], part)
	if time.Since(l.at) > inventoryMaxAge {
		return tmuxListing{}, false
	}
	return l, true
}

// resetInventoryForTest drops every prefetched listing.
func resetInventoryForTest() {
	inventoryMu.Lock()
	defer inventoryMu.Unlock()
	inventory = map[string]map[inventoryPart]tmuxListing{}
}

// InventorySessionNames is ListSessionNamesOnSocket answered from the
// prefetched listing when PrefetchInventory left one for socketName.
func InventorySessionNames(socketName string) (map[string]struct{}, error) {
	if l, ok := takeInventory(socketName, inventorySessions); ok {
		return sessionNamesFromListing(socketName, l)
	}
	return ListSessionNamesOnSocket(socketName)
}

// InventoryViewers is ListAllViewers answered from the prefetched listing
// when PrefetchInventory left one for socketName.
func InventoryViewers(ctx context.Context, socketName string) (map[string][]Viewer, error) {
	if l, ok := takeInventory(socketName, inventoryViewers); ok {
		return viewersFromListing(l.out, l.err)
	}
	return ListAllViewers(ctx, socketName)
}
