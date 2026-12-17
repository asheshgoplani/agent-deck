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

// ProcessIsTmux reports whether pid is a running process of this user's
// (signal 0 is allowed) whose command name starts with "tmux": a tmux
// server reads "tmux: server" on Linux and "tmux" on macOS. A pid that is
// gone, not this user's, or now another program reads false.
func ProcessIsTmux(pid int) bool {
	if pid <= 0 || syscall.Kill(pid, 0) != nil {
		return false
	}
	name, ok := processCommandName(pid)
	return ok && strings.HasPrefix(name, "tmux")
}

// recordedServerPIDForPath returns the server pid recorded for the socket
// at path (as tmux printed it), if any.
func recordedServerPIDForPath(path string) (int, bool) {
	serverPIDsMu.Lock()
	defer serverPIDsMu.Unlock()
	r, ok := serverPIDs[normalizeTmpPath(path)]
	return r.pid, ok
}

// recordedTmuxServerRunning reports whether the server pid recorded for the
// socket at path is still a running tmux process.
func recordedTmuxServerRunning(path string) bool {
	pid, ok := recordedServerPIDForPath(path)
	return ok && ProcessIsTmux(pid)
}
