//go:build linux

package tmux

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// paneForegroundPGID reads the kernel foreground process group ID (tpgid,
// field 8 of /proc/<pid>/stat) of panePID's controlling terminal. Reading
// /proc avoids TIOCGPGRP, which Linux restricts to processes whose controlling
// terminal is that tty (returning ENOTTY from agent-deck).
func paneForegroundPGID(panePID int) (int, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", panePID))
	if err != nil {
		return 0, fmt.Errorf("read /proc/%d/stat: %w", panePID, err)
	}
	return parseLinuxStatTPGID(data)
}

func parseLinuxStatTPGID(data []byte) (int, error) {
	line := string(data)
	closeIdx := strings.LastIndexByte(line, ')')
	if closeIdx < 0 {
		return 0, fmt.Errorf("malformed proc stat line")
	}
	rest := strings.Fields(line[closeIdx+1:])
	// Field 3 (state) is rest[0]; field 8 (tpgid) is rest[5].
	const tpgidIdx = 5
	if len(rest) <= tpgidIdx {
		return 0, fmt.Errorf("proc stat line has %d fields after comm", len(rest))
	}
	tpgid, err := strconv.Atoi(rest[tpgidIdx])
	if err != nil {
		return 0, fmt.Errorf("parse tpgid %q: %w", rest[tpgidIdx], err)
	}
	return tpgid, nil
}
