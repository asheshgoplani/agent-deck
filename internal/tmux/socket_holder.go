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

// Cache only what the OS observed about this file. A refused connect
// cannot establish absence on macOS, where a full accept queue refuses
// connects too. Consult current listing and PID evidence on every decision,
// including cache hits. An in-flight negative probe can then never overwrite
// a more recent answer from the server.
func socketFileHeld(path string) bool {
	info := socketFile(path)
	if info == nil {
		return false
	}
	key := serverPIDKey(path)
	v, ok := cachedSocketHeld(key, info)
	if !ok {
		bound, known := socketBoundInProcNet(key)
		if !known {
			if hasListedSessions(key) {
				return true
			}
			bound = socketAcceptsWithin(path, socketHeldProbeAttempts, socketHeldProbeWindow)
		}
		v = socketHeldVerdict{file: info, held: bound, kernel: known, at: time.Now()}
		storeSocketHeld(key, v)
	}
	// An exact kernel answer distinguishes an exited server even within
	// a listing's lifetime. Only the connect fallback needs corroboration.
	if v.kernel || v.held {
		return v.held
	}
	return hasListedSessions(key) || recordedTmuxServerMayRun(path)
}

const (
	socketHeldVerdictTTL    = 2 * time.Second
	socketHeldProbeAttempts = 4
	socketHeldProbeWindow   = 150 * time.Millisecond
)

// procNetUnixPath is the kernel's table of unix sockets; a variable for tests.
var procNetUnixPath = "/proc/net/unix"

type socketHeldVerdict struct {
	file   fs.FileInfo
	held   bool
	kernel bool
	at     time.Time
}

var (
	socketHeldMu    sync.Mutex
	socketHeldCache = map[string]socketHeldVerdict{}
)

func cachedSocketHeld(path string, info fs.FileInfo) (socketHeldVerdict, bool) {
	socketHeldMu.Lock()
	defer socketHeldMu.Unlock()
	v, found := socketHeldCache[path]
	if !found || time.Since(v.at) >= socketHeldVerdictTTL ||
		!os.SameFile(v.file, info) || !v.file.ModTime().Equal(info.ModTime()) {
		return socketHeldVerdict{}, false
	}
	return v, true
}

func storeSocketHeld(path string, v socketHeldVerdict) {
	socketHeldMu.Lock()
	defer socketHeldMu.Unlock()
	if len(socketHeldCache) > 256 {
		socketHeldCache = map[string]socketHeldVerdict{}
	}
	socketHeldCache[path] = v
}

func resetSocketHeldCacheForTest() {
	socketHeldMu.Lock()
	socketHeldCache = map[string]socketHeldVerdict{}
	socketHeldMu.Unlock()
}

// socketBoundInProcNet reports whether a unix socket is bound at path, from
// the Linux kernel's table; known is false where the table is not available.
func socketBoundInProcNet(path string) (bound, known bool) {
	// /proc/net/unix is line-oriented. A literal newline in a path
	// cannot be distinguished from a record boundary.
	if runtime.GOOS != "linux" || strings.ContainsAny(path, "\r\n") {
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
		// Only the seven columns through Inode are fields. The remainder
		// is a literal path and may contain consecutive spaces or tabs.
		row := sc.Text()
		for range 7 {
			row = strings.TrimLeft(row, " \t")
			i := strings.IndexAny(row, " \t")
			if i < 0 {
				row = ""
				break
			}
			row = row[i+1:]
		}
		if row != "" && row == path {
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
