package tmux

import (
	"bufio"
	"io/fs"
	"net"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
)

// socketFileHeld reports whether a socket is still bound at path: a process
// (a tmux server, possibly too busy to accept) holds the socket file, as
// opposed to a file that an exited server left behind. tmux does not remove
// its socket file when the server exits, so "no server running on <path>"
// with the file present is the normal state after a server ended; only a
// held socket makes that refusal indeterminate (#3634).
//
// On Linux the kernel lists every bound unix socket with its path in
// /proc/net/unix, which answers exactly. (A busy Linux server never refuses
// a connect: the connect waits. There a refusal from a held socket only
// comes from one that is bound but not listening.)
//
// Elsewhere (macOS, where a busy server's full accept queue refuses
// connects) there is no such table, so a few connects are spread over
// socketHeldProbeWindow: a live server accepts one as soon as its queue
// drains. Refused connects alone prove nothing there: a server stopped or
// stalled for longer than the window refuses every one. So a socket that
// refuses them all still reads as held while the tmux server pid recorded
// for that socket path (server_pid_record.go) is a running tmux process,
// and reads as not held only when no pid is recorded, or that pid is gone
// or its readable name is not tmux (an unreadable name reads as held). Each verdict is kept for socketHeldVerdictTTL
// per socket file (same inode and mtime), so a dead socket does not cost
// the window on every probe.
func socketFileHeld(path string) bool {
	info := socketFile(path)
	if info == nil {
		return false // no socket file: nothing can be bound there
	}
	if held, ok := cachedSocketHeld(path, info); ok {
		return held
	}
	held, known := socketBoundInProcNet(path)
	if !known {
		held = socketAcceptsWithin(path, socketHeldProbeAttempts, socketHeldProbeWindow) ||
			recordedTmuxServerMayRun(path)
	}
	storeSocketHeld(path, info, held)
	return held
}

const (
	socketHeldVerdictTTL    = 2 * time.Second
	socketHeldProbeAttempts = 4
	socketHeldProbeWindow   = 150 * time.Millisecond
)

// procNetUnixPath is the kernel's table of unix sockets; a variable for tests.
var procNetUnixPath = "/proc/net/unix"

type socketHeldVerdict struct {
	file fs.FileInfo
	held bool
	at   time.Time
}

var (
	socketHeldMu    sync.Mutex
	socketHeldCache = map[string]socketHeldVerdict{}
)

func cachedSocketHeld(path string, info fs.FileInfo) (held, ok bool) {
	socketHeldMu.Lock()
	defer socketHeldMu.Unlock()
	v, found := socketHeldCache[path]
	if !found || time.Since(v.at) >= socketHeldVerdictTTL ||
		!os.SameFile(v.file, info) || !v.file.ModTime().Equal(info.ModTime()) {
		return false, false
	}
	return v.held, true
}

func storeSocketHeld(path string, info fs.FileInfo, held bool) {
	socketHeldMu.Lock()
	defer socketHeldMu.Unlock()
	if len(socketHeldCache) > 256 {
		socketHeldCache = map[string]socketHeldVerdict{}
	}
	socketHeldCache[path] = socketHeldVerdict{file: info, held: held, at: time.Now()}
}

func resetSocketHeldCacheForTest() {
	socketHeldMu.Lock()
	socketHeldCache = map[string]socketHeldVerdict{}
	socketHeldMu.Unlock()
}

// socketBoundInProcNet reports whether a unix socket is bound at path, from
// the Linux kernel's table; known is false where the table is not available.
func socketBoundInProcNet(path string) (bound, known bool) {
	if runtime.GOOS != "linux" {
		return false, false
	}
	f, err := os.Open(procNetUnixPath)
	if err != nil {
		return false, false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	first := true
	for sc.Scan() {
		if first { // header: Num RefCount Protocol Flags Type St Inode Path
			first = false
			continue
		}
		fields := strings.Fields(sc.Text())
		if len(fields) >= 8 && strings.Join(fields[7:], " ") == path {
			return true, true
		}
	}
	if sc.Err() != nil {
		return false, false
	}
	return false, true
}

// socketAcceptsWithin reports whether a connect to the unix socket at path
// succeeds in one of attempts tries spread over window. The connection is
// closed at once; a tmux server reads it as a client that went away.
func socketAcceptsWithin(path string, attempts int, window time.Duration) bool {
	if attempts < 1 {
		attempts = 1
	}
	gap := window / time.Duration(attempts)
	for i := 0; i < attempts; i++ {
		if i > 0 {
			time.Sleep(gap)
		}
		conn, err := net.DialTimeout("unix", path, gap+50*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return true
		}
	}
	return false
}
