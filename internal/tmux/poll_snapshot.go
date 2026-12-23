package tmux

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Batched poll snapshot (#3419 follow-up).
//
// A headless `agent-deck web` has no attached or focused session, so it holds
// no control pipe, and three periodic pollers each started tmux clients of
// their own on the default socket:
//
//   - the Home status sweep (every 2 s): list-windows -a and list-panes -a;
//   - the web menu pass (every 2 s per open menu stream): list-panes -a;
//   - the live-pipe reconciler (every 500 ms): list-clients.
//
// At 55 quiet sessions that was about 3.6 tmux clients a second, none of
// them per session. takePollSnapshot answers all three from ONE tmux client
// per refresh by chaining the listings in a single command sequence:
//
//	list-windows -a -F W ; display-message -p MARK0 ; list-panes -a -F P ;
//	display-message -p MARK1 ; list-clients -F C ; display-message -p MARK2
//
// and publishes every cache they feed at once: session existence and
// activity, the window list, pane title/command/dead state, per-window tools,
// the attached-client list and the server-alive flag. A poller that finds a
// snapshot started recently enough reuses it instead of starting a client.
//
// The snapshot only replaces the subprocess path. When this process holds a
// live control pipe the pollers keep reading through it (no subprocess at
// all), exactly as before. Callers that must see the server's state after a
// change they just made (a kill, a create, an attach return) keep calling
// the unbatched refreshes, which do not reuse anything.

const (
	// PollCacheReuseAge is how old a snapshot the status sweep accepts. It
	// stays well inside sessionCacheTTL (2 s) so per-session readers later in
	// the same sweep still find the session cache valid instead of probing
	// tmux one session at a time.
	PollCacheReuseAge = time.Second
	// AttachedReuseAge is how old an attached-client list the live-pipe
	// reconciler accepts from a snapshot. It is longer than the 2 s period of
	// the sweep and the menu pass, so the reconciler (every 500 ms) normally
	// reads their snapshots and starts no client of its own. A session
	// attached from another terminal gets its control pipe at most this much
	// later.
	AttachedReuseAge = 3 * time.Second
	// pollSnapshotTimeout bounds the batched client, like the 3 s cap of the
	// single listings it replaces.
	pollSnapshotTimeout = 3 * time.Second
)

// pollSnapshotRun runs the batched tmux client. A package var so tests can
// count and shape batches without a tmux server.
var pollSnapshotRun = func(ctx context.Context, socketName string, args []string) ([]byte, error) {
	return commandOutput(tmuxExecContext(ctx, socketName, args...))
}

var (
	// pollSnapshotMu serializes snapshots: a poller that arrives while one is
	// running waits for it and then reuses it instead of starting another
	// client. Lock order: pollSnapshotMu, then socketPaneCacheMu and the
	// session, pane, window and window-tool cache locks.
	pollSnapshotMu sync.Mutex
	// pollSnapshotSocket and pollSnapshotStart describe the last snapshot that
	// was published: the socket it listed and when its tmux client started.
	// A zero start means there is none to reuse (never taken, failed, or the
	// caches it filled were invalidated since).
	pollSnapshotSocket string
	pollSnapshotStart  time.Time
	// pollSnapshotAttached is the attached (non-control) session list of the
	// last published snapshot.
	pollSnapshotAttached []string
	// pollSnapshotClientNames are the attached client names (the status line
	// refresh target) and whether the listing format actually reported them.
	// A legacy/fake two-field output leaves known=false so callers fall back
	// to their own list-clients instead of assuming nobody is attached.
	pollSnapshotClientNames      []string
	pollSnapshotClientNamesKnown bool
	// pollSnapshotFailSocket, pollSnapshotFailStart and pollSnapshotFailErr
	// record the last listing that failed with a tmux error (a timeout on a
	// wedged server, say). A poller that waited behind it and accepts its
	// start time gets the same error instead of starting another client, so
	// pollers queued on the lock do not each spend their own timeout.
	pollSnapshotFailSocket string
	pollSnapshotFailStart  time.Time
	pollSnapshotFailErr    error
)

// errPollSnapshotShape reports output that does not have the three marked
// sections; the caller falls back to the separate listings.
var errPollSnapshotShape = fmt.Errorf("batched tmux listing returned an unexpected shape")

// errPollSnapshotRejected reports that a batched listing answered but its
// publication was dropped because the poll generation changed while it was
// being acquired. The snapshot is not marked fresh, so the next poller lists
// tmux again instead of reusing stale data.
var errPollSnapshotRejected = fmt.Errorf("batched tmux listing was rejected as obsolete")

// forgetPollSnapshot drops the reuse record so the next poller lists tmux
// again. Called when the caches the snapshot filled are invalidated.
func forgetPollSnapshot() {
	pollSnapshotMu.Lock()
	pollSnapshotStart = time.Time{}
	pollSnapshotAttached = nil
	pollSnapshotClientNames = nil
	pollSnapshotClientNamesKnown = false
	pollSnapshotFailErr = nil
	pollSnapshotMu.Unlock()
}

// forgetPollSnapshotLocked is forgetPollSnapshot for a caller that already
// holds pollSnapshotMu.
func forgetPollSnapshotLocked() {
	pollSnapshotStart = time.Time{}
	pollSnapshotAttached = nil
	pollSnapshotClientNames = nil
	pollSnapshotClientNamesKnown = false
}

// pollSnapshotFreshLocked reports whether the last snapshot listed socket and
// started at or after notBefore. Caller holds pollSnapshotMu.
func pollSnapshotFreshLocked(socket string, notBefore time.Time) bool {
	return !pollSnapshotStart.IsZero() && pollSnapshotSocket == socket && !pollSnapshotStart.Before(notBefore)
}

// takePollSnapshot makes sure the default socket's session, window, pane,
// window-tool and attached-client caches come from a batched listing that
// started at or after notBefore, starting one tmux client when the last
// snapshot is older. keepOtherSockets is passed to the per-socket pane cache
// merge (see mergeAndPublishSocketPaneCaches) when a new snapshot is
// published.
//
// An error means nothing was published by this call: errPollSnapshotShape
// for output the parser does not recognise (the caller should fall back to
// the separate listings) or the tmux error. An ambiguous refusal leaves
// the last successful listing to expire. Other failures clear the caches.
func takePollSnapshot(notBefore time.Time, keepOtherSockets bool) error {
	socket := DefaultSocketName()
	pollSnapshotMu.Lock()
	defer pollSnapshotMu.Unlock()
	if pollSnapshotFreshLocked(socket, notBefore) {
		return nil
	}
	if pollSnapshotFailErr != nil && pollSnapshotFailSocket == socket && !pollSnapshotFailStart.Before(notBefore) {
		return pollSnapshotFailErr
	}

	start := time.Now()
	acquiredAt := paneRefreshNow()
	acquiredEpoch := pollStateEpoch.Load()
	marker := pollSnapshotMarker()
	windowsFmt := tmuxFmt("#{session_name}", "#{window_activity}", "#{window_index}", "#{window_id}", "#{window_name}")
	panesFmt := tmuxFmt("#{session_name}", "#{window_activity}", "#{pane_current_command}", "#{pane_dead}", "#{window_index}", "#{pane_index}", "#{pane_title}")
	// The session name goes last: it is the field that can contain a
	// tmuxFieldSep on a shared server; client_name is a tty path.
	clientsFmt := tmuxFmt("#{client_control_mode}", "#{client_name}", "#{session_name}")
	args := []string{
		"list-windows", "-a", "-F", windowsFmt, ";",
		"display-message", "-p", marker + "0", ";",
		"list-panes", "-a", "-F", panesFmt, ";",
		"display-message", "-p", marker + "1", ";",
		"list-clients", "-F", clientsFmt, ";",
		"display-message", "-p", marker + "2",
	}
	ctx, cancel := context.WithTimeout(context.Background(), pollSnapshotTimeout)
	out, err := pollSnapshotRun(ctx, socket, args)
	timedOut := ctx.Err() != nil
	cancel()

	var windowsOut, panesOut, clientsOut string
	refused := err != nil && !timedOut && noteNoServer(socket, err)
	switch {
	case err != nil && !timedOut && !refused && isEmptyTmuxServerResult(err):
		// No server, or a server with no sessions: an authoritative empty
		// listing, exactly as the single listings treat it.
	case err != nil:
		statusLog.Debug("poll_snapshot_failed", "error", err)
		forgetPollSnapshotLocked()
		pollSnapshotFailSocket, pollSnapshotFailStart, pollSnapshotFailErr = socket, start, err
		if !refused {
			invalidateSessionAndPaneCaches()
			invalidateWindowCache()
		}
		return err
	default:
		sections := splitCaptureBatch(string(out), marker, 3)
		if len(sections) != 3 {
			statusLog.Debug("poll_snapshot_unexpected_output")
			forgetPollSnapshotLocked()
			return errPollSnapshotShape
		}
		windowsOut, panesOut, clientsOut = sections[0], sections[1], sections[2]
	}

	_, windows := parseListWindowsOutput(windowsOut)
	sessions, panes, tools := parseListPanesWithActivityOutput(panesOut)
	attached, clientNames, namesKnown := parseAttachedClientEntries(clientsOut)

	if !mergeAndPublishSocketPaneCachesWith(map[string]SocketPaneRefreshResult{
		socket: {
			observedAt:       start,
			Sessions:         sessions,
			Panes:            panes,
			WindowTools:      tools,
			AcquiredEpoch:    acquiredEpoch,
			AcquiredEpochSet: true,
			AcquiredAt:       acquiredAt,
		},
	}, keepOtherSockets, false, func() {
		now := time.Now()
		windowCacheMu.Lock()
		windowCacheData = windows
		windowCacheTime = now
		windowCacheMu.Unlock()

		// The listing answered, so the server is up; IsServerAlive need not
		// start a client of its own to find that out.
		serverAliveMu.Lock()
		serverAliveVal = true
		serverAliveTime = now
		serverAliveMu.Unlock()

		pollSnapshotSocket = socket
		pollSnapshotStart = start
		pollSnapshotAttached = attached
		pollSnapshotClientNames = clientNames
		pollSnapshotClientNamesKnown = namesKnown
		pollSnapshotFailErr = nil
	}) {
		// The publication was rejected (the generation changed while the
		// listing was acquired). Do not mark this snapshot fresh: the data is
		// stale and a later poller must take a new listing.
		forgetPollSnapshotLocked()
		return errPollSnapshotRejected
	}

	return nil
}

// invalidateWindowCache clears the window list so a failed refresh never
// leaves it looking fresh.
func invalidateWindowCache() {
	windowCacheMu.Lock()
	windowCacheData = nil
	windowCacheTime = time.Time{}
	windowCacheMu.Unlock()
}

// parseAttachedClients parses list-clients output in the format
// tmuxFmt("#{session_name}", "#{client_control_mode}") and returns the
// sessions that have a client that is not a control-mode client.
func parseAttachedClients(output string) []string {
	sessions, _, _ := parseAttachedClientEntries(output)
	return sessions
}

// parseAttachedClientEntries parses list-clients output carrying
// tmuxFmt("#{client_control_mode}", "#{client_name}", "#{session_name}") (or
// the older two-field session|control form). The session name goes last
// because it is the field that may contain tmuxFieldSep; client_name is a tty
// path and sits in the middle. It reports whether every non-empty line carried
// the client-name field; an empty listing counts as known (nobody attached).
func parseAttachedClientEntries(output string) (sessions, clientNames []string, namesKnown bool) {
	namesKnown = true
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return nil, nil, true
	}
	for _, line := range strings.Split(trimmed, "\n") {
		parts := strings.SplitN(line, tmuxFieldSep, 3)
		if len(parts) == 2 {
			// Older two-field listing: session|control_mode. It carries no
			// client name, so the status-bar refresh must list clients itself.
			namesKnown = false
			if parts[0] == "" {
				continue
			}
			if parts[1] == "1" {
				continue
			}
			sessions = append(sessions, parts[0])
			continue
		}
		if len(parts) < 3 || parts[2] == "" {
			namesKnown = false
			continue
		}
		// Reject entries that do not start with the control-mode field rather
		// than guessing where a separator inside an old-order session name is.
		if parts[0] != "0" && parts[0] != "1" {
			namesKnown = false
			continue
		}
		if parts[1] == "" {
			namesKnown = false
		}
		// Skip control mode clients.
		if parts[0] == "1" {
			continue
		}
		sessions = append(sessions, parts[2])
		if parts[1] != "" {
			clientNames = append(clientNames, parts[1])
		}
	}
	return sessions, clientNames, namesKnown
}

