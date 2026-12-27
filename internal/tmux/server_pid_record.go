package tmux

import (
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Server pids by socket path (#3634).
//
// When a refused connect made tmux unlink a busy server's socket, that server
// keeps running with every session, and `kill -USR1 <its pid>` makes it
// recreate the socket. Once the socket is gone, nothing can ask the server for
// its pid any more, so agent-deck keeps the pid each server printed (#{pid})
// in an answer it already runs for other reasons, keyed by the socket path the
// answer came over. Processes are never looked up by name.

type recordedServerPID struct {
	// A process exit only settles ownership of the socket observed with it.
	file    os.FileInfo
	pid     int
	at      time.Time
	started time.Time // observation order, independent of reply order
	// start is the start time of pid when it was recorded ("" when it could
	// not be read). A number alone can be reused, by another tmux server too.
	start   string
	startAt time.Time // when start was read
}

// serverStartRecheck is how long a start time is kept while the same pid
// keeps answering, so a poll does not read the process table every time.
const serverStartRecheck = 30 * time.Second

var (
	serverPIDsMu sync.Mutex
	serverPIDs   = map[string]recordedServerPID{}
)

// SocketPathFor is the socket path tmux resolves for `-L socketName` (or the
// default socket for ""), from this process's environment. "" is resolved as
// tmuxArgs addresses it: the named default server when $TMUX is a configured
// binary's socket, otherwise $TMUX, otherwise the default socket.
func SocketPathFor(socketName string) string {
	name := strings.TrimSpace(socketName)
	if name == "" && tmuxEnvNamesConfiguredSocket(os.Getenv) {
		name = defaultTmuxSocketName
	}
	return normalizeTmpPath(resolveTmuxSocketPath(os.Getenv, os.Getuid(), name, nil))
}

// RecordServerPID records pid as the tmux server pid that answered on
// socketName's socket. Non-positive pids are ignored.
func RecordServerPID(socketName string, pid int) {
	beginServerProbe(socketName).record(pid)
}

// A reply can arrive after another server has taken the same path. Only
// use it to identify a socket observed on both sides of the request.
type serverProbe struct {
	path    string
	file    os.FileInfo
	started time.Time
}

func beginServerProbe(socketName string) serverProbe {
	path := serverPIDKey(SocketPathFor(socketName))
	started := time.Now()
	return serverProbe{path: path, file: socketFile(path), started: started}
}

func (probe serverProbe) record(pid int) {
	if pid <= 0 {
		return
	}
	path := probe.path
	now := time.Now()
	next := recordedServerPID{pid: pid, at: now, startAt: now, file: probe.file, started: probe.started}
	if !next.matchesSocket(socketFile(path)) {
		// Retain a possible owner for guarded starts, never a proof of exit.
		next.file = nil
	}
	if last := ownerAtKey(path); last.pid == pid && last.matchesSocket(next.file) && last.start != "" && now.Sub(last.startAt) < serverStartRecheck {
		next.start, next.startAt = last.start, last.startAt
	} else {
		next.start, _ = processStartID(pid)
	}
	serverPIDsMu.Lock()
	if prev := serverPIDs[path]; prev.started.Before(probe.started) {
		serverPIDs[path] = next
	}
	serverPIDsMu.Unlock()
}

// RecordedServerPID returns the tmux server pid last recorded for
// socketName's socket path, if any.
func RecordedServerPID(socketName string) (int, bool) {
	pid, _, ok := RecordedServerPIDAt(socketName)
	return pid, ok
}

// RecordedServerPIDAt is RecordedServerPID plus when the pid was recorded.
func RecordedServerPIDAt(socketName string) (int, time.Time, bool) {
	r := ownerAtKey(serverPIDKey(SocketPathFor(socketName)))
	return r.pid, r.at, r.pid > 0
}

// ownerAtKey returns the last answer, including its timestamp so that a
// new answer from the same PID also supersedes earlier negative evidence.
func ownerAtKey(key string) recordedServerPID {
	serverPIDsMu.Lock()
	defer serverPIDsMu.Unlock()
	return serverPIDs[key]
}

// recordServerPIDFromFrameKeys records the server pid from the first
// well-formed pane key (paneFrameKeyFormat, whose first field is #{pid}) a
// batch on socketName printed.
func (probe serverProbe) recordServerPIDFromFrameKeys(keys []string) {
	for _, key := range keys {
		field, _, _ := strings.Cut(key, tmuxFieldSep)
		if pid, err := strconv.Atoi(field); err == nil && pid > 0 {
			probe.record(pid)
			return
		}
	}
}

func (r recordedServerPID) matchesSocket(file os.FileInfo) bool {
	return r.file != nil && file != nil && os.SameFile(r.file, file) && r.file.ModTime().Equal(file.ModTime())
}
