//go:build !linux && !windows

package tmux

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// paneForegroundPGID reads the controlling terminal's foreground process group
// ID (tpgid) for panePID via BSD/POSIX `ps -o tpgid= -p <pid>`.
func paneForegroundPGID(panePID int) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-o", "tpgid=", "-p", strconv.Itoa(panePID)).Output()
	if err != nil {
		return 0, fmt.Errorf("read tpgid via ps for pid %d: %w", panePID, err)
	}
	raw := strings.TrimSpace(string(out))
	tpgid, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("parse tpgid %q: %w", raw, err)
	}
	return tpgid, nil
}