// pollSnapshotMarker is a per-call random delimiter no listing will contain
// by accident.
func pollSnapshotMarker() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "agentdeck-poll-" + strconv.FormatInt(time.Now().UnixNano(), 36) + "-"
	}
	return "agentdeck-poll-" + hex.EncodeToString(b[:]) + "-"
}

// noAlivePipes reports whether this process holds no live control pipe, so
// every listing would otherwise start a tmux client.
func noAlivePipes() bool {
	pm := GetPipeManager()
	return pm == nil || pm.ConnectedCount() == 0
}

// RefreshPollCaches is the periodic status sweep's refresh of the session,
// window, pane and window-tool caches. With a live control pipe it reads
// through the pipe as RefreshSessionCache and RefreshPaneInfoCache do.
// Without one it reuses a batched snapshot started within maxAge, or takes a
// new one: one tmux client for all four caches instead of two, shared with
// the web menu pass and the live-pipe reconciler.
func RefreshPollCaches(maxAge time.Duration) {
	if noAlivePipes() {
		err := takePollSnapshot(time.Now().Add(-maxAge), false)
		if err != errPollSnapshotShape {
			return
		}
	}
	RefreshSessionCache()
	RefreshPaneInfoCache()
}

// pollSnapshotClientNamesWithin returns the attached client names from the
// last batched snapshot when it is fresh enough and reported them. The status
// bar refresh uses it so a bar change does not fork a second list-clients
// client right after the sweep's snapshot listed the clients (#3657).
func pollSnapshotClientNamesWithin(notBefore time.Time) ([]string, bool) {
	socket := DefaultSocketName()
	pollSnapshotMu.Lock()
	defer pollSnapshotMu.Unlock()
	if !pollSnapshotFreshLocked(socket, notBefore) || !pollSnapshotClientNamesKnown {
		return nil, false
	}
	// An empty list may predate a client that attached after the snapshot;
	// the immediate refresh must list clients itself rather than return
	// without sending the new client its refresh command.
	if len(pollSnapshotClientNames) == 0 {
		return nil, false
	}
	return append([]string(nil), pollSnapshotClientNames...), true
}

