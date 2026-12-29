package tmux

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/procowner"
)

// A recorded server pid (server_pid_record.go) is only evidence while that
// pid is still a tmux process: once the server exits, the number can be
// reused by any other process of the user's (#3634). Both uses check that
// first: the macOS socket-held fallback, and the wedge warning's
// `kill -USR1 <pid>` advice.
//
// Only the one recorded pid is looked at. Processes are never looked up or
// matched by name.

// processCommandName returns the command name of pid (Linux:
// /proc/<pid>/comm; elsewhere `ps -o comm= -p <pid>`, reduced to its base
// name). ok is false when it cannot be read. A variable for tests.
var processCommandName = readProcessCommandName

func readProcessCommandName(pid int) (string, bool) {
	if pid <= 0 {
		return "", false
	}
	if runtime.GOOS == "linux" {
		b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/comm")
		if err != nil {
			return "", false
		}
		name := strings.TrimSpace(string(b))
		return name, name != ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/ps", "-o", "comm=", "-p", strconv.Itoa(pid)) //nolint:gosec // G204: fixed binary and argv, one numeric pid
	cmd.WaitDelay = 200 * time.Millisecond
	out, err := cmd.Output()
	if err != nil {
		return "", false // ps exits non-zero when no such pid exists
	}
	name := strings.TrimSpace(string(out))
	if name == "" {
		return "", false
	}
	return filepath.Base(name), true
}

// probeServerProcess checks process existence without delivering a signal.
var probeServerProcess = func(pid int) error { return syscall.Kill(pid, 0) }

// processStartID returns the start time of pid, which together with the pid
// names one process (Linux: start ticks from /proc; elsewhere `ps -o lstart=`).
// gone is true when no such process runs; "" with gone false means unreadable.
// A variable for tests.
var processStartID = readProcessStartID

func readProcessStartID(pid int) (id string, gone bool) {
	if pid <= 0 {
		return "", true
	}
	if err := probeServerProcess(pid); err != nil {
		return "", errors.Is(err, syscall.ESRCH)
	}
	if runtime.GOOS == "linux" {
		info, err := procowner.NewProber().Inspect(pid)
		if err != nil {
			return "", errors.Is(err, procowner.ErrNoProcess)
		}
		return info.StartID, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/ps", "-o", "lstart=", "-p", strconv.Itoa(pid)) //nolint:gosec // G204: fixed binary and argv, one numeric pid
	cmd.WaitDelay = 200 * time.Millisecond
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(out)), false
}

// processState is what is known about a recorded server pid.
type processState int

const (
	processStateNotTmux processState = iota // gone or another program
	processStateTmux                        // a running process with a tmux server name
	processStateUnknown                     // running, but identity is uncertain
	processStateBlocked                     // signal-zero probe failed without proving exit
)

// processTmuxState classifies pid. A pid that is gone or
// a known unrelated process cannot hold the socket. An unreadable name or
// ambiguous tmux prefix keeps the busy verdict without authorizing advice.
func processTmuxState(pid int) processState {
	if pid <= 0 {
		return processStateNotTmux
	}
	if err := probeServerProcess(pid); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return processStateNotTmux
		}
		return processStateBlocked
	}
	name, ok := processCommandName(pid)
	switch {
	case !ok:
		return processStateUnknown
	case name == "tmux" || name == "tmux: server":
		return processStateTmux
	case strings.HasPrefix(name, "tmux"):
		return processStateUnknown
	}
	return processStateNotTmux
}

// ProcessIsTmux reports whether pid is a running process of this user's
// (signal 0 is allowed) whose command name matches a server exactly:
// "tmux: server" on Linux or "tmux" on macOS.
// A pid that is gone, not this user's, now another program, or whose name
// cannot be read reads false (it is used to name a pid in advice).
func ProcessIsTmux(pid int) bool {
	return processTmuxState(pid) == processStateTmux
}

// serverPIDKey is the key a server pid is stored and looked up under: the
// socket path with symlinks in its directory resolved, as tmux prints it
// (macOS $TMPDIR is under /var -> /private/var). The directory may not exist
// yet, so the longest existing ancestor is resolved.
func serverPIDKey(path string) string {
	clean := normalizeTmpPath(path)
	dir, rest := filepath.Dir(clean), filepath.Base(clean)
	for {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			return normalizeTmpPath(filepath.Join(resolved, rest))
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return clean
		}
		rest = filepath.Join(filepath.Base(dir), rest)
		dir = parent
	}
}

// recordedTmuxServerMayRun reports whether the server pid recorded for the
// socket at path is still a running tmux process, or its identity is
// uncertain (fail safe: busy, retry).
//
// A recorded start time that no longer matches means the number was reused,
// by another tmux server at worst. A start time that was known and cannot be
// read now keeps the busy verdict. One that was never readable proves nothing
// for long: such a record counts only as long as a session listing would, so
// it cannot block starts for good.
func recordedTmuxServerMayRun(path string) bool {
	r := ownerAtKey(serverPIDKey(path))
	switch processTmuxState(r.pid) {
	case processStateNotTmux:
		return false
	case processStateBlocked:
		// A denied probe cannot settle ownership of the same socket, even
		// after a listing expires. It also cannot authorize recovery advice.
		return r.matchesSocket(socketFile(path))
	}
	if r.start == "" {
		return time.Since(r.at) < socketSessionCacheTTL
	}
	now, gone := processStartID(r.pid)
	return !gone && (now == "" || now == r.start)
}

// VerifiedServerPID returns the recorded server pid for socketName only when
// it is still that same tmux process (command name and start time both
// match), for advice that names a pid. Anything unreadable is not verified.
func VerifiedServerPID(socketName string) (int, time.Time, bool) {
	r := ownerAtKey(serverPIDKey(SocketPathFor(socketName)))
	if r.start == "" || !ProcessIsTmux(r.pid) {
		return 0, time.Time{}, false
	}
	if now, _ := processStartID(r.pid); now != r.start {
		return 0, time.Time{}, false
	}
	return r.pid, r.at, true
}
