package tmux

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
// afresh. A cache reader never lets a prefetched part replace a cache that
// was published from a newer listing.
type inventoryPart int

const (
	inventorySessions inventoryPart = iota // list-sessions
	inventoryWindows                       // list-windows -a (session cache)
	inventoryPanes                         // list-panes -a (pane-info cache)
	inventoryViewers                       // list-clients
	inventoryPartCount
)

// inventoryPartTag names each part in its line prefix (see inventoryPrefix).
var inventoryPartTag = [inventoryPartCount]string{
	inventorySessions: "s",
	inventoryWindows:  "w",
	inventoryPanes:    "p",
	inventoryViewers:  "c",
}

// inventoryPartFields is the fewest fields (tmuxFieldSep, or TAB for
// list-clients) a line of each part must have: the fewest its reader's
// parser uses a line with (parseListWindowsOutput 2, parseListPanesOutput
// 6, viewersFromListing 5). tmux prints every field of the format, so a
// shorter line is not one tmux printed for the part. The last field of
// some formats is free text and may hold more separators.
var inventoryPartFields = [inventoryPartCount]int{
	inventorySessions: 1,
	inventoryWindows:  2,
	inventoryPanes:    6,
	inventoryViewers:  5,
}

// inventoryPrefix starts every line part's -F format prints in the client
// that nonce belongs to, so the combined output splits back into its parts.
//
// tmux does not escape what a format prints: agent-deck runs every client
// with -u, and a UTF-8 client gets control bytes, newline included, as they
// are. pane_current_command is a pane process's argv[0], which the process
// chooses and which may hold a newline, so a pane can print a line of its
// own into the list-panes part. A fixed prefix would let that line pass for
// another part (a session in the session cache, a viewer). The nonce is
// fresh random bytes for every client and appears nowhere before tmux
// prints it, so a pane process cannot have put it in its argv[0] in
// advance; and splitInventoryOutput rejects the whole inventory when any
// line lacks the nonce prefix of a requested part, so the line a newline
// starts is not dropped silently either: the readers then run their own
// commands, where such a line can only garble the listing it came from, as
// before.
func inventoryPrefix(nonce string, part inventoryPart) string {
	return "ad-" + nonce + "-" + inventoryPartTag[part] + "|"
}

// inventoryNonce is a fresh random nonce for one inventory client, or false
// when the system has no randomness to give (then nothing is prefetched).
func inventoryNonce() (string, bool) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", false
	}
	return hex.EncodeToString(b[:]), true
}

// inventoryMaxAge is how long a prefetched part may wait for its reader.
// RefreshSessionCache and RefreshPaneInfoCache stamp their caches with the
// time tmux answered (the data is that old), and the caches expire after
// sessionCacheTTL (2s). The status pass that reads them lists again only
// when its capture prime ran longer than 1s (cliStatusRewarmAfter in
// internal/session, measured from the prime's start), so it counts on a
// cache published at least 1s before expiry plus a margin for the rows
// read after the prime. 500ms keeps 1.5s of the TTL: a part that waited
// longer (a slow host, other sockets' inventory clients in front of it) is
// not used, and its reader lists afresh as it did before the inventory.
const inventoryMaxAge = 500 * time.Millisecond

// tmuxListing is the outcome of one listing command: its stdout, its error,
// whether its deadline expired, when it finished, and the poll generation it
// was acquired under. epochSet distinguishes a real zero generation from a
// test-constructed listing that did not capture one. Prefetch also records
// the start so a kill during the command can supersede an individual row.
type tmuxListing struct {
	out      []byte
	err      error
	expired  bool
	at       time.Time
	started  time.Time
	epoch    uint64
	epochSet bool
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

	nonce, ok := inventoryNonce()
	if !ok {
		return
	}
	var args []string
	for i, part := range missing {
		if i > 0 {
			args = append(args, ";")
		}
		args = append(args, inventoryCommand(nonce, part)...)
	}
	// One deadline for the whole client: tmuxPollTimeout (3s), the bound the
	// list-windows and list-panes warm-up always had. It replaces the
	// list-sessions probe's own hasSessionProbeTimeout (2s) and the caller's
	// context of list-clients (none in a listing pass), so those two now
	// wait up to 3s. When it expires, every part gets the timeout and stays
	// unknown, as each listing did on its own timeout; nothing is retried,
	// so a slow server is never asked by more than this one client at a
	// time (#3089).
	ctx, cancel := context.WithTimeout(context.Background(), tmuxPollTimeout)
	defer cancel()
	// Capture the generation before the listing is acquired: a local
	// start/kill while it is in flight must make the result unpublishable.
	acquiredEpoch := pollStateEpoch.Load()
	started := time.Now()
	out, err := commandOutput(tmuxExecContext(ctx, socket, args...))
	expired := err != nil && ctx.Err() != nil
	at := time.Now()

	var listings map[inventoryPart]tmuxListing
	switch {
	case err == nil:
		// Every command ran (tmux stops a sequence at the first failure).
		// Output that does not split cleanly parks nothing, like a failed
		// command below.
		var ok bool
		if listings, ok = splitInventoryOutput(out, nonce, missing, at); !ok {
			statusLog.Debug("inventory_output_rejected", "socket", socket)
			return
		}
		for part, l := range listings {
			l.epoch = acquiredEpoch
			l.epochSet = true
			listings[part] = l
		}
	case expired || inventoryConnectFailed(err):
		// No command ran or none finished: each part fails exactly as its
		// own client would have, and its reader judges the error as before
		// (a timeout is unknown, "no server running" an empty server).
		listings = make(map[inventoryPart]tmuxListing, len(missing))
		for _, part := range missing {
			listings[part] = tmuxListing{err: err, expired: expired, at: at, epoch: acquiredEpoch, epochSet: true}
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
		l.started = started
		inventory[socket][part] = l
	}
}

// inventoryCommand is the tmux command of part, with its reader's -F format
// behind the part's line prefix for nonce.
func inventoryCommand(nonce string, part inventoryPart) []string {
	pfx := inventoryPrefix(nonce, part)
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
// whose prefix (for nonce) starts it, without the prefix, so each part's
// text is what its own command would have printed. It reports false, and
// nothing is to be used, when any line is not a whole line of a requested
// part: no prefix of this client's nonce (the rest of a field that held a
// newline, or a forged line), the prefix of a part that was not asked for,
// or fewer fields than the part's format prints.
func splitInventoryOutput(out []byte, nonce string, parts []inventoryPart, at time.Time) (map[inventoryPart]tmuxListing, bool) {
	text := strings.TrimSuffix(string(out), "\n")
	var parted [inventoryPartCount]strings.Builder
	if text != "" {
		for _, line := range strings.Split(text, "\n") {
			matched := false
			for _, part := range parts {
				rest, ok := strings.CutPrefix(line, inventoryPrefix(nonce, part))
				if !ok {
					continue
				}
				sep := tmuxFieldSep
				if part == inventoryViewers {
					sep = "\t"
				}
				if strings.Count(rest, sep)+1 < inventoryPartFields[part] {
					return nil, false
				}
				parted[part].WriteString(rest)
				parted[part].WriteByte('\n')
				matched = true
				break
			}
			if !matched {
				return nil, false
			}
		}
	}
	listings := make(map[inventoryPart]tmuxListing, len(parts))
	for _, part := range parts {
		listings[part] = tmuxListing{out: []byte(parted[part].String()), at: at}
	}
	return listings, true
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