// GetAttachedSessionsOnSocketsWithin is GetAttachedSessionsOnSockets for a
// periodic caller that accepts an answer up to maxAge old. Per socket it asks
// a live control pipe on that socket first (no subprocess); otherwise, on the
// default socket of a process with no live pipe, it reads the attached list
// of a batched snapshot started within maxAge, taking one if needed (which
// refreshes the other caches too); otherwise it runs list-clients as before.
func GetAttachedSessionsOnSocketsWithin(maxAge time.Duration, sockets ...string) []string {
	socketSeen := make(map[string]bool, len(sockets)+1)
	nameSeen := map[string]bool{}
	var out []string
	for _, sock := range append([]string{DefaultSocketName()}, sockets...) {
		sock = strings.TrimSpace(sock)
		if socketSeen[sock] {
			continue
		}
		socketSeen[sock] = true
		names, err := attachedSessionsWithin(sock, maxAge)
		if err != nil {
			continue
		}
		for _, n := range names {
			if !nameSeen[n] {
				nameSeen[n] = true
				out = append(out, n)
			}
		}
	}
	return out
}

func attachedSessionsWithin(socket string, maxAge time.Duration) ([]string, error) {
	if pm := GetPipeManager(); pm != nil {
		if names, err := pm.AttachedSessionsViaPipe(socket); err == nil {
			return names, nil
		}
	}
	if socket == DefaultSocketName() && noAlivePipes() {
		err := takePollSnapshot(time.Now().Add(-maxAge), false)
		if err == nil {
			pollSnapshotMu.Lock()
			defer pollSnapshotMu.Unlock()
			if pollSnapshotFreshLocked(socket, time.Now().Add(-maxAge)) {
				return append([]string(nil), pollSnapshotAttached...), nil
			}
		} else if err != errPollSnapshotShape {
			// The server did not answer the batch; a list-clients of its own
			// would only add another timeout to this tick.
			return nil, err
		}
	}
	return attachedSessionsOnSocket(socket)
}
