//go:build !linux && !windows

package tmux

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// paneForegroundPGID reads the controlling terminal's foreground process group
// ID (tpgid) for panePID via BSD/POSIX `ps -o tpgid= -p <pid>` with LC_ALL=C.
// Note: on macOS, `ps -o command=` joins argv with spaces (no NUL delimiter),
// so agent binaries installed under paths containing spaces fail closed and
// must be copied manually.
func paneForegroundPGID(panePID int) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ps", "-o", "tpgid=", "-p", strconv.Itoa(panePID))
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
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
