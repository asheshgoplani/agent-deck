package session

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/tmux"
)

// The reviver_tmux_wedge_suspected remedy (#3634).
//
// A failed listing on many sessions at once does not prove a socket was lost:
// a busy server gives the same answer with its socket intact. So the advice
// depends on what is verified for each socket the open circuits sit on:
//
//   - socket file present (or not checkable): the server is most likely busy;
//     wait and retry. No signal: SIGUSR1 makes tmux re-create its listener,
//     unlinking whatever occupies the path first.
//   - socket file missing (Lstat ENOENT) and the tmux server pid recorded from
//     that socket's own server still running: `kill -USR1 <that pid>` makes it
//     recreate the socket and brings every session back.
//   - socket file missing and no live recorded pid: say the pid is unknown and
//     name no command.
//
// It never advises killing tmux, and never picks processes by name.

const wedgeRemedyPrefix = "many sessions on one tmux server cannot be reached; reconnect/R cannot fix this. "

const wedgeRemedySuffix = "Do not stop the tmux server: that ends every session on it"

// noteSocket records the tmux socket an instance lives on, so a wedge warning
// can check that socket.
func (b *ReviveBreaker) noteSocket(id, socketName string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[id]
	if e == nil {
		e = &breakerEntry{lastSeen: b.now()}
		b.entries[id] = e
	}
	e.socket = strings.TrimSpace(socketName)
}

// wedgeRemedyLocked builds the remedy for the sockets of the open circuits.
// Caller holds b.mu.
func (b *ReviveBreaker) wedgeRemedyLocked() string {
	seen := map[string]bool{}
	var sockets []string
	for _, e := range b.entries {
		if e.circuitOpen && !seen[e.socket] {
			seen[e.socket] = true
			sockets = append(sockets, e.socket)
		}
	}
	sort.Strings(sockets)
	var sb strings.Builder
	sb.WriteString(wedgeRemedyPrefix)
	for _, socket := range sockets {
		sb.WriteString(wedgeSocketAdvice(socket))
	}
	sb.WriteString(wedgeRemedySuffix)
	return sb.String()
}

// wedgeSocketAdvice is the remedy sentence for one socket.
func wedgeSocketAdvice(socketName string) string {
	path := tmux.SocketPathFor(socketName)
	ls := "tmux ls"
	if socketName != "" {
		ls = "tmux -L " + socketName + " ls"
	}
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		return fmt.Sprintf("The socket %s still exists, so its tmux server is most likely busy, not gone: wait a minute, then retry (`%s`). ", path, ls)
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Sprintf("The socket %s could not be checked (%v): wait a minute, then retry (`%s`). ", path, err, ls)
	}
	pid, at, ok := tmux.RecordedServerPIDAt(socketName)
	switch {
	case !ok:
		return fmt.Sprintf("The socket %s is missing, and the tmux server pid for that socket is unknown (agent-deck never recorded one), so no recovery command can be named safely. ", path)
	case !processRunning(pid):
		return fmt.Sprintf("The socket %s is missing, and the tmux server pid recorded for that socket (%d) is no longer running: that server has exited, and there is nothing to signal. ", path, pid)
	}
	return fmt.Sprintf("The socket %s is missing, but the tmux server pid for that socket, %d (from that server's own answer %s ago), is still running: "+
		"`kill -USR1 %d` makes that server recreate its socket and brings its sessions back. Send it to that pid only, and only while the socket is missing. ",
		path, pid, time.Since(at).Round(time.Second), pid)
}

// processRunning reports whether pid exists and is this user's to signal
// (signal 0 delivers nothing).
func processRunning(pid int) bool {
	return pid > 0 && syscall.Kill(pid, 0) == nil
}
