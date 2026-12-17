package tmux

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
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
		return strings.TrimSpace(string(b)), true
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

// processState is what is known about a recorded server pid.
type processState int

const (
	processStateNotTmux processState = iota // gone, not this user's, or another program
	processStateTmux                        // a running process named tmux...
	processStateUnknown                     // running, but its name cannot be read
)

// processTmuxState classifies pid. A pid that is gone (or not this user's) or
// whose name is readable and does not start with "tmux" is not tmux. A
// running pid whose name cannot be read (ps failed or timed out) is unknown:
// callers that must fail safe treat it as possibly tmux.
func processTmuxState(pid int) processState {
	if pid <= 0 || syscall.Kill(pid, 0) != nil {
		return processStateNotTmux
	}
	name, ok := processCommandName(pid)
	switch {
	case !ok:
		return processStateUnknown
	case strings.HasPrefix(name, "tmux"):
		return processStateTmux
	}
	return processStateNotTmux
}

// ProcessIsTmux reports whether pid is a running process of this user's
// (signal 0 is allowed) whose command name is readable and starts with
// "tmux": a tmux server reads "tmux: server" on Linux and "tmux" on macOS.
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

// recordedServerPIDForPath returns the server pid recorded for the socket
// at path (as tmux printed it), if any.
func recordedServerPIDForPath(path string) (int, bool) {
	serverPIDsMu.Lock()
	defer serverPIDsMu.Unlock()
	r, ok := serverPIDs[serverPIDKey(path)]
	return r.pid, ok
}

// recordedTmuxServerMayRun reports whether the server pid recorded for the
// socket at path is still a running tmux process, or is running with a name
// that cannot be read (fail safe: busy, retry).
func recordedTmuxServerMayRun(path string) bool {
	pid, ok := recordedServerPIDForPath(path)
	return ok && processTmuxState(pid) != processStateNotTmux
}
