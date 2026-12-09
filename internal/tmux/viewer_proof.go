package tmux

import (
	"strings"
	"sync"
	"time"
)

// Proof that nobody is attached to a server, taken from the session listing
// a status pass already runs, so the listing that follows it can print
// "viewers: []" without its own list-clients client.
//
// RefreshSessionCache's `list-windows -a` prints, after each window's
// fields, the tmux version and whether the window's session has any client
// at all (viewerProofFormat). session_attached_list names every client whose
// session is that session, with no flag filtering: exactly the clients
// `list-clients` prints for it (cmd-list-clients.c), control-mode pipes and
// suspended clients included. session_attached is not used: it leaves out
// suspended clients, which list-clients still lists. When every line says
// "none" on a tmux that knows session_attached_list (3.1 and later; older
// servers expand the unknown name to an empty string, which would read as
// "none"), no session has a client and every viewer listing of that server
// would be empty. Anything else (a client on any session, an unknown or
// unparsable version, a line without the fields, a failed or pipe-served
// refresh) proves nothing and the caller asks list-clients as before.
//
// A client that attaches after the listing is not seen. list-clients has
// the same race between its answer and the printed output; the proof only
// widens it to the time between the cache warm-up and the viewer lookup of
// one pass, which viewerProofMaxAge bounds.

// viewerProofFormat is appended to the list-windows format.
var viewerProofFormat = tmuxFmt("#{version}", "#{?session_attached_list,1,0}")

// viewerProofMaxAge is how old a proof may be when a listing uses it. It is
// the CLI status pass's re-warm threshold (cliStatusRewarmAfter in
// internal/session): a pass whose batched capture outlasts it lists the
// sessions again, which renews the proof.
const viewerProofMaxAge = time.Second

var (
	viewerProofMu     sync.Mutex
	viewerProofSocket string
	viewerProofAt     time.Time // zero: no proof
)

// forgetNoViewersProof drops the current proof.
func forgetNoViewersProof() {
	viewerProofMu.Lock()
	viewerProofAt = time.Time{}
	viewerProofMu.Unlock()
}

// proveNoViewers records that a listing of socket just showed no client on
// any session.
func proveNoViewers(socket string) {
	viewerProofMu.Lock()
	viewerProofSocket = socket
	viewerProofAt = time.Now()
	viewerProofMu.Unlock()
}

// NoViewersProven reports whether a session listing of socketName within
// viewerProofMaxAge showed that no client is attached to any of its sessions,
// so ListAllViewers would answer an empty map. false means unknown: ask
// list-clients.
func NoViewersProven(socketName string) bool {
	viewerProofMu.Lock()
	defer viewerProofMu.Unlock()
	if viewerProofAt.IsZero() || viewerProofSocket != socketName {
		return false
	}
	age := time.Since(viewerProofAt)
	return age >= 0 && age <= viewerProofMaxAge
}

// splitViewerProof removes the viewerProofFormat fields from every line of a
// list-windows output and reports whether they prove that no session has a
// client. An empty listing (no server, no sessions) proves it too. A line
// with fewer fields than the format prints is kept as it is and proves
// nothing.
func splitViewerProof(output string) (windows string, nobody bool) {
	nobody = true
	var b strings.Builder
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		if line == "" {
			continue
		}
		// session, activity, index, id, name (which may itself contain the
		// separator), version, attached: the last two fields are ours.
		cut := -1
		if strings.Count(line, tmuxFieldSep) >= 6 {
			if i := strings.LastIndex(line, tmuxFieldSep); i >= 0 {
				if j := strings.LastIndex(line[:i], tmuxFieldSep); j >= 0 {
					cut = j
					if line[i+1:] != "0" || !hasSessionAttachedList(line[j+1:i]) {
						nobody = false
					}
				}
			}
		}
		if cut < 0 {
			nobody = false
			cut = len(line)
		}
		b.WriteString(line[:cut])
		b.WriteByte('\n')
	}
	return b.String(), nobody
}

// hasSessionAttachedList reports whether a tmux of version ver (as #{version}
// prints it) knows the session_attached_list format (tmux 3.1 and later).
// Versions it cannot parse ("next-3.7", "master") count as not knowing it.
func hasSessionAttachedList(ver string) bool {
	major, minor, _, ok := splitTmuxVersion(ver)
	if !ok {
		return false
	}
	return major > 3 || (major == 3 && minor >= 1)
}
